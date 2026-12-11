"""Explicit, background installation of a small, pinned ONNX model catalogue."""
from __future__ import annotations

import hashlib
import json
import logging
import os
import platform
import queue
import tempfile
import threading
import time
import uuid
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path

import requests

logger = logging.getLogger("analyzer.models")
ACTIVE_STATES = {"queued", "downloading", "verifying"}
PROFILES = (
    {"id": "macos", "label": "macOS · FP32 / CoreML", "description": "FP32 检测与姿态权重；可用时优先 CoreML CPU / GPU，失败回退 CPU。"},
    {"id": "linux", "label": "Linux · CPU / UINT8", "description": "FP32 检测与 UINT8 量化姿态权重；输入输出仍为 FP32。量化可能影响精度，请验证识别效果。"},
    {"id": "windows", "label": "Windows · CPU / UINT8", "description": "FP32 检测与 UINT8 量化姿态权重；输入输出仍为 FP32。量化可能影响精度，请验证识别效果。"},
    {"id": "fp32", "label": "通用 · FP32", "description": "跨系统 FP32 检测与姿态权重；不改动推理后端，可用于对比量化模型的识别效果。"},
)


@dataclass(frozen=True)
class Artifact:
    variant: str
    url: str
    sha256: str
    size: int
    source: str
    license: str


DETECTION = Artifact(
    "fp32",
    "https://huggingface.co/Kalray/yolov8/resolve/9db90102a6903f95ec4a5d6a67517d8d4300654a/yolov8n.onnx",
    "65158dad735be799c2466fa15e260c09558080bd530b42a8d0c3d1b419afd8b5",
    12834838, "Kalray/yolov8（第三方 ONNX 导出）", "托管仓库标注 Apache-2.0；YOLOv8 上游权重授权请另行确认",
)
POSE_FP32 = Artifact(
    "fp32",
    "https://huggingface.co/Xenova/yolov8n-pose/resolve/da4224085e2f6ce4c9ff9b670e28765194619db2/onnx/model.onnx",
    "04f6d2416266f2aba6c5ba8b26de33ed9eba3279f972ac02e33f9f1366547586",
    13484153, "Xenova/yolov8n-pose（第三方 ONNX 导出）", "AGPL-3.0（模型卡及模型元数据；使用前确认适用授权）",
)
POSE_UINT8 = Artifact(
    "uint8",
    "https://huggingface.co/Xenova/yolov8n-pose/resolve/da4224085e2f6ce4c9ff9b670e28765194619db2/onnx/model_uint8.onnx",
    "8fc1edb4977c37bf8b8a6c4cfd1dca7a0b46a67d6ef33088ac69e76e0ea84270",
    3755780, "Xenova/yolov8n-pose（第三方 ONNX 导出）", "AGPL-3.0（模型卡及模型元数据；使用前确认适用授权）",
)
MODEL_INFO = {
    "person_pet": ("人员与宠物检测", "YOLOv8n · COCO 人、猫、狗检测与跟踪。", "yolov8n.onnx"),
    "pose": ("人体姿态", "YOLOv8n-pose · 17 个人体关键点，供姿态与跌倒规则使用。", "yolov8n-pose.onnx"),
    "stgcn": ("时序跌倒分类", "ST-GCN · 时序骨架跌倒分类。", "fall_stgcn.onnx"),
    "fire_smoke": ("烟雾与火焰检测", "需要类别顺序为 smoke、fire 的兼容权重。", "fire-smoke-yolov8n.onnx"),
    "audio": ("声音事件分类", "YAMNet · 同时需要 yamnet_class_map.csv 类别表及带音轨的视频源。", "yamnet.onnx"),
}


class DownloadConflict(ValueError):
    pass


class DownloadError(RuntimeError):
    pass


def recommended_profile(system: str) -> str:
    return {"Darwin": "macos", "Windows": "windows", "Linux": "linux"}.get(system, "fp32")


def artifact_for(model_id: str, profile: str) -> Artifact | None:
    if model_id == "person_pet":
        return DETECTION
    if model_id == "pose":
        return POSE_FP32 if profile in {"macos", "fp32"} else POSE_UINT8
    return None


