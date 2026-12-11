from __future__ import annotations

import copy
import logging
import math
import os
import queue
import threading
import time
from collections import deque
from typing import List, Optional

import cv2
import numpy as np

from analyzer.analysis_resolution import RESOLUTION_LIMITS, resize_for_analysis
from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, meets_confidence
from analyzer.confidence import confidence_threshold as normalize_threshold
from analyzer.detectors.pipeline import DetectorPipeline
from analyzer.intel_capture import IntelCapture
from analyzer.models.audio import AudioListener
from analyzer.publisher import EventPublisher
from analyzer.runtime_log import FailureLog

logger = logging.getLogger("analyzer.session")
FRAME_MAX_AGE = 1.0
FRAME_QUEUE_CAPACITY = 3
EVIDENCE_MAX_AGE = 12.0
EVIDENCE_MAX_BYTES = 32 << 20
EVIDENCE_MAX_FRAMES = 120


def _supports_frame_type(cap) -> bool:
    if not hasattr(cv2, "CAP_PROP_FRAME_TYPE"):
        return False
    try:
        return str(cap.getBackendName()).upper() == "FFMPEG"
    except (cv2.error, AttributeError):
        return False


def _current_frame_type(cap) -> Optional[int]:
    frame_type_prop = getattr(cv2, "CAP_PROP_FRAME_TYPE", None)
    if frame_type_prop is None:
        return None
    try:
        frame_type = int(round(float(cap.get(frame_type_prop))))
    except (cv2.error, AttributeError, TypeError, ValueError, OverflowError):
        return None
    # Unsupported VideoCapture properties commonly return 0.0 rather than
    # raising. FFmpeg exposes these picture-type characters as their codepoint.
    supported_types = {ord(char) for char in ("I", "P", "B", "S", "i", "p", "b")}
    if frame_type not in supported_types:
        return None
    return frame_type


def _frame_ready_for_preview(cap, awaiting_keyframe: bool) -> bool:
    if not awaiting_keyframe:
        return True
    frame_type = _current_frame_type(cap)
    # Unknown means this OpenCV build did not expose the optional metadata.
    return frame_type is None or frame_type == ord("I")


def make_synthetic_frame(stream_id: str, step: int, w: int = 640, h: int = 360) -> np.ndarray:
    """Renders a synthetic frame with moving silhouettes for mock:// or offline testing."""
    img = np.full((h, w, 3), (38, 28, 22), dtype=np.uint8)
    px = int(320 + math.sin(step * 0.25) * 160)
    py = int(200 + math.cos(step * 0.15) * 20)
    cv2.circle(img, (px, py - 35), 16, (252, 211, 125), -1)
    cv2.rectangle(img, (px - 18, py - 18), (px + 18, py + 45), (248, 189, 56), -1)
    cv2.putText(img, f"{stream_id} #{step}", (16, 28), cv2.FONT_HERSHEY_SIMPLEX, 0.7, (226, 232, 240), 2)
    return img


