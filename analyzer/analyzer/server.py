from __future__ import annotations

import argparse
import functools
import json
import logging
import re
import signal
import threading
import time
from concurrent import futures
from typing import Dict

from analyzer.config import AnalyzerConfig
from analyzer.startup import check_redis, load_startup_config, run_check

logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(name)s] %(levelname)s: %(message)s")
logger = logging.getLogger("analyzer.server")

# Diagnose configuration before importing the inference/runtime dependencies.
# --check never constructs a servicer, loads models or opens listening ports.
_cli_config = None
if __name__ == "__main__":
    parser = argparse.ArgumentParser(description="Analyzer service with masked startup diagnostics")
    parser.add_argument("--check", action="store_true", help="check configuration, Python dependencies and Redis without starting the service")
    args = parser.parse_args()
    _cli_config = load_startup_config(logger)
    if _cli_config is None:
        raise SystemExit(1)
    if args.check:
        raise SystemExit(run_check(_cli_config, logger))

try:
    import grpc

    from analyzer.analysis_resolution import resolution_from_config
    from analyzer.auth import ServiceAuthInterceptor
    from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, threshold_from_config
    from analyzer.health import start_health_server
    from analyzer.model_manager import ModelManager
    from analyzer.pb.analyzer.v1 import analyzer_pb2, analyzer_pb2_grpc
    from analyzer.pb.common.v1 import types_pb2
    from analyzer.publisher import EventPublisher
    from analyzer.session import StreamSession
except (ImportError, RuntimeError, OSError):
    if __name__ == "__main__":
        logger.error("[analyzer] Python dependency check FAILED; install the analyzer package dependencies")
        raise SystemExit(1) from None
    raise

DET_TYPE_MAP = {
    "PERSON": types_pb2.PERSON,
    "PET": types_pb2.PET,
    "POSE": types_pb2.POSE,
    "FIRE": types_pb2.FIRE,
    "SMOKE": types_pb2.SMOKE,
    "AUDIO_ALARM": types_pb2.AUDIO_ALARM,
    "GLASS_BREAK": types_pb2.GLASS_BREAK,
    "CRY": types_pb2.CRY,
    "SCREAM": types_pb2.SCREAM,
    "PET_VOCAL": types_pb2.PET_VOCAL,
}


def enabled_detectors_from_request(request):
    # Protobuf repeated fields cannot distinguish omitted from explicitly empty.
    # The config's presence marker preserves the user's all-detectors-off setting.
    try:
        config = json.loads(request.detector_config_json) if request.detector_config_json else {}
    except (TypeError, ValueError, UnicodeDecodeError):
        config = {}
    if isinstance(config, dict) and isinstance(config.get("enabled_detectors"), list):
        enabled = config["enabled_detectors"]
        if all(isinstance(detector, str) for detector in enabled):
            return enabled
    return list(request.enabled_detectors) or ["person", "pet", "pose", "fire", "smoke", "audio", "stgcn"]


def _logged_session_operation(method):
    @functools.wraps(method)
    def wrapped(self, request, context):
        started = time.monotonic()
        request_id = ""
        if context is not None:
            for key, value in context.invocation_metadata():
                if key == "x-request-id" and isinstance(value, str) and re.fullmatch(r"[A-Za-z0-9._:-]{1,128}", value):
                    request_id = value
                    break
        fields = (f"operation={method.__name__} stream_id={request.stream_id!r} "
                  f"session_id={request.session_id!r} request_id={request_id!r}")
        logger.info("%s status=started", fields)
        try:
            result = method(self, request, context)
        except Exception as exc:
            # Runtime exception text can include the private source URL.
            logger.error("%s status=failed elapsed_ms=%.0f reason=%s", fields,
                         (time.monotonic() - started) * 1000, type(exc).__name__)
            raise
        logger.info("%s status=ok elapsed_ms=%.0f", fields, (time.monotonic() - started) * 1000)
        return result
    return wrapped


