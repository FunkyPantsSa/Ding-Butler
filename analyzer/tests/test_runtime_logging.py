import http.client
import logging
import re
import sys
import threading
from pathlib import Path
from types import SimpleNamespace

import numpy as np
import pytest
import redis

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from analyzer.health import start_health_server
from analyzer.pb.analyzer.v1 import analyzer_pb2
from analyzer.publisher import EventPublisher
from analyzer.runtime_log import FailureLog

from analyzer import runtime_log, server, session


def test_failure_logs_are_bounded_and_report_outage_totals(monkeypatch, caplog):
    now = [10.0]
    monkeypatch.setattr(runtime_log.time, "monotonic", lambda: now[0])
    failures = FailureLog(logging.getLogger("analyzer.test"), "stream_id='cam'")
    with caplog.at_level(logging.INFO):
        for _ in range(100):
            failures.failed("decode", "source_open_failed")
        assert len(caplog.records) == 1
        now[0] = 41.0
        failures.failed("decode", "source_open_failed")
        failures.recovered("decode")
        failures.recovered("decode")
    assert len(caplog.records) == 3
    assert "failures=101" in caplog.messages[-1]
    assert "elapsed_ms=31000" in caplog.messages[-1]
    assert "status=recovered" in caplog.messages[-1]


def test_redis_outage_logs_context_without_credentials_and_recovers(caplog):
    publisher = EventPublisher("localhost", 6379, "test", password="test-private-password")
    def fail(*_args, **_kwargs):
        raise redis.exceptions.ConnectionError("redis://test-user:test-private-password@host/?token=test-private-token")
    publisher.client = SimpleNamespace(xadd=fail)
    event = {"stream_id": "cam-1", "session_id": "session-1", "payload": {"token": "test-private-token"}}
    with caplog.at_level(logging.INFO):
        for _ in range(20):
            assert publisher.publish_detection(event) is None
        publisher.client.xadd = lambda *_args, **_kwargs: "1-0"
        assert publisher.publish_detection(event) == "1-0"
    assert len(caplog.records) == 2
    assert "stream_id='cam-1' session_id='session-1'" in caplog.messages[0]
    assert "status=recovered" in caplog.messages[1]
    assert "failures=20" in caplog.messages[1]
    assert "test-private-password" not in caplog.text
    assert "test-private-token" not in caplog.text


def test_session_control_failure_links_request_without_source_url(monkeypatch, caplog):
    def fail(**kwargs):
        raise RuntimeError("could not open " + kwargs["source_url"])
    monkeypatch.setattr(server, "StreamSession", fail)
    servicer = server.AnalyzerServicer(SimpleNamespace(target_fps=5, model_dir="/models", ort_threads=1,
                                                     mock_fallback=False), SimpleNamespace())
    request = analyzer_pb2.OpenSessionRequest(stream_id="cam-1", session_id="session-1",
                                             internal_rtsp_url="rtsp://test-user:test-private-password@host/?token=test-private-token")
    context = SimpleNamespace(invocation_metadata=lambda: [("x-request-id", "req-123")])
    with caplog.at_level(logging.INFO), pytest.raises(RuntimeError):
        servicer.OpenSession(request, context)
    assert "operation=OpenSession" in caplog.text
    assert "request_id='req-123'" in caplog.text
    assert "status=failed" in caplog.text
    assert "reason=RuntimeError" in caplog.text
    assert "test-private-password" not in caplog.text
    assert "test-private-token" not in caplog.text


def test_decode_logs_failed_open_and_recovery_without_source_url(monkeypatch, caplog):
    sess = session.StreamSession("session-1", "cam-1", "rtsp://test-user:test-private-password@host/?token=test-private-token",
                                 1, 5, [], "/nonexistent/models", 1, SimpleNamespace(), False)
    opened = []
    class Capture:
        def __init__(self, *_args):
            opened.append(self)
        def isOpened(self):
            return len(opened) >= 3
        def get(self, _):
            return 0
        def getBackendName(self):
            return "test"
        def grab(self):
            return True
        def retrieve(self):
            sess._stop.set()
            return True, np.zeros((20, 40, 3), np.uint8)
        def release(self):
            pass
    monkeypatch.setattr(session.cv2, "VideoCapture", Capture)
    monkeypatch.setattr(session.time, "sleep", lambda _: None)
    with caplog.at_level(logging.INFO):
        sess._decode_loop()
    assert len(opened) == 3
    assert sum("status=failed" in message for message in caplog.messages) == 1
    assert "status=recovered" in caplog.text
    assert "status=first_frame" in caplog.text
    assert "stream_id='cam-1' session_id='session-1'" in caplog.text
    assert "test-private-password" not in caplog.text
    assert "test-private-token" not in caplog.text