def validate_model(path: Path, model_id: str, *, device: str = "auto") -> None:
    """Check the exact interface consumed by YoloOnnx before installing a file."""
    import numpy as np
    import onnxruntime as ort
    from analyzer.models.onnx_provider import create_inference_session, intel_gpu_enabled

    options = ort.SessionOptions()
    options.intra_op_num_threads = 1
    if device == "gpu" or (device == "auto" and intel_gpu_enabled()):
        session = create_inference_session(str(path), options, device=device)
    else:
        session = ort.InferenceSession(str(path), options, providers=["CPUExecutionProvider"])
    inputs, outputs = session.get_inputs(), session.get_outputs()
    channels = 84 if model_id == "person_pet" else 56
    if (len(inputs) != 1 or inputs[0].type != "tensor(float)"
            or inputs[0].shape != [1, 3, 640, 640] or len(outputs) != 1
            or outputs[0].type != "tensor(float)" or outputs[0].shape != [1, channels, 8400]):
        raise DownloadError("模型输入输出与当前检测器不兼容，未替换已有权重")
    output = session.run(None, {inputs[0].name: np.zeros((1, 3, 640, 640), dtype=np.float32)})[0]
    if output.shape != (1, channels, 8400) or not np.isfinite(output).all():
        raise DownloadError("模型试运行失败，未替换已有权重")