class AnalyzerServicer(analyzer_pb2_grpc.AnalyzerServiceServicer):
    def __init__(self, cfg: AnalyzerConfig, publisher: EventPublisher, model_manager: ModelManager | None = None) -> None:
        self.cfg = cfg
        self.publisher = publisher
        self.model_manager = model_manager
        self.started_at = time.time()
        self.lock = threading.Lock()
        self.sessions: Dict[str, StreamSession] = {}
        # Guarded by self.lock and retained after CloseSession: a delayed Open
        # must not replace a confirmed calibration with an older version.
        self._calibration_versions: Dict[str, int] = {}

    @_logged_session_operation
    def OpenSession(self, request, context):
        with self.lock:
            old = self.sessions.get(request.stream_id)
            calibration_version = max(
                1, request.calibration_version,
                self._calibration_versions.get(request.stream_id, 0),
                getattr(old, "calibration_version", 0),
            )
            # Remember before replacing the session so failed opens also retain
            # the version floor for subsequent delayed requests.
            self._calibration_versions[request.stream_id] = calibration_version
            enabled = enabled_detectors_from_request(request)
            if old is not None and (old.calibration_version != calibration_version or old.pipeline.enabled != set(enabled)):
                del self.sessions[request.stream_id]
                old.stop()
                old = None
            sess = StreamSession(
                session_id=request.session_id,
                stream_id=request.stream_id,
                source_url=request.internal_rtsp_url,
                calibration_version=calibration_version,
                target_fps=request.target_fps or self.cfg.target_fps,
                enabled_detectors=enabled,
                model_dir=self.cfg.model_dir,
                ort_threads=self.cfg.ort_threads,
                publisher=self.publisher,
                mock_fallback=self.cfg.mock_fallback,
                confidence_threshold=threshold_from_config(request.detector_config_json),
                analysis_resolution=resolution_from_config(request.detector_config_json),
                model_devices=self.model_manager.session_devices() if self.model_manager is not None else None,
            )
            # Model compilation can fail on the newly selected device. Keep
            # the current workers until the replacement models are ready.
            if old is not None:
                logger.info("operation=session_replace stream_id=%r old_session_id=%r session_id=%r",
                            request.stream_id, old.session_id, request.session_id)
                del self.sessions[request.stream_id]
                old.stop()
            sess.start()
            self.sessions[request.stream_id] = sess
            logger.info("operation=session_open stream_id=%r session_id=%r loaded_detectors=%r model_version=%r degraded=%s",
                        sess.stream_id, sess.session_id, sess.pipeline.loaded_detectors,
                        sess.pipeline.model_version, sess.pipeline.degraded)
            return analyzer_pb2.SessionAck(
                session_id=sess.session_id,
                analyzer_instance=self.cfg.instance_id,
                loaded_detectors=sess.pipeline.loaded_detectors,
                model_version=sess.pipeline.model_version,
                degraded=sess.pipeline.degraded,
            )

    @_logged_session_operation
    def CloseSession(self, request, context):
        with self.lock:
            sess = self.sessions.get(request.stream_id)
            if sess is not None and (not request.session_id or request.session_id == sess.session_id):
                self._calibration_versions[request.stream_id] = max(
                    self._calibration_versions.get(request.stream_id, 0),
                    getattr(sess, "calibration_version", 0),
                )
                del self.sessions[request.stream_id]
                sess.stop()
            else:
                logger.warning("operation=session_close status=ignored stream_id=%r session_id=%r reason=%s",
                               request.stream_id, request.session_id, "session_missing" if sess is None else "session_mismatch")
        return types_pb2.Empty()

    @_logged_session_operation
    def ResetSession(self, request, context):
        with self.lock:
            sess = self.sessions.get(request.stream_id)
            if sess is not None and (not request.session_id or request.session_id == sess.session_id):
                sess.reset(request.calibration_version)
                self._calibration_versions[request.stream_id] = max(
                    self._calibration_versions.get(request.stream_id, 0),
                    sess.calibration_version,
                )
                logger.info("operation=session_reset stream_id=%r session_id=%r calibration_version=%d",
                            request.stream_id, sess.session_id, sess.calibration_version)
            else:
                logger.warning("operation=session_reset status=ignored stream_id=%r session_id=%r reason=%s",
                               request.stream_id, request.session_id, "session_missing" if sess is None else "session_mismatch")
        return types_pb2.Empty()

    def Heartbeat(self, request, context):
        with self.lock:
            sess = self.sessions.get(request.stream_id)
            if sess is None or (request.session_id and request.session_id != sess.session_id):
                return analyzer_pb2.HeartbeatAck(session_id=request.session_id, status="missing")
            return analyzer_pb2.HeartbeatAck(
                session_id=sess.session_id,
                status="running",
                decode_fps=float(sess.decode_fps),
                frames_processed=int(sess.frames_processed),
                degraded=sess.pipeline.degraded,
            )

    def StreamDetections(self, request, context):
        q = self.publisher.subscribe()
        try:
            while context.is_active():
                try:
                    evt = q.get(timeout=0.5)
                except Exception:
                    continue
                if request.stream_id and evt.get("stream_id") != request.stream_id:
                    continue
                if request.session_id and evt.get("session_id") != request.session_id:
                    continue
                bbox = evt.get("bbox") or {}
                pts = evt.get("pts") or {}
                yield types_pb2.DetectionEvent(
                    event_id=evt["event_id"],
                    session_id=evt["session_id"],
                    stream_id=evt["stream_id"],
                    type=DET_TYPE_MAP.get(evt["type"], types_pb2.DETECTION_TYPE_UNSPECIFIED),
                    confidence=float(evt["confidence"]),
                    bbox=types_pb2.BBox(
                        x=float(bbox.get("x", 0)),
                        y=float(bbox.get("y", 0)),
                        w=float(bbox.get("w", 0)),
                        h=float(bbox.get("h", 0)),
                    ),
                    track_id=str(evt.get("track_id", "")),
                    pts=types_pb2.Pts(value=int(pts.get("value", 0)), timebase=str(pts.get("timebase", "1/1000"))),
                    wall_time_ms=int(evt.get("wall_time_ms", 0)),
                    calibration_version=int(evt.get("calibration_version", 1)),
                    model_version=str(evt.get("model_version", "")),
                    payload_json=json.dumps(evt.get("payload", {})).encode("utf-8"),
                )
        finally:
            self.publisher.unsubscribe(q)

    def Health(self, request, context):
        st = self.status_dict()
        total_frames = sum(s.get("frames_processed", 0) for s in st["sessions"].values())
        avg_fps = 0.0
        if st["sessions"]:
            avg_fps = round(sum(s.get("decode_fps", 0.0) for s in st["sessions"].values()) / len(st["sessions"]), 2)
        return types_pb2.HealthAck(
            status="ok",
            service="analyzer",
            instance_id=self.cfg.instance_id,
            uptime_sec=int(time.time() - self.started_at),
            details={
                "redis_ok": str(st["redis_ok"]).lower(),
                "sessions": str(len(st["sessions"])),
                "degraded": str(st["degraded"]).lower(),
                "frames_processed": str(total_frames),
                "decode_fps": str(avg_fps),
            },
        )

    def status_dict(self) -> dict:
        with self.lock:
            now = time.time()
            sess_info = {
                sid: {
                    "session_id": s.session_id,
                    "status": "stalled" if s.has_frame and now - s._last_frame_ts > 10.0 else "running",
                    "decode_fps": s.decode_fps,
                    "inference_fps": s.inference_fps,
                    "infer_latency_ms": s.infer_latency_ms,
                    "queue_depth": s.frame_queue.qsize(),
                    "queue_capacity": s.frame_queue.maxsize,
                    "frames_processed": s.frames_processed,
                    "frames_dropped": s.frames_dropped,
                    "events_emitted": s.events_emitted,
                    "last_detection_at": s.last_detection_at or None,
                    "has_frame": s.has_frame,
                    "last_frame_age_sec": round(max(0.0, now - s._last_frame_ts), 2) if s.has_frame else None,
                    "target_fps": s.target_fps,
                    "frame_width": s.frame_width,
                    "frame_height": s.frame_height,
                    "analysis_resolution": s.analysis_resolution,
                    "analysis_width": s.analysis_width,
                    "analysis_height": s.analysis_height,
                    "input_fps": s.input_fps,
                    "input_codec": s.input_codec,
                    "decoder_backend": s.decoder_backend,
                    "source_kind": s.source_kind,
                    "synthetic_fallback": s.using_synthetic_fallback,
                    "analysis_frame_version": 1 if s.publish_rule_frames else 0,
                    "enabled_detectors": sorted(s.pipeline.enabled),
                    "loaded_detectors": list(s.pipeline.loaded_detectors),
                    "model_backends": s.pipeline.model_backends,
                    "model_version": s.pipeline.model_version,
                    "audio_listener_active": s.audio_listener is not None,
                    "audio_source_available": s.audio_listener.source_available if s.audio_listener is not None else False,
                    "degraded": s.pipeline.degraded,
                }
                for sid, s in self.sessions.items()
            }
            degraded = any(s.pipeline.degraded for s in self.sessions.values())
        return {
            "status": "ok",
            "service": "analyzer",
            "instance_id": self.cfg.instance_id,
            "uptime_sec": int(time.time() - self.started_at),
            "redis_ok": self.publisher.ping(),
            "degraded": degraded,
            "sessions": sess_info,
        }

    def get_snapshot(self, stream_id: str):
        with self.lock:
            sess = self.sessions.get(stream_id)
        if sess is None:
            return None
        return sess.get_latest_camera_jpeg()

    def get_live_detections(self, stream_id: str, include_image: bool = False, after: str = "") -> dict:
        with self.lock:
            sess = self.sessions.get(stream_id)
        if sess is not None:
            return sess.get_live_detections(include_image, after)
        return {
            "stream_id": stream_id, "session_id": "", "analysis_active": False,
            "wall_time_ms": None, "frame_age_ms": None, "frame_width": 0, "frame_height": 0,
            "confidence_threshold": DEFAULT_CONFIDENCE_THRESHOLD, "detections": [],
        }

    def get_snapshot_with_boxes(self, stream_id: str):
        with self.lock:
            sess = self.sessions.get(stream_id)
        return sess.get_camera_snapshot_with_boxes() if sess is not None else None

    def get_event_frame(self, stream_id: str, event_id: str):
        with self.lock:
            sess = self.sessions.get(stream_id)
        return sess.get_event_frame(event_id) if sess is not None else None

    def shutdown(self) -> None:
        with self.lock:
            for s in list(self.sessions.values()):
                s.stop()
            self.sessions.clear()