class StreamSession:
    """Per-stream decoding, bounded frame queue, inference loop, and lease heartbeat."""

    def __init__(
        self,
        session_id: str,
        stream_id: str,
        source_url: str,
        calibration_version: int,
        target_fps: int,
        enabled_detectors: List[str],
        model_dir: str,
        ort_threads: int,
        publisher: EventPublisher,
        mock_fallback: bool = True,
        confidence_threshold: float = DEFAULT_CONFIDENCE_THRESHOLD,
        analysis_resolution: str = "original",
        model_devices: Optional[dict[str, str]] = None,
    ) -> None:
        self.session_id = session_id
        self.stream_id = stream_id
        self.source_url = source_url
        self.calibration_version = calibration_version
        self.target_fps = max(1, min(target_fps or 5, 15))
        self.analysis_resolution = analysis_resolution if analysis_resolution in RESOLUTION_LIMITS else "original"
        self.publisher = publisher
        self.mock_fallback = mock_fallback
        self.confidence_threshold = normalize_threshold(confidence_threshold)

        self.pipeline = DetectorPipeline(
            model_dir, enabled_detectors, ort_threads=ort_threads,
            confidence_threshold=self.confidence_threshold,
            model_devices=model_devices,
        )
        self.frame_queue: queue.Queue = queue.Queue(maxsize=FRAME_QUEUE_CAPACITY)
        self._stop = threading.Event()
        self._reset_req = threading.Event()
        self._pipeline_lock = threading.Lock()
        self._lease_lock = threading.Lock()
        self._live_lock = threading.Lock()
        self._live_frame: dict = {}
        self._snapshot_frame: Optional[np.ndarray] = None
        self._preview_jpeg: Optional[bytes] = None
        self._frame_number = 0
        self._sample_number = 0
        self.publish_rule_frames = os.getenv("ANALYZER_PUBLISH_RULE_FRAMES", "1").lower() not in {"0", "false", "off"}
        self._source_epoch = 0
        self._inferred_source_epoch = 0
        self._last_inference_synthetic = False
        self._evidence = deque()
        self._evidence_bytes = 0
        self._generation = 0
        self._threads: List[threading.Thread] = []
        self._started_at = time.monotonic()
        self._failures = FailureLog(logger, f"stream_id={stream_id!r} session_id={session_id!r}")

        self.frames_processed = 0
        self.decode_fps = 0.0
        self.inference_fps = 0.0
        self.infer_latency_ms = 0.0
        self.events_emitted = 0
        self.frames_dropped = 0
        self.last_detection_at = 0.0
        self.frame_width = 0
        self.frame_height = 0
        self.analysis_width = 0
        self.analysis_height = 0
        self.input_fps = 0.0
        self.input_codec = ""
        self.decoder_backend = ""
        self.using_synthetic_fallback = False
        self.source_kind = self._classify_source(source_url)
        self._mock_step = 0
        self._logged_first_frame = False
        self._awaiting_keyframe = False
        self._jpeg_lock = threading.Lock()
        self._jpeg_encode_lock = threading.Lock()
        self._latest_frame: Optional[np.ndarray] = None
        self._latest_jpeg: Optional[bytes] = None
        self._latest_frame_is_synthetic = False
        self._last_frame_ts = time.time()
        # The decoder owns this resource; the watchdog only requests reconnection.
        self._cap_ref: dict = {"cap": None}
        self.audio_listener: Optional[AudioListener] = None

    @staticmethod
    def _classify_source(source_url: str) -> str:
        if not source_url or source_url.startswith("mock://"):
            return "mock"
        if source_url.startswith(("rtsp://", "rtsps://")):
            return "rtsp"
        if source_url.startswith(("http://", "https://")):
            return "http"
        return "file_or_local"

    @staticmethod
    def _fourcc_name(value: float) -> str:
        code = int(value)
        name = "".join(chr((code >> (8 * i)) & 0xFF) for i in range(4)).strip("\x00 ")
        return name if name and all(32 <= ord(char) <= 126 for char in name) else ""

    def start(self) -> None:
        self._started_at = time.monotonic()
        self._threads = [threading.Thread(target=self._heartbeat_loop, name=f"hb-{self.stream_id}", daemon=True)]
        if self.pipeline.enabled.intersection({"person", "pet", "pose", "fire", "smoke"}):
            self._threads.extend(
                threading.Thread(target=target, name=f"{name}-{self.stream_id}", daemon=True)
                for name, target in (("dec", self._decode_loop), ("inf", self._infer_loop), ("wd", self._watchdog_loop))
            )
        for t in self._threads:
            t.start()
        self.audio_listener = AudioListener.start_if_available(
            self.source_url, self.pipeline.audio, self._on_audio_event
        )
        self.publisher.renew_lease(self.stream_id, self.session_id, ttl_sec=30)
        logger.info(
            "operation=session_start status=running stream_id=%r session_id=%r source_kind=%s "
            "target_fps=%d resolution=%s calibration_version=%d loaded_detectors=%r degraded=%s audio_active=%s",
            self.stream_id, self.session_id, self.source_kind, self.target_fps, self.analysis_resolution,
            self.calibration_version, self.pipeline.loaded_detectors, self.pipeline.degraded,
            self.audio_listener is not None,
        )

    def stop(self) -> None:
        started = time.monotonic()
        self._stop.set()
        self._clear_live_detections()
        with self._live_lock:
            self._evidence.clear()
            self._evidence_bytes = 0
        with self._jpeg_lock:
            self._latest_frame = None
            self._latest_jpeg = None
        self._drain_frames()
        cap = self._cap_ref.get("cap")
        if isinstance(cap, IntelCapture):
            cap.interrupt()
        if self.audio_listener is not None:
            self.audio_listener.stop(wait=False)
        # The decoder owns VideoCapture. Let any in-flight native read unwind
        # on that thread without holding up the session registry.
        deadline = time.monotonic() + 0.25
        for t in self._threads:
            t.join(timeout=max(0.0, deadline - time.monotonic()))
        with self._lease_lock:
            self.publisher.release_lease(self.stream_id)
        alive = [t.name for t in self._threads if t.is_alive()]
        logger.log(
            logging.WARNING if alive else logging.INFO,
            "operation=session_stop status=%s stream_id=%r session_id=%r elapsed_ms=%.0f uptime_sec=%.1f "
            "frames_processed=%d frames_dropped=%d events_emitted=%d pending_threads=%r",
            "incomplete" if alive else "stopped", self.stream_id, self.session_id,
            (time.monotonic() - started) * 1000, time.monotonic() - self._started_at,
            self.frames_processed, self.frames_dropped, self.events_emitted, alive,
        )

    def _on_audio_event(self, ev: dict) -> None:
        with self._pipeline_lock:
            self._emit_audio_event(ev)

    def _emit_audio_event(self, ev: dict) -> None:
        now = time.time()
        evt = self.pipeline._make_event(
            session_id=self.session_id,
            stream_id=self.stream_id,
            det_type=ev["type"],
            confidence=ev["confidence"],
            bbox={"x": 0.0, "y": 0.0, "w": 0.0, "h": 0.0},
            track_id="audio0",
            pts_ms=int(now * 1000),
            wall_time_ms=int(now * 1000),
            calibration_version=self.calibration_version,
            payload={"source": "audio"},
        )
        self._publish_detection(evt)

    def _publish_detection(self, evt: dict) -> None:
        if self._stop.is_set() or not meets_confidence(evt.get("confidence"), self.confidence_threshold):
            return
        if self.publisher.publish_detection(evt):
            self.events_emitted += 1
            self.last_detection_at = time.time()

    def reset(self, new_calibration_version: Optional[int] = None) -> None:
        with self._pipeline_lock:
            if (new_calibration_version is not None and new_calibration_version > 0
                    and new_calibration_version < self.calibration_version):
                # A delayed RPC must never roll the analyzer back after a newer
                # calibration has already been applied to this session.
                return
            if new_calibration_version is not None and new_calibration_version > 0:
                self.calibration_version = new_calibration_version
            self._generation += 1
            self.pipeline.reset()
            self._clear_live_detections()
            # Drain bounded queue. A frame already being decoded carries the
            # old generation and will also be discarded by the inference loop.
            self._drain_frames()
            self._reset_req.set()

    def _drain_frames(self) -> None:
        while True:
            try:
                self.frame_queue.get_nowait()
            except queue.Empty:
                return

    def _enqueue_drop_oldest(self, item) -> None:
        if self._stop.is_set():
            return
        try:
            self.frame_queue.put_nowait(item)
        except queue.Full:
            try:
                self.frame_queue.get_nowait()
                self.frames_dropped += 1
            except queue.Empty:
                pass
            try:
                self.frame_queue.put_nowait(item)
            except queue.Full:
                pass

    @property
    def has_frame(self) -> bool:
        return self._latest_frame is not None

    def _get_preview_jpeg(self, camera_only: bool) -> Optional[bytes]:
        # Share the encoding across viewers without blocking the capture thread.
        with self._jpeg_encode_lock:
            with self._jpeg_lock:
                frame = self._latest_frame
                captured_at = self._last_frame_ts
                if frame is None or (camera_only and (self._latest_frame_is_synthetic or time.time() - captured_at > 5.0)):
                    return None
                if self._latest_jpeg is not None:
                    return self._latest_jpeg
            ok, buf = cv2.imencode(".jpg", frame, [int(cv2.IMWRITE_JPEG_QUALITY), 75])
            if not ok or (camera_only and time.time() - captured_at > 5.0):
                return None
            data = buf.tobytes()
            with self._jpeg_lock:
                if frame is self._latest_frame and captured_at == self._last_frame_ts:
                    self._latest_jpeg = data
            return data

    def get_latest_jpeg(self) -> Optional[bytes]:
        return self._get_preview_jpeg(camera_only=False)

    def _clear_live_detections(self) -> None:
        with self._live_lock:
            self._live_frame = {}
            self._snapshot_frame = None
            self._preview_jpeg = None

    def get_live_detections(self, include_image: bool = False, after: str = "") -> dict:
        with self._live_lock:
            frame = copy.deepcopy(self._live_frame)
            wall_time_ms = frame.get("wall_time_ms")
            age_ms = max(0, int(time.time() * 1000) - wall_time_ms) if wall_time_ms is not None else None
            active = not self._stop.is_set()
            fresh = active and age_ms is not None and age_ms < 3000
            result = {
                "stream_id": self.stream_id, "session_id": self.session_id,
                "analysis_active": active, "wall_time_ms": wall_time_ms, "frame_age_ms": age_ms,
                "frame_width": frame.get("frame_width", 0), "frame_height": frame.get("frame_height", 0),
                "confidence_threshold": self.confidence_threshold,
                "detections": frame.get("detections", []) if fresh else [],
            }
            if include_image and fresh and self._snapshot_frame is not None:
                result["frame_id"] = frame["frame_id"]
                if after == frame["frame_id"]:
                    result["detections"] = []
                else:
                    if self._preview_jpeg is None:
                        self._preview_jpeg = self._encode_jpeg(self._snapshot_frame)
                    if self._preview_jpeg is not None:
                        result["jpeg"] = self._preview_jpeg
            return result

    @staticmethod
    def _encode_jpeg(frame: np.ndarray) -> Optional[bytes]:
        ok, buf = cv2.imencode(".jpg", frame, [int(cv2.IMWRITE_JPEG_QUALITY), 75])
        return buf.tobytes() if ok else None

    def _prune_evidence(self, now: float) -> None:
        while self._evidence and (
            now - self._evidence[0][0] > EVIDENCE_MAX_AGE
            or self._evidence_bytes > EVIDENCE_MAX_BYTES
            or len(self._evidence) > EVIDENCE_MAX_FRAMES
        ):
            _, _, jpeg = self._evidence.popleft()
            self._evidence_bytes -= len(jpeg)

    def get_event_frame(self, event_id: str) -> Optional[bytes]:
        with self._live_lock:
            self._prune_evidence(time.monotonic())
            if self._stop.is_set():
                return None
            return next((jpeg for _, ids, jpeg in reversed(self._evidence) if event_id in ids), None)

    def get_latest_camera_jpeg(self) -> Optional[bytes]:
        """Return a fresh camera frame, never a synthetic offline fallback."""
        return self._get_preview_jpeg(camera_only=True)

    def get_camera_snapshot_with_boxes(self) -> Optional[tuple[bytes, bytes, int]]:
        with self._live_lock:
            frame = self._snapshot_frame
            detections = self._live_frame.get("detections", [])
            frame_ms = self._live_frame.get("wall_time_ms", 0)
            synthetic = self._live_frame.get("synthetic", False)
        if frame is None or synthetic or self._stop.is_set() or int(time.time() * 1000) - frame_ms > 3000:
            return None

        annotated = frame.copy()
        height, width = frame.shape[:2]
        palette = {"PERSON": (50, 220, 90), "PET": (240, 190, 35), "FIRE": (50, 75, 255), "SMOKE": (230, 210, 190)}
        stroke = max(2, round(min(width, height) / 300))
        font_scale = max(0.45, min(width, height) / 1100)
        has_box = False
        for detection in detections:
            box = detection.get("bbox")
            if not box:
                continue
            x, y, w, h = (box.get(key, 0) for key in ("x", "y", "w", "h"))
            if not all(math.isfinite(value) for value in (x, y, w, h)):
                continue
            left = min(width - 1, max(0, round(x * width)))
            top = min(height - 1, max(0, round(y * height)))
            right = min(width - 1, max(0, round((x + w) * width)))
            bottom = min(height - 1, max(0, round((y + h) * height)))
            if left >= right or top >= bottom:
                continue
            kind = detection.get("type", "")
            if kind not in palette:
                continue
            label = detection.get("payload", {}).get("species", kind).upper()
            shade = palette[kind]
            cv2.rectangle(annotated, (left, top), (right, bottom), shade, stroke)
            origin = (left + stroke, top - 6 if top > 25 else min(bottom, top + 22))
            cv2.putText(annotated, label, origin, cv2.FONT_HERSHEY_SIMPLEX, font_scale, (0, 0, 0), stroke + 2)
            cv2.putText(annotated, label, origin, cv2.FONT_HERSHEY_SIMPLEX, font_scale, shade, stroke)
            has_box = True
        if not has_box:
            return None
        options = [int(cv2.IMWRITE_JPEG_QUALITY), 75]
        raw_ok, raw = cv2.imencode(".jpg", frame, options)
        boxed_ok, boxed = cv2.imencode(".jpg", annotated, options)
        if not raw_ok or not boxed_ok:
            return None
        return raw.tobytes(), boxed.tobytes(), frame_ms

    def _update_latest_jpeg(self, frame: np.ndarray, is_synthetic: bool = False) -> None:
        with self._jpeg_lock:
            if self._stop.is_set():
                return
            self._latest_frame = frame
            self._latest_jpeg = None
            self._latest_frame_is_synthetic = is_synthetic
            self._last_frame_ts = time.time()

    def _release_cap(self) -> None:
        cap = self._cap_ref.get("cap")
        if cap is not None:
            self._source_epoch += 1
            try:
                cap.release()
            except Exception:
                pass
        self._cap_ref["cap"] = None

    def _watchdog_loop(self) -> None:
        """Detect decode stalls (e.g. OpenCV H.265 read() blocking on flaky
        camera RTSP) and force a decoder reconnect so the preview never
        freezes on a stale frame."""
        while not self._stop.wait(3.0):
            with self._live_lock:
                self._prune_evidence(time.monotonic())
            if self.source_url.startswith("mock://") or not self.source_url:
                continue
            if not self.has_frame:
                continue  # 尚无首帧，cap 初始化中，跳过
            stale_for = time.time() - self._last_frame_ts
            if stale_for > 10.0:
                self._failures.failed("decode_stall", "frame_timeout", f"frame_age_sec={stale_for:.0f}")
                # VideoCapture.release() must run on the decoding thread; doing
                # it concurrently with FFmpeg read() can crash the process.
                self._reset_req.set()

    def _decode_loop(self) -> None:
        interval = 1.0 / self.target_fps
        is_mock = self.source_url.startswith("mock://") or not self.source_url
        next_sample = 0.0
        live_source = self.source_url.startswith(("rtsp://", "rtsps://", "http://", "https://"))
        use_intel = os.getenv("ANALYZER_VIDEO_DECODER") == "vaapi" and self.source_url.startswith(("rtsp://", "rtsps://"))
        retry_intel_at = 0.0
        fps_count = 0
        fps_t0 = time.time()

        while not self._stop.is_set():
            try:
                generation = self._generation
                if self._reset_req.is_set():
                    self._reset_req.clear()
                    self._release_cap()

                frame = None
                frame_is_synthetic = False
                hardware = False
                if not is_mock:
                    cap = self._cap_ref.get("cap")
                    if cap is None:
                        if use_intel and time.monotonic() >= retry_intel_at:
                            try:
                                cap = IntelCapture(self.source_url, self.target_fps, self._stop, self.analysis_resolution)
                                self._cap_ref["cap"] = cap
                                self.input_fps, self.input_codec = cap.input_fps, cap.codec
                                self.decoder_backend = "FFmpeg/VAAPI"
                                self._awaiting_keyframe = False
                            except Exception as exc:
                                retry_intel_at = time.monotonic() + 60
                                self._failures.failed("hardware_decode", type(exc).__name__)
                        if cap is None and live_source:
                            # Both timeout properties are open-only in FFmpeg.
                            cap = cv2.VideoCapture(self.source_url, cv2.CAP_FFMPEG, [
                                cv2.CAP_PROP_OPEN_TIMEOUT_MSEC, 8000,
                                cv2.CAP_PROP_READ_TIMEOUT_MSEC, 8000,
                            ])
                        elif cap is None:
                            cap = cv2.VideoCapture(self.source_url)
                        self._cap_ref["cap"] = cap
                        if cap is not None and not isinstance(cap, IntelCapture) and cap.isOpened():
                            try:
                                self.input_fps = round(float(cap.get(cv2.CAP_PROP_FPS)), 2)
                                self.input_codec = self._fourcc_name(cap.get(cv2.CAP_PROP_FOURCC))
                                self.decoder_backend = str(cap.getBackendName())
                                # Starting an RTSP decoder mid-GOP can produce
                                # concealed HEVC frames with missing references.
                                # Wait for an independently decodable picture
                                # before publishing preview or inference frames.
                                self._awaiting_keyframe = _supports_frame_type(cap)
                            except cv2.error:
                                # Some OpenCV backends do not expose stream metadata.
                                self._awaiting_keyframe = False
                    hardware = isinstance(cap, IntelCapture)
                    if hardware or (cap is not None and cap.isOpened()):
                        if hardware:
                            try:
                                ok, f = cap.read()
                                if ok:
                                    self._failures.recovered("hardware_decode")
                            except (OSError, EOFError, cv2.error) as exc:
                                retry_intel_at = time.monotonic() + 60
                                self._failures.failed("hardware_decode", type(exc).__name__)
                                ok = False
                        elif live_source:
                            # Drain the live decoder, converting only sampled frames to BGR.
                            ok = cap.grab()
                            if ok and not self._awaiting_keyframe and time.monotonic() < next_sample:
                                continue
                            if ok:
                                ok, f = cap.retrieve()
                        else:
                            ok, f = cap.read()
                        if ok:
                            if not _frame_ready_for_preview(cap, self._awaiting_keyframe):
                                continue
                            self._awaiting_keyframe = False
                            frame = f
                            self._failures.recovered("decode")
                            self._failures.recovered("decode_stall")
                            if not self._logged_first_frame:
                                self._logged_first_frame = True
                                h, w = f.shape[:2]
                                logger.info(
                                    "operation=decode status=first_frame stream_id=%r session_id=%r width=%d height=%d "
                                    "input_fps=%.2f codec=%r backend=%r elapsed_ms=%.0f",
                                    self.stream_id, self.session_id, w, h, self.input_fps, self.input_codec,
                                    self.decoder_backend, (time.monotonic() - self._started_at) * 1000,
                                )
                        else:
                            self._failures.failed("decode", "frame_read_failed; reconnecting")
                            self._release_cap()
                    else:
                        self._failures.failed("decode", "source_open_failed; reconnecting")
                        self._release_cap()
                    if frame is None and not self.mock_fallback:
                        time.sleep(0.5)
                        continue

                if frame is None:
                    self._mock_step += 1
                    frame = make_synthetic_frame(self.stream_id, self._mock_step)
                    frame_is_synthetic = True
                    if not is_mock and not self.using_synthetic_fallback:
                        logger.warning("operation=decode status=synthetic_fallback stream_id=%r session_id=%r",
                                       self.stream_id, self.session_id)
                    self.using_synthetic_fallback = not is_mock
                else:
                    if self.using_synthetic_fallback:
                        logger.info("operation=decode status=camera_restored stream_id=%r session_id=%r",
                                    self.stream_id, self.session_id)
                    self.using_synthetic_fallback = False

                hardware = hardware and not frame_is_synthetic
                if hardware:
                    self.frame_width, self.frame_height = cap.width, cap.height
                else:
                    self.frame_height, self.frame_width = frame.shape[:2]

                now = time.time()
                if self._stop.is_set():
                    break
                if hardware or time.monotonic() >= next_sample:
                    next_sample = time.monotonic() + interval
                    pts_ms = int(now * 1000)
                    analysis_frame = frame if hardware else resize_for_analysis(frame, self.analysis_resolution)
                    self.analysis_height, self.analysis_width = analysis_frame.shape[:2]
                    self._update_latest_jpeg(analysis_frame, frame_is_synthetic)
                    if not self._stop.is_set():
                        self._sample_number += 1
                        self._enqueue_drop_oldest((
                            analysis_frame, pts_ms, now, generation, frame_is_synthetic,
                            time.monotonic(), self._source_epoch, self._sample_number,
                        ))
                    fps_count += 1
                    if now - fps_t0 >= 2.0:
                        self.decode_fps = round(fps_count / (now - fps_t0), 2)
                        fps_count = 0
                        fps_t0 = now
                elif not live_source or frame_is_synthetic:
                    time.sleep(min(0.05, interval / 2))
            except Exception as exc:  # noqa: BLE001
                self._failures.failed("decode", type(exc).__name__)
                self._release_cap()
                time.sleep(0.5)
        self._release_cap()
        if self._stop.is_set():
            self._drain_frames()

    def _infer_loop(self) -> None:
        fps_t0 = time.time()
        fps_count = 0
        while not self._stop.is_set():
            try:
                frame, pts_ms, now, generation, *flags = self.frame_queue.get(timeout=0.5)
            except queue.Empty:
                continue
            try:
                with self._pipeline_lock:
                    if self._stop.is_set() or generation != self._generation:
                        continue
                    if len(flags) > 1 and time.monotonic() - flags[1] > FRAME_MAX_AGE:
                        self.frames_dropped += 1
                        continue
                    if len(flags) > 2:
                        source_epoch = flags[2]
                        if source_epoch != self._inferred_source_epoch:
                            self.pipeline.pet_tracker.reset()
                            self.pipeline.pet_species.clear()
                            self._inferred_source_epoch = source_epoch
                    self._infer_frame(
                        frame, pts_ms, now, frame_is_synthetic=flags[0] if flags else False,
                        frame_number=flags[3] if len(flags) > 3 else None,
                    )
                    self._failures.recovered("inference")
                    fps_count += 1
                    elapsed = time.time() - fps_t0
                    if elapsed >= 2.0:
                        self.inference_fps = round(fps_count / elapsed, 2)
                        fps_count = 0
                        fps_t0 = time.time()
            except Exception as exc:  # noqa: BLE001 -- Keep the worker running without logging private source URLs.
                self._clear_live_detections()
                self._failures.failed("inference", type(exc).__name__)

    def _infer_frame(
        self, frame: np.ndarray, pts_ms: int, now: float,
        frame_is_synthetic: bool = False, frame_number: int | None = None,
    ) -> None:
        t0 = time.perf_counter()
        self._frame_number = frame_number if frame_number is not None else self._frame_number + 1
        if self._last_inference_synthetic and not frame_is_synthetic:
            self.pipeline.pet_tracker.reset()
            self.pipeline.pet_species.clear()
        self._last_inference_synthetic = frame_is_synthetic
        try:
            events = self.pipeline.process_frame(
                frame=frame,
                session_id=self.session_id,
                stream_id=self.stream_id,
                calibration_version=self.calibration_version,
                pts_ms=pts_ms,
                now=now,
            )
        except Exception:
            self._publish_frame_summary(pts_ms, now, "failed")
            raise
        self.infer_latency_ms = round((time.perf_counter() - t0) * 1000.0, 2)
        frame_index = self.frames_processed
        self.frames_processed += 1
        # Encode only frames that can become alert evidence, and share the same
        # bytes with live preview. Other frames are encoded only on demand.
        evidence_jpeg = self._encode_jpeg(frame) if events and not frame_is_synthetic and not self._stop.is_set() else None
        preview_available = any(model is not None for model in (self.pipeline.det, self.pipeline.pose, self.pipeline.fire))
        with self._live_lock:
            if self._stop.is_set():
                return
            detections = copy.deepcopy(self.pipeline.live_detections)
            self._live_frame = {
                "wall_time_ms": int(now * 1000), "frame_width": frame.shape[1], "frame_height": frame.shape[0],
                "detections": detections, "frame_id": f"{self.session_id}:{self._frame_number}", "synthetic": frame_is_synthetic,
            }
            self._snapshot_frame = frame if preview_available and (not frame_is_synthetic or self.source_kind == "mock") else None
            self._preview_jpeg = evidence_jpeg
            captured = time.monotonic()
            if evidence_jpeg and len(evidence_jpeg) <= EVIDENCE_MAX_BYTES:
                self._evidence.append((captured, {event["event_id"] for event in events}, evidence_jpeg))
                self._evidence_bytes += len(evidence_jpeg)
            self._prune_evidence(captured)

        if evidence_jpeg:
            with self._jpeg_lock:
                if not self._stop.is_set() and self._latest_frame is frame:
                    self._latest_jpeg = evidence_jpeg

        # In pure mock:// mode when ONNX detects nothing on synthetic shapes, emit a realistic periodic person/pet heartbeat event
        if not events and "person" in self.pipeline.enabled and self.source_url.startswith("mock://") and frame_index % 5 == 0:
            t = now
            px = round(0.5 + 0.25 * math.sin(t * 0.6), 3)
            events.append(
                self.pipeline._make_event(
                    session_id=self.session_id,
                    stream_id=self.stream_id,
                    det_type="PERSON",
                    confidence=0.91,
                    bbox={"x": max(0.05, px - 0.08), "y": 0.35, "w": 0.16, "h": 0.38},
                    track_id="t1",
                    pts_ms=pts_ms,
                    wall_time_ms=int(now * 1000),
                    calibration_version=self.calibration_version,
                    payload={"moved": True, "posture": "stand", "synthetic": True, "degraded": self.pipeline.degraded},
                )
            )

        for evt in events:
            self._publish_detection(evt)
        self._publish_frame_summary(pts_ms, now, "synthetic" if frame_is_synthetic else "")

    def _publish_frame_summary(self, pts_ms: int, now: float, status: str) -> None:
        if self._stop.is_set() or not self.publish_rule_frames:
            return
        self.publisher.publish_frame({
            "kind": "analysis_frame", "version": 1, "stream_id": self.stream_id,
            "session_id": self.session_id, "frame_id": self._frame_number,
            "source_epoch": self._inferred_source_epoch,
            "wall_time_ms": int(now * 1000), "pts": {"value": pts_ms, "timebase": "1/1000"},
            "calibration_version": self.calibration_version,
            "capabilities": {"PERSON": status, "PET": status} if status else self.pipeline.frame_capabilities,
            "targets": [] if status else self.pipeline.frame_targets,
        })

    def _heartbeat_loop(self) -> None:
        while not self._stop.wait(10.0):
            with self._lease_lock:
                if self._stop.is_set():
                    return
                self.publisher.renew_lease(self.stream_id, self.session_id, ttl_sec=30)
