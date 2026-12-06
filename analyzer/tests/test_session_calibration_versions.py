"""Session control ordering without starting decoder or RPC services."""

from types import SimpleNamespace
import threading

import pytest

from analyzer.pb.analyzer.v1 import analyzer_pb2
from analyzer.server import AnalyzerServicer
from analyzer.session import StreamSession


@pytest.fixture
def servicer(monkeypatch):
    # Keep the real session/reset/pipeline state, but never start workers or I/O.
    monkeypatch.setattr(StreamSession, "start", lambda self: None)
    cfg = SimpleNamespace(
        target_fps=5, model_dir="/nonexistent/models", ort_threads=1,
        mock_fallback=False, instance_id="test-analyzer",
    )
    publisher = SimpleNamespace(release_lease=lambda *_args: None)
    return AnalyzerServicer(cfg, publisher)


def open_session(servicer, session_id, version, stream_id="cam"):
    return servicer.OpenSession(analyzer_pb2.OpenSessionRequest(
        stream_id=stream_id, session_id=session_id,
        calibration_version=version, internal_rtsp_url="rtsp://fixture",
        detector_config_json=b'{"enabled_detectors":[]}',
    ), None)


@pytest.mark.parametrize("delayed_version", [1, 0, -1])
def test_delayed_open_after_confirmed_reset_keeps_new_version(servicer, delayed_version):
    open_session(servicer, "original", 1)
    original = servicer.sessions["cam"]
    servicer.ResetSession(analyzer_pb2.ResetSessionRequest(
        stream_id="cam", session_id="original", calibration_version=3,
    ), None)
    hb = servicer.Heartbeat(analyzer_pb2.HeartbeatRequest(
        stream_id="cam", session_id="original",
    ), None)
    assert hb.status == "running" and hb.session_id == "original"
    assert original.calibration_version == 3

    ack = open_session(servicer, "delayed", delayed_version)

    assert ack.session_id == "delayed"
    assert original._stop.is_set()
    assert servicer.sessions["cam"].session_id == "delayed"
    assert servicer.sessions["cam"].calibration_version == 3
    open_session(servicer, "other-session", 1, stream_id="other-camera")
    assert servicer.sessions["other-camera"].calibration_version == 1


@pytest.mark.parametrize("version_source", ["open", "reset"])
def test_close_retains_version_for_delayed_open(servicer, version_source):
    open_session(servicer, "original", 3 if version_source == "open" else 1)
    if version_source == "reset":
        servicer.ResetSession(analyzer_pb2.ResetSessionRequest(
            stream_id="cam", session_id="original", calibration_version=3,
        ), None)
    servicer.CloseSession(analyzer_pb2.CloseSessionRequest(
        stream_id="cam", session_id="original",
    ), None)
    assert "cam" not in servicer.sessions
    # A reset for a missing session has not applied its requested version.
    servicer.ResetSession(analyzer_pb2.ResetSessionRequest(
        stream_id="cam", session_id="original", calibration_version=99,
    ), None)

    open_session(servicer, "delayed", 1)

    assert servicer.sessions["cam"].calibration_version == 3


@pytest.mark.parametrize("close_first", [False, True], ids=["replace", "close"])
def test_open_preserves_current_sessions_actual_version(servicer, close_first):
    open_session(servicer, "original", 1)
    # The actual session can be ahead of the remembered Open/Reset RPC version.
    servicer.sessions["cam"].reset(5)
    if close_first:
        servicer.CloseSession(analyzer_pb2.CloseSessionRequest(
            stream_id="cam", session_id="original",
        ), None)

    open_session(servicer, "delayed", 2)

    assert servicer.sessions["cam"].calibration_version == 5


def test_mismatched_reset_and_close_do_not_raise_version_watermark(servicer):
    open_session(servicer, "current", 2)
    current = servicer.sessions["cam"]
    servicer.ResetSession(analyzer_pb2.ResetSessionRequest(
        stream_id="cam", session_id="obsolete", calibration_version=99,
    ), None)
    servicer.CloseSession(analyzer_pb2.CloseSessionRequest(
        stream_id="cam", session_id="obsolete",
    ), None)
    assert servicer.sessions["cam"] is current
    assert not current._stop.is_set()
    servicer.CloseSession(analyzer_pb2.CloseSessionRequest(
        stream_id="cam", session_id="current",
    ), None)

    open_session(servicer, "replacement", 1)

    assert servicer.sessions["cam"].calibration_version == 2


def test_failed_reset_does_not_remember_unapplied_version(servicer, monkeypatch):
    open_session(servicer, "current", 2)

    def fail_reset(version):
        raise RuntimeError("session reset failed")

    monkeypatch.setattr(servicer.sessions["cam"], "reset", fail_reset)
    with pytest.raises(RuntimeError, match="session reset failed"):
        servicer.ResetSession(analyzer_pb2.ResetSessionRequest(
            stream_id="cam", session_id="current", calibration_version=99,
        ), None)
    servicer.CloseSession(analyzer_pb2.CloseSessionRequest(
        stream_id="cam", session_id="current",
    ), None)

    open_session(servicer, "replacement", 1)

    assert servicer.sessions["cam"].calibration_version == 2


def test_failed_open_keeps_seen_version_for_next_open(servicer, monkeypatch):
    open_session(servicer, "original", 1)

    def fail_start(self):
        raise RuntimeError("session start failed")

    with monkeypatch.context() as patch:
        patch.setattr(StreamSession, "start", fail_start)
        with pytest.raises(RuntimeError, match="session start failed"):
            open_session(servicer, "failed", 4)
    assert "cam" not in servicer.sessions

    open_session(servicer, "delayed", 1)

    assert servicer.sessions["cam"].calibration_version == 4


def test_concurrent_delayed_open_waits_for_reset_and_keeps_its_version(servicer, monkeypatch):
    open_session(servicer, "original", 1)
    original = servicer.sessions["cam"]
    reset_entered = threading.Event()
    release_reset = threading.Event()
    open_started = threading.Event()
    open_done = threading.Event()
    errors = []
    actual_reset = original.reset

    def paused_reset(version):
        reset_entered.set()
        assert release_reset.wait(2)
        actual_reset(version)

    monkeypatch.setattr(original, "reset", paused_reset)

    def reset_session():
        try:
            servicer.ResetSession(analyzer_pb2.ResetSessionRequest(
                stream_id="cam", session_id="original", calibration_version=3,
            ), None)
        except Exception as exc:
            errors.append(exc)

    def delayed_open():
        open_started.set()
        try:
            open_session(servicer, "delayed", 1)
        except Exception as exc:
            errors.append(exc)
        finally:
            open_done.set()

    reset_thread = threading.Thread(target=reset_session)
    open_thread = threading.Thread(target=delayed_open)
    reset_thread.start()
    try:
        assert reset_entered.wait(2)
        open_thread.start()
        assert open_started.wait(2)
        assert not open_done.wait(0.05)
    finally:
        release_reset.set()
        reset_thread.join(2)
        if open_thread.ident is not None:
            open_thread.join(2)
    assert not reset_thread.is_alive() and not open_thread.is_alive()
    assert errors == []
    assert open_done.is_set()
    assert servicer.sessions["cam"].session_id == "delayed"
    assert servicer.sessions["cam"].calibration_version == 3