def serve(cfg: AnalyzerConfig | None = None) -> None:
    if cfg is None:
        cfg = load_startup_config(logger)
        if cfg is None:
            raise SystemExit(1)
    model_manager = ModelManager(cfg.model_dir)
    if model_manager.gpu_enabled:
        import cv2

        # Intel streams already run in parallel. Avoid waking a second worker
        # pool when converting or resizing every sampled frame.
        cv2.setNumThreads(1)
        gpu = model_manager.gpu_name()
        if gpu:
            logger.info("[analyzer] OpenVINO GPU: %s", gpu)
        else:
            logger.warning("[analyzer] Intel GPU unavailable; select CPU for inference")
    logger.info("[analyzer] Python dependency check OK")
    publisher = EventPublisher(cfg.redis_host, cfg.redis_port, cfg.instance_id, password=cfg.redis_password, db=cfg.redis_db)
    if not check_redis(cfg, logger, publisher.client):
        logger.warning("[analyzer] continuing with Redis unavailable; detection delivery requires Redis to recover")
    servicer = AnalyzerServicer(cfg, publisher, model_manager)
    health_srv = start_health_server(cfg.http_addr, servicer.status_dict, servicer.get_snapshot,
                                     model_manager, model_token=cfg.model_token, service_token=cfg.service_token,
                                     live_detections_fn=servicer.get_live_detections,
                                     snapshot_with_boxes_fn=servicer.get_snapshot_with_boxes,
                                     event_frame_fn=servicer.get_event_frame)

    grpc_srv = grpc.server(futures.ThreadPoolExecutor(max_workers=8),
                           interceptors=(ServiceAuthInterceptor(cfg.service_token),))
    analyzer_pb2_grpc.add_AnalyzerServiceServicer_to_server(servicer, grpc_srv)
    grpc_srv.add_insecure_port(cfg.grpc_addr)
    grpc_srv.start()
    logger.info("[analyzer] gRPC listening on %s, HTTP health on %s", cfg.grpc_addr, cfg.http_addr)

    stop_event = threading.Event()

    def _sig(*_):
        stop_event.set()

    signal.signal(signal.SIGINT, _sig)
    signal.signal(signal.SIGTERM, _sig)
    stop_event.wait()

    logger.info("[analyzer] shutting down...")
    servicer.shutdown()
    grpc_srv.stop(grace=3)
    health_srv.shutdown()
    model_manager.close()


if __name__ == "__main__":
    serve(_cli_config)
