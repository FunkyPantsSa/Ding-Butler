from __future__ import annotations

import json
import logging
import signal
import threading
import time
from concurrent import futures
from typing import Dict

import grpc

from analyzer.pb.analyzer.v1 import analyzer_pb2, analyzer_pb2_grpc
from analyzer.pb.common.v1 import types_pb2
from analyzer.config import AnalyzerConfig
from analyzer.confidence import threshold_from_config
from analyzer.health import start_health_server
from analyzer.model_manager import ModelManager
from analyzer.publisher import EventPublisher
from analyzer.session import StreamSession

logging.basicConfig(level=logging.INFO, format="%(asctime)s [%(name)s] %(levelname)s: %(message)s")
logger = logging.getLogger("analyzer.server")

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


class AnalyzerServicer(analyzer_pb2_grpc.AnalyzerServiceServicer):
    def __init__(self, cfg: AnalyzerConfig, publisher: EventPublisher) -> None:
        self.cfg = cfg
        self.publisher = publisher
        self.started_at = time.time()
        self.lock = threading.Lock()
        self.sessions: Dict[str, StreamSession] = {}

    def OpenSession(self, request, context):
        with self.lock:
            old = self.sessions.pop(request.stream_id, None)
            if old is not None:
                old.stop()
            sess = StreamSession(
                session_id=request.session_id,
                stream_id=request.stream_id,
                source_url=request.internal_rtsp_url,
                calibration_version=request.calibration_version or 1,
                target_fps=request.target_fps or self.cfg.target_fps,
                enabled_detectors=enabled_detectors_from_request(request),
                model_dir=self.cfg.model_dir,
                ort_threads=self.cfg.ort_threads,
                publisher=self.publisher,
                mock_fallback=self.cfg.mock_fallback,
                confidence_threshold=threshold_from_config(request.detector_config_json),
            )
            sess.start()
            self.sessions[request.stream_id] = sess
            logger.info("Opened session %s for stream %s (degraded=%s)", sess.session_id, sess.stream_id, sess.pipeline.degraded)
            return analyzer_pb2.SessionAck(
                session_id=sess.session_id,
                analyzer_instance=self.cfg.instance_id,
                loaded_detectors=sess.pipeline.loaded_detectors,
                model_version=sess.pipeline.model_version,
                degraded=sess.pipeline.degraded,
            )

    def CloseSession(self, request, context):
        with self.lock:
            sess = self.sessions.get(request.stream_id)
            if sess is not None and (not request.session_id or request.session_id == sess.session_id):
                del self.sessions[request.stream_id]
                sess.stop()
        return types_pb2.Empty()

    def ResetSession(self, request, context):
        with self.lock:
            sess = self.sessions.get(request.stream_id)
            if sess is not None and (not request.session_id or request.session_id == sess.session_id):
                sess.reset(request.calibration_version)
                logger.info("Reset session for stream %s -> cal_v=%d", request.stream_id, sess.calibration_version)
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
                    "status": "stalled" if s.get_latest_jpeg() is not None and now - s._last_frame_ts > 10.0 else "running",
                    "decode_fps": s.decode_fps,
                    "inference_fps": s.inference_fps,
                    "infer_latency_ms": s.infer_latency_ms,
                    "queue_depth": s.frame_queue.qsize(),
                    "queue_capacity": s.frame_queue.maxsize,
                    "frames_processed": s.frames_processed,
                    "frames_dropped": s.frames_dropped,
                    "events_emitted": s.events_emitted,
                    "last_detection_at": s.last_detection_at or None,
                    "has_frame": s.get_latest_jpeg() is not None,
                    "last_frame_age_sec": round(max(0.0, now - s._last_frame_ts), 2) if s.get_latest_jpeg() is not None else None,
                    "target_fps": s.target_fps,
                    "frame_width": s.frame_width,
                    "frame_height": s.frame_height,
                    "input_fps": s.input_fps,
                    "input_codec": s.input_codec,
                    "decoder_backend": s.decoder_backend,
                    "source_kind": s.source_kind,
                    "synthetic_fallback": s.using_synthetic_fallback,
                    "enabled_detectors": sorted(s.pipeline.enabled),
                    "loaded_detectors": list(s.pipeline.loaded_detectors),
                    "model_version": s.pipeline.model_version,
                    "audio_listener_active": s.audio_listener is not None,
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

    def shutdown(self) -> None:
        with self.lock:
            for s in list(self.sessions.values()):
                s.stop()
            self.sessions.clear()


def serve() -> None:
    cfg = AnalyzerConfig()
    publisher = EventPublisher(cfg.redis_host, cfg.redis_port, cfg.instance_id, password=cfg.redis_password, db=cfg.redis_db)
    servicer = AnalyzerServicer(cfg, publisher)
    model_manager = ModelManager(cfg.model_dir)
    health_srv = start_health_server(cfg.http_addr, servicer.status_dict, servicer.get_snapshot,
                                     model_manager, model_token=cfg.model_token)

    grpc_srv = grpc.server(futures.ThreadPoolExecutor(max_workers=8))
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
    serve()
