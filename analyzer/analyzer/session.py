from __future__ import annotations

import logging
import math
import queue
import threading
import time
from typing import List, Optional
import cv2
import numpy as np

from analyzer.detectors.pipeline import DetectorPipeline
from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, confidence_threshold as normalize_threshold, meets_confidence
from analyzer.models.audio import AudioListener
from analyzer.publisher import EventPublisher

logger = logging.getLogger("analyzer.session")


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
    ) -> None:
        self.session_id = session_id
        self.stream_id = stream_id
        self.source_url = source_url
        self.calibration_version = calibration_version
        self.target_fps = max(1, min(target_fps or 5, 15))
        self.publisher = publisher
        self.mock_fallback = mock_fallback
        self.confidence_threshold = normalize_threshold(confidence_threshold)

        self.pipeline = DetectorPipeline(
            model_dir, enabled_detectors, ort_threads=ort_threads,
            confidence_threshold=self.confidence_threshold,
        )
        self.frame_queue: queue.Queue = queue.Queue(maxsize=8)  # Bounded queue: drop oldest on full
        self._stop = threading.Event()
        self._reset_req = threading.Event()
        self._pipeline_lock = threading.Lock()
        self._generation = 0
        self._threads: List[threading.Thread] = []

        self.frames_processed = 0
        self.decode_fps = 0.0
        self.inference_fps = 0.0
        self.infer_latency_ms = 0.0
        self.events_emitted = 0
        self.frames_dropped = 0
        self.last_detection_at = 0.0
        self.frame_width = 0
        self.frame_height = 0
        self.input_fps = 0.0
        self.input_codec = ""
        self.decoder_backend = ""
        self.using_synthetic_fallback = False
        self.source_kind = self._classify_source(source_url)
        self._mock_step = 0
        self._logged_first_frame = False
        self._jpeg_lock = threading.Lock()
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
        t_dec = threading.Thread(target=self._decode_loop, name=f"dec-{self.stream_id}", daemon=True)
        t_inf = threading.Thread(target=self._infer_loop, name=f"inf-{self.stream_id}", daemon=True)
        t_hb = threading.Thread(target=self._heartbeat_loop, name=f"hb-{self.stream_id}", daemon=True)
        t_wd = threading.Thread(target=self._watchdog_loop, name=f"wd-{self.stream_id}", daemon=True)
        self._threads = [t_dec, t_inf, t_hb, t_wd]
        for t in self._threads:
            t.start()
        self.audio_listener = AudioListener.start_if_available(
            self.source_url, self.pipeline.audio, self._on_audio_event
        )
        self.publisher.renew_lease(self.stream_id, self.session_id, ttl_sec=30)

    def stop(self) -> None:
        self._stop.set()
        if self.audio_listener is not None:
            self.audio_listener.stop()
        for t in self._threads:
            t.join(timeout=9.0 if t.name.startswith("dec-") else 2.0)
        self.publisher.release_lease(self.stream_id)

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
            if new_calibration_version is not None and new_calibration_version > 0:
                self.calibration_version = new_calibration_version
            self._generation += 1
            self.pipeline.reset()
            # Drain bounded queue. A frame already being decoded carries the
            # old generation and will also be discarded by the inference loop.
            while not self.frame_queue.empty():
                try:
                    self.frame_queue.get_nowait()
                except queue.Empty:
                    break
            self._reset_req.set()

    def _enqueue_drop_oldest(self, item) -> None:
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

    def get_latest_jpeg(self) -> Optional[bytes]:
        with self._jpeg_lock:
            return self._latest_jpeg

    def get_latest_camera_jpeg(self) -> Optional[bytes]:
        """Return a fresh camera frame, never a synthetic offline fallback."""
        with self._jpeg_lock:
            if self._latest_jpeg is None or self._latest_frame_is_synthetic:
                return None
            if time.time() - self._last_frame_ts > 5.0:
                return None
            return self._latest_jpeg

    def _update_latest_jpeg(self, frame: np.ndarray, is_synthetic: bool = False) -> None:
        ok, buf = cv2.imencode(".jpg", frame, [int(cv2.IMWRITE_JPEG_QUALITY), 75])
        if ok:
            with self._jpeg_lock:
                self._latest_jpeg = buf.tobytes()
                self._latest_frame_is_synthetic = is_synthetic
            self._last_frame_ts = time.time()

    def _release_cap(self) -> None:
        cap = self._cap_ref.get("cap")
        if cap is not None:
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
            if self.source_url.startswith("mock://") or not self.source_url:
                continue
            if self._latest_jpeg is None:
                continue  # 尚无首帧，cap 初始化中，跳过
            stale_for = time.time() - self._last_frame_ts
            if stale_for > 10.0:
                logger.warning("[session] %s decode stalled %.0fs, forcing reconnect", self.stream_id, stale_for)
                # VideoCapture.release() must run on the decoding thread; doing
                # it concurrently with FFmpeg read() can crash the process.
                self._reset_req.set()

    def _decode_loop(self) -> None:
        interval = 1.0 / self.target_fps
        is_mock = self.source_url.startswith("mock://") or not self.source_url
        last_t = time.time()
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
                if not is_mock:
                    cap = self._cap_ref.get("cap")
                    if cap is None:
                        if self.source_url.startswith(("rtsp://", "rtsps://", "http://", "https://")):
                            # Both timeout properties are open-only in FFmpeg.
                            cap = cv2.VideoCapture(self.source_url, cv2.CAP_FFMPEG, [
                                cv2.CAP_PROP_OPEN_TIMEOUT_MSEC, 8000,
                                cv2.CAP_PROP_READ_TIMEOUT_MSEC, 8000,
                            ])
                        else:
                            cap = cv2.VideoCapture(self.source_url)
                        self._cap_ref["cap"] = cap
                        if cap is not None and cap.isOpened():
                            try:
                                self.input_fps = round(float(cap.get(cv2.CAP_PROP_FPS)), 2)
                                self.input_codec = self._fourcc_name(cap.get(cv2.CAP_PROP_FOURCC))
                                self.decoder_backend = str(cap.getBackendName())
                            except cv2.error:
                                # Some OpenCV backends do not expose stream metadata.
                                pass
                    if cap is not None and cap.isOpened():
                        ok, f = cap.read()
                        if ok:
                            frame = f
                            if not self._logged_first_frame:
                                self._logged_first_frame = True
                                h, w = f.shape[:2]
                                logger.info("First real frame decoded for %s: %dx%d", self.stream_id, w, h)
                        else:
                            self._release_cap()
                    else:
                        self._release_cap()
                    if frame is None and not self.mock_fallback:
                        time.sleep(0.5)
                        continue

                if frame is None:
                    self._mock_step += 1
                    frame = make_synthetic_frame(self.stream_id, self._mock_step)
                    frame_is_synthetic = True
                    self.using_synthetic_fallback = not is_mock
                else:
                    self.using_synthetic_fallback = False

                self.frame_height, self.frame_width = frame.shape[:2]

                now = time.time()
                if now - last_t >= interval:
                    last_t = now
                    pts_ms = int(now * 1000)
                    self._update_latest_jpeg(frame, frame_is_synthetic)
                    self._enqueue_drop_oldest((frame, pts_ms, now, generation))
                    fps_count += 1
                    if now - fps_t0 >= 2.0:
                        self.decode_fps = round(fps_count / (now - fps_t0), 2)
                        fps_count = 0
                        fps_t0 = now
                else:
                    time.sleep(min(0.05, interval / 2))
            except Exception as exc:  # noqa: BLE001
                logger.warning("[session] decode loop %s error: %s", self.stream_id, exc)
                self._release_cap()
                time.sleep(0.5)
        self._release_cap()

    def _infer_loop(self) -> None:
        fps_t0 = time.time()
        fps_count = 0
        while not self._stop.is_set():
            try:
                frame, pts_ms, now, generation = self.frame_queue.get(timeout=0.5)
            except queue.Empty:
                continue
            try:
                with self._pipeline_lock:
                    if self._stop.is_set() or generation != self._generation:
                        continue
                    self._infer_frame(frame, pts_ms, now)
                    fps_count += 1
                    elapsed = time.time() - fps_t0
                    if elapsed >= 2.0:
                        self.inference_fps = round(fps_count / elapsed, 2)
                        fps_count = 0
                        fps_t0 = time.time()
            except Exception:
                logger.exception("[session] inference failed for %s; continuing with next frame", self.stream_id)

    def _infer_frame(self, frame: np.ndarray, pts_ms: int, now: float) -> None:
        t0 = time.perf_counter()
        events = self.pipeline.process_frame(
            frame=frame,
            session_id=self.session_id,
            stream_id=self.stream_id,
            calibration_version=self.calibration_version,
            pts_ms=pts_ms,
            now=now,
        )
        self.infer_latency_ms = round((time.perf_counter() - t0) * 1000.0, 2)

        # In pure mock:// mode when ONNX detects nothing on synthetic shapes, emit a realistic periodic person/pet heartbeat event
        if not events and "person" in self.pipeline.enabled and self.source_url.startswith("mock://") and self.frames_processed % 5 == 0:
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
        self.frames_processed += 1

    def _heartbeat_loop(self) -> None:
        while not self._stop.wait(10.0):
            self.publisher.renew_lease(self.stream_id, self.session_id, ttl_sec=30)