def test_ffmpeg_live_preview_waits_for_independently_decodable_frame(monkeypatch):
    monkeypatch.setattr(session.cv2, "CAP_PROP_FRAME_TYPE", 69, raising=False)

    class Capture:
        frame_type = ord("P")

        def getBackendName(self):
            return "FFMPEG"

        def get(self, prop):
            assert prop == 69
            return self.frame_type

    cap = Capture()
    assert session._supports_frame_type(cap)
    assert not session._frame_ready_for_preview(cap, awaiting_keyframe=True)
    cap.frame_type = ord("I")
    assert session._frame_ready_for_preview(cap, awaiting_keyframe=True)
    assert session._frame_ready_for_preview(cap, awaiting_keyframe=False)


def test_live_preview_keyframe_gate_is_optional_for_other_backends(monkeypatch):
    monkeypatch.setattr(session.cv2, "CAP_PROP_FRAME_TYPE", 69, raising=False)

    class Capture:
        def getBackendName(self):
            return "GSTREAMER"

    cap = Capture()
    assert not session._supports_frame_type(cap)
    assert session._frame_ready_for_preview(cap, awaiting_keyframe=True)


def test_live_preview_keyframe_gate_fails_open_when_property_is_unsupported(monkeypatch):
    monkeypatch.setattr(session.cv2, "CAP_PROP_FRAME_TYPE", 69, raising=False)

    class Capture:
        def getBackendName(self):
            return "FFMPEG"

        def get(self, _prop):
            return 0.0

    cap = Capture()
    assert session._supports_frame_type(cap)
    assert session._current_frame_type(cap) is None
    assert session._frame_ready_for_preview(cap, awaiting_keyframe=True)


def test_http_diagnostics_correlate_and_redact_actual_requests(monkeypatch, caplog):
    from analyzer import health

    logged = threading.Event()
    original_log = health.logger.log

    def log(level, message, *args):
        original_log(level, message, *args)
        if args[0] == "model-download-123":
            logged.set()

    monkeypatch.setattr(health.logger, "log", log)
    manager = SimpleNamespace(status=lambda _: {"models": []}, submit=lambda _: {"jobs": []})
    srv = start_health_server("127.0.0.1:0", lambda: {"status": "ok"},
                              snapshot_fn=lambda _: b"jpeg", model_manager=manager,
                              model_token="test-private-model-token", service_token="test-private-service-token",
                              live_detections_fn=lambda _: {"detections": []})

    def request(method, path, headers=None, body=None):
        conn = http.client.HTTPConnection("127.0.0.1", srv.server_port, timeout=3)
        try:
            conn.request(method, path, body=body, headers=headers or {})
            response = conn.getresponse()
            return response.status, response.getheader("X-Request-ID"), response.read()
        finally:
            conn.close()

    with caplog.at_level(logging.INFO, logger="analyzer.http"):
        try:
            for path in ("/healthz", "/metrics", "/models", "/snapshot/private-camera", "/live-detections/private-camera"):
                status, request_id, _ = request("GET", path, {
                    "X-Request-ID": "quiet-poll-123", "Authorization": "Bearer test-private-service-token",
                    "X-Analyzer-Model-Token": "test-private-model-token",
                })
                assert (status, request_id) == (200, "quiet-poll-123")
            assert not caplog.records
            status, request_id, _ = request("GET", "/snapshot/private-camera?token=private-query", {
                "X-Request-ID": "bff-request-123", "Authorization": "Bearer test-private-invalid-token",
            })
            assert (status, request_id) == (401, "bff-request-123")
            status, request_id, _ = request("GET", "/private-path?token=private-query", {"X-Request-ID": "private@invalid-id"})
            assert status == 404 and re.fullmatch(r"[0-9a-f]{32}", request_id)
            status, request_id, _ = request("POST", "/models/downloads?token=private-query", {
                "X-Request-ID": "model-download-123", "X-Analyzer-Model-Token": "test-private-model-token",
            }, b'{"private-body":"secret"}')
            assert (status, request_id) == (202, "model-download-123")
            assert logged.wait(2)
        finally:
            srv.shutdown()
            srv.server_close()
    assert len(caplog.records) == 3
    assert "request_id='bff-request-123'" in caplog.text
    assert "route=/snapshot/{stream_id} status=401" in caplog.text
    assert "route=<unmatched> status=404" in caplog.text
    assert "route=/models/downloads status=202" in caplog.text
    assert "elapsed_ms=" in caplog.text
    for secret in ("private-camera", "private-query", "test-private-invalid-token", "test-private-service-token",
                   "test-private-model-token", "private-path", "private@invalid-id", "private-body"):
        assert secret not in caplog.text