class ModelManager:
    def __init__(self, model_dir: str, *, system: str | None = None,
                 machine: str | None = None, validator: Callable | None = None) -> None:
        self.root = Path(model_dir).resolve()
        self.system = system or platform.system()
        self.machine = machine or platform.machine()
        self.validator = validator or self._validate_for_device
        self.lock = threading.Lock()
        self.jobs: dict[str, dict] = {}
        self.work: queue.Queue = queue.Queue()
        self.stopping = threading.Event()
        self.worker: threading.Thread | None = None
        from analyzer.models.onnx_provider import intel_gpu_enabled

        self.gpu_enabled = intel_gpu_enabled()
        self.device_file = self.root / ".inference-devices.json"
        self.devices = {"default_device": "auto", "model_devices": {}}
        try:
            self.devices = self._parse_devices(json.loads(self.device_file.read_text()))
        except FileNotFoundError:
            pass
        except (OSError, ValueError):
            logger.exception("Could not read model inference device settings")
        try:
            import onnxruntime as ort
            self.providers = ort.get_available_providers()
        except ImportError:
            self.providers = []

    @staticmethod
    def _parse_devices(payload: dict) -> dict:
        choices = ("auto", "cpu", "gpu")
        if not isinstance(payload, dict) or set(payload) != {"default_device", "model_devices"}:
            raise ValueError("推理设备配置无效")
        default, overrides = payload["default_device"], payload["model_devices"]
        if default not in choices or not isinstance(overrides, dict):
            raise ValueError("推理设备必须为 auto、cpu 或 gpu")
        if any(mid not in MODEL_INFO or device not in choices for mid, device in overrides.items()):
            raise ValueError("模型或推理设备无效")
        return {"default_device": default, "model_devices": {mid: d for mid, d in overrides.items() if d != "auto"}}

    @staticmethod
    def gpu_name() -> str:
        from analyzer.models.openvino_gpu import gpu_core

        try:
            return str(gpu_core().get_property("GPU", "FULL_DEVICE_NAME"))
        except (ImportError, OSError, RuntimeError):
            return ""

    def save_devices(self, payload: dict) -> dict:
        settings = self._parse_devices(payload)
        if (settings["default_device"] == "gpu" or "gpu" in settings["model_devices"].values()) and not self.gpu_name():
            raise ValueError("Analyzer 无法使用 Intel 核显，请检查 OpenVINO 和 GPU 设备映射")
        with self.lock:
            self.root.mkdir(parents=True, exist_ok=True)
            temp = None
            try:
                with tempfile.NamedTemporaryFile(mode="w", dir=self.root, delete=False) as output:
                    temp = Path(output.name)
                    json.dump(settings, output)
                    output.flush()
                    os.fsync(output.fileno())
                os.replace(temp, self.device_file)
                self.devices = settings
            finally:
                if temp is not None:
                    temp.unlink(missing_ok=True)
        return settings

    def session_devices(self) -> dict[str, str]:
        with self.lock:
            settings = self.devices
            return {mid: settings["model_devices"].get(mid, settings["default_device"]) for mid in MODEL_INFO}

    def _validate_for_device(self, path: Path, model_id: str) -> None:
        validate_model(path, model_id, device=self.session_devices()[model_id])

    def default_profile(self) -> str:
        return "fp32" if self.gpu_enabled else recommended_profile(self.system)

    def resolve_profile(self, profile: str) -> str:
        if profile == "auto":
            return self.default_profile()
        if not isinstance(profile, str) or profile not in {item["id"] for item in PROFILES}:
            raise ValueError("未知系统预设，请选择 auto、macos、linux、windows 或 fp32")
        return profile

    def model_paths(self, model_id: str) -> list[Path]:
        overrides = {"stgcn": "FALL_GCN_MODEL", "fire_smoke": "FIRE_MODEL", "audio": "AUDIO_MODEL"}
        env = overrides.get(model_id)
        primary = Path(os.environ[env]) if env and os.environ.get(env) else self.root / MODEL_INFO[model_id][2]
        if model_id == "audio":
            # Match YamnetOnnx.try_load, including the separate class-map override.
            return [primary, Path(os.getenv("AUDIO_CLASS_MAP", str(self.root / "yamnet_class_map.csv")))]
        return [primary]

    def _installed(self, model_id: str) -> tuple[bool, int, str]:
        paths = self.model_paths(model_id)
        try:
            stats = [p.stat() for p in paths]
            installed = all(p.is_file() and st.st_size > 0 for p, st in zip(paths, stats))
        except OSError:
            return False, 0, ""
        if not installed:
            return False, 0, ""
        variant = "local"
        if model_id in {"person_pet", "pose"}:
            try:
                receipt = json.loads((self.root / ".downloads" / (model_id + ".json")).read_text())
                if receipt["size"] == stats[0].st_size and receipt["mtime_ns"] == stats[0].st_mtime_ns:
                    known = [DETECTION] if model_id == "person_pet" else [POSE_FP32, POSE_UINT8]
                    for artifact in known:
                        if receipt.get("sha256") == artifact.sha256:
                            variant = artifact.variant
            except (OSError, ValueError, KeyError, TypeError):
                pass
        return True, sum(st.st_size for st in stats), variant

    def status(self, profile: str = "auto") -> dict:
        selected = self.resolve_profile(profile)
        gpu = self.gpu_name()
        models = []
        for model_id, (name, description, filename) in MODEL_INFO.items():
            artifact = artifact_for(model_id, selected)
            installed, size, installed_variant = self._installed(model_id)
            models.append({
                "id": model_id, "name": name, "description": description, "filename": filename,
                "downloadable": artifact is not None, "installed": installed,
                "size_bytes": size, "installed_variant": installed_variant,
                "variant": artifact.variant if artifact else "local",
                "source": artifact.source if artifact else "自行准备兼容权重",
                "sha256": artifact.sha256 if artifact else "",
                "download_size_bytes": artifact.size if artifact else 0,
                "license": artifact.license if artifact else "请确认所用模型及训练数据的授权",
                "manual_reason": "尚无已验证的内置下载源，请按模型文档准备兼容权重后重载分析会话。" if not artifact else "",
            })
        with self.lock:
            jobs = [dict(job) for job in self.jobs.values()]
            devices = self.devices
        return {
            "environment": {"system": self.system, "architecture": self.machine,
                            "providers": (["OpenVINO GPU"] if gpu else []) + self.providers,
                            "gpu_name": gpu, "auto_device": "gpu" if self.gpu_enabled else "auto",
                            "recommended_profile": self.default_profile(),
                            "model_dir": str(self.root)},
            "selected_profile": selected, "profiles": list(PROFILES), "models": models, "jobs": jobs, "devices": devices,
        }

    def submit(self, payload: dict) -> dict:
        if not isinstance(payload, dict) or set(payload) - {"profile", "model_ids", "force"}:
            raise ValueError("下载参数无效")
        profile = self.resolve_profile(payload.get("profile", "auto"))
        ids, force = payload.get("model_ids"), payload.get("force", False)
        if (not isinstance(ids, list) or not ids or len(ids) > 2
                or any(not isinstance(mid, str) or mid not in {"person_pet", "pose"} for mid in ids)
                or len(set(ids)) != len(ids) or not isinstance(force, bool)):
            raise ValueError("model_ids 必须包含不重复的 person_pet 或 pose；force 必须为布尔值")
        with self.lock:
            if self.stopping.is_set():
                raise DownloadConflict("服务正在停止，请稍后重试")
            if any(job["model_id"] in ids and job["status"] in ACTIVE_STATES for job in self.jobs.values()):
                raise DownloadConflict("所选模型已有下载任务，请等待任务完成")
            # Bound history, retaining active work and the most recent completed jobs.
            terminal = [jid for jid, job in self.jobs.items() if job["status"] not in ACTIVE_STATES]
            for jid in terminal[:-30]:
                del self.jobs[jid]
            created, skipped = [], []
            for mid in ids:
                if self._installed(mid)[0] and not force:
                    skipped.append(mid)
                    continue
                artifact = artifact_for(mid, profile)
                now = int(time.time() * 1000)
                job = {"id": uuid.uuid4().hex, "model_id": mid, "profile": profile,
                       "variant": artifact.variant, "filename": MODEL_INFO[mid][2], "status": "queued",
                       "downloaded_bytes": 0, "total_bytes": artifact.size, "error": "",
                       "created_at": now, "updated_at": now}
                self.jobs[job["id"]] = job
                self.work.put((job["id"], artifact, force))
                logger.info("operation=model_download status=queued job_id=%s model_id=%s profile=%s variant=%s force=%s",
                            job["id"], mid, profile, artifact.variant, force)
                created.append(dict(job))
            if created and (self.worker is None or not self.worker.is_alive()):
                self.worker = threading.Thread(target=self._run, daemon=True, name="model-downloads")
                self.worker.start()
        return {"jobs": created, "skipped": skipped}

    def _update(self, job_id: str, **values) -> None:
        with self.lock:
            self.jobs[job_id].update(values, updated_at=int(time.time() * 1000))

    def _run(self) -> None:
        while not self.stopping.is_set():
            try:
                job_id, artifact, force = self.work.get(timeout=0.5)
            except queue.Empty:
                continue
            try:
                started = time.monotonic()
                self._download(job_id, artifact, force)
            except Exception as exc:  # noqa: BLE001 -- Keep a failed worker job observable, including ORT errors.
                # Do not expose signed CDN redirect URLs or network credentials in API errors.
                if isinstance(exc, requests.RequestException):
                    message = "网络请求失败，请检查网络连接后重试（" + type(exc).__name__ + "）"
                elif isinstance(exc, (DownloadError, OSError)):
                    message = str(exc)
                else:
                    message = "模型校验失败（" + type(exc).__name__ + "），未替换已有权重"
                logger.warning("operation=model_download status=failed job_id=%s elapsed_ms=%.0f reason=%s",
                               job_id, (time.monotonic() - started) * 1000, type(exc).__name__)
                self._update(job_id, status="failed", error=message)
            finally:
                self.work.task_done()

    def _download(self, job_id: str, artifact: Artifact, force: bool) -> None:
        with self.lock:
            job = dict(self.jobs[job_id])
        started = time.monotonic()
        self.root.mkdir(parents=True, exist_ok=True)
        target = self.root / job["filename"]
        partial: Path | None = None
        receipt_tmp: Path | None = None
        try:
            self._update(job_id, status="downloading")
            logger.info("operation=model_download status=downloading job_id=%s model_id=%s variant=%s expected_bytes=%d",
                        job_id, job["model_id"], artifact.variant, artifact.size)
            digest, downloaded = hashlib.sha256(), 0
            with tempfile.NamedTemporaryFile(dir=self.root, prefix="." + target.name + ".", suffix=".part", delete=False) as output:
                partial = Path(output.name)
                with requests.Session() as client:
                    client.max_redirects = 5
                    with client.get(artifact.url, stream=True, timeout=(10, 30), headers={"Accept-Encoding": "identity"}) as response:
                        response.raise_for_status()
                        for chunk in response.iter_content(chunk_size=256 * 1024):
                            if self.stopping.is_set():
                                raise DownloadError("下载已中断，请重启服务后重试")
                            if not chunk:
                                continue
                            downloaded += len(chunk)
                            if downloaded > artifact.size:
                                raise DownloadError("下载文件大小超出清单，未替换已有权重")
                            output.write(chunk)
                            digest.update(chunk)
                            self._update(job_id, downloaded_bytes=downloaded)
                output.flush()
                os.fsync(output.fileno())
            self._update(job_id, status="verifying")
            logger.info("operation=model_download status=verifying job_id=%s model_id=%s downloaded_bytes=%d",
                        job_id, job["model_id"], downloaded)
            if downloaded != artifact.size or digest.hexdigest() != artifact.sha256:
                raise DownloadError("文件大小或 SHA-256 校验失败，未替换已有权重，请重试")
            self.validator(partial, job["model_id"])
            if self.stopping.is_set():
                raise DownloadError("下载已中断，未替换已有权重")
            if target.exists() and not force:
                raise DownloadError("目标文件已存在；如需替换，请确认后重新下载")
            # Prepare metadata before touching the currently installed file.
            receipts = self.root / ".downloads"
            receipts.mkdir(exist_ok=True)
            stat = partial.stat()
            receipt = {"sha256": artifact.sha256, "variant": artifact.variant,
                       "size": stat.st_size, "mtime_ns": stat.st_mtime_ns}
            with tempfile.NamedTemporaryFile(mode="w", dir=receipts, suffix=".tmp", delete=False) as output:
                receipt_tmp = Path(output.name)
                json.dump(receipt, output)
                output.flush()
                os.fsync(output.fileno())
            os.replace(partial, target)
            partial = None
            try:
                os.replace(receipt_tmp, receipts / (job["model_id"] + ".json"))
                receipt_tmp = None
            except OSError:
                # The checked model is installed; a missing receipt only means 'local' provenance.
                logger.warning("Model %s installed, but provenance metadata could not be saved", job["model_id"])
            self._update(job_id, status="completed")
            logger.info("operation=model_download status=completed job_id=%s model_id=%s downloaded_bytes=%d elapsed_ms=%.0f",
                        job_id, job["model_id"], downloaded, (time.monotonic() - started) * 1000)
        finally:
            for path in (partial, receipt_tmp):
                if path is not None:
                    path.unlink(missing_ok=True)

    def close(self) -> None:
        self.stopping.set()
        if self.worker is not None:
            self.worker.join(timeout=1)
