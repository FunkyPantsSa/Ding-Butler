import copy
import io
import queue
import sys
import threading
from pathlib import Path
from types import SimpleNamespace

import numpy as np
import pytest

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from analyzer.detectors.pipeline import DetectorPipeline
from analyzer.detectors.tracker import SimpleTracker
from analyzer.models.audio import AudioListener
from analyzer.server import AnalyzerServicer
from analyzer.session import StreamSession
from analyzer.pb.analyzer.v1 import analyzer_pb2


FRAME = np.zeros((240, 320, 3), dtype=np.uint8)
PERSON = {"bbox": [50, 50, 150, 100], "score": 0.9, "cls": 0}


def pipeline(enabled):
    return DetectorPipeline("/nonexistent/models", enabled=enabled)


def process(pipe, now):
    return pipe.process_frame(FRAME, "s1", "cam", 1, int(now * 1000), now)


def test_pose_detection_works_with_person_events_disabled():
    pipe = pipeline(["pose"])
    pipe.det = lambda *_args: [PERSON]
    events = []
    for now in [1.0, 1.2, 1.4]:
        events += process(pipe, now)
    assert [event["type"] for event in events] == ["POSE"]
    assert events[0]["payload"]["posture"] == "lie"


@pytest.mark.parametrize("enabled,label", [("fire", "smoke"), ("smoke", "fire")])
def test_disabled_fire_smoke_class_does_not_emit(enabled, label):
    pipe = pipeline([enabled])
    pipe.fire = SimpleNamespace(update=lambda *_args: {
        "label": label, "score": 0.9, "bbox": [0, 0, 30, 30], "hits": 2,
    })
    assert process(pipe, 1.0) == []


def test_tracker_does_not_revive_expired_identity_after_decode_gap():
    tracker = SimpleTracker(min_hits=1)
    first = tracker.update([PERSON], now=1.0)[0].tid
    assert tracker.update([PERSON], now=10.0)[0].tid != first


def test_temporal_state_expires_with_tracks():
    pipe = pipeline(["person"])
    pipe.det = lambda *_args: [PERSON]
    process(pipe, 1.0)
    process(pipe, 1.2)
    assert pipe.posture.sm and pipe.mobility.seen
    pipe.det = lambda *_args: []
    process(pipe, 4.0)
    assert not pipe.tracker.tracks
    assert not pipe.posture.sm
    assert not pipe.mobility.seen


class DummyPublisher:
    def __init__(self):
        self.events = []

    def publish_frame(self, frame):
        return "1-0"

    def publish_detection(self, event):
        self.events.append(event)
        return "1-0"

    def release_lease(self, *_args):
        pass


def session():
    return StreamSession("s1", "cam", "rtsp://fixture", 1, 5, ["person"],
                         "/nonexistent/models", 1, DummyPublisher(), False)


def test_camera_snapshot_excludes_synthetic_and_stale_frames():
    sess = session()
    sess._update_latest_jpeg(FRAME, is_synthetic=True)
    assert sess.get_latest_jpeg() is not None
    assert sess.get_latest_camera_jpeg() is None

    sess._update_latest_jpeg(FRAME, is_synthetic=False)
    assert sess.get_latest_camera_jpeg() is not None
    sess._last_frame_ts -= 6
    assert sess.get_latest_camera_jpeg() is None


def test_inference_continues_after_one_bad_frame():
    sess = session()
    calls = []

    def process_frame(**kwargs):
        calls.append(kwargs["pts_ms"])
        if len(calls) == 1:
            raise RuntimeError("bad frame")
        sess._stop.set()
        return []

    sess.pipeline.process_frame = process_frame
    sess.frame_queue.put((FRAME, 1, 1.0, 0))
    sess.frame_queue.put((FRAME, 2, 1.2, 0))
    sess._infer_loop()
    assert calls == [1, 2]
    assert sess.frames_processed == 1


def test_reset_ignores_delayed_older_calibration_without_clearing_pipeline():
    sess = session()
    sess.reset(3)
    assert sess.calibration_version == 3
    assert sess._generation == 1

    # Rebuild real temporal state after applying the newer calibration. The
    # decoder has consumed the reconnect request and queued a current frame.
    sess._reset_req.clear()
    sess.pipeline.det = lambda *_args: [PERSON]
    sess._infer_frame(FRAME, 1000, 1.0)
    sess._infer_frame(FRAME, 1200, 1.2)
    assert sess.pipeline.tracker.tracks
    assert sess.pipeline.posture.sm and sess.pipeline.mobility.seen
    assert sess.pipeline.live_detections and sess._live_frame
    tracks = sess.pipeline.tracker.tracks.copy()
    posture = copy.deepcopy(sess.pipeline.posture.sm)
    mobility = copy.deepcopy(sess.pipeline.mobility.seen)
    preview = copy.deepcopy(sess.pipeline.live_detections)
    live_frame = copy.deepcopy(sess._live_frame)
    queued_frame = (FRAME, 1400, 1.4, sess._generation)
    sess.frame_queue.put(queued_frame)

    sess.reset(2)

    assert sess.calibration_version == 3
    assert sess._generation == 1
    assert sess.pipeline.tracker.tracks == tracks
    assert sess.pipeline.posture.sm == posture
    assert sess.pipeline.mobility.seen == mobility
    assert sess.pipeline.live_detections == preview
    assert sess._live_frame == live_frame
    assert not sess._reset_req.is_set()
    assert sess.frame_queue.get_nowait() is queued_frame
    assert sess.frame_queue.empty()


@pytest.mark.parametrize("version", [
    pytest.param(3, id="same-version"),
    pytest.param(None, id="unspecified-version"),
    pytest.param(0, id="zero-version"),
    pytest.param(-1, id="negative-version"),
])
def test_reset_same_or_unspecified_version_still_clears_state(version):
    sess = session()
    sess.reset(3)
    sess._reset_req.clear()
    sess.pipeline.det = lambda *_args: [PERSON]
    sess._infer_frame(FRAME, 1000, 1.0)
    sess._infer_frame(FRAME, 1200, 1.2)
    assert sess.pipeline.tracker.tracks
    assert sess.pipeline.posture.sm and sess.pipeline.mobility.seen
    assert sess.pipeline.live_detections and sess._live_frame
    sess.frame_queue.put((FRAME, 1400, 1.4, sess._generation))

    if version is None:
        sess.reset()
    else:
        sess.reset(version)

    assert sess.calibration_version == 3
    assert sess._generation == 2
    assert not sess.pipeline.tracker.tracks
    assert not sess.pipeline.posture.sm
    assert not sess.pipeline.mobility.seen
    assert sess.pipeline.live_detections == []
    assert sess._live_frame == {}
    assert sess.frame_queue.empty()
    assert sess._reset_req.is_set()


def test_reset_discards_frame_that_was_decoding_before_reset():
    sess = session()
    sess.reset(2)
    calls = []

    def process_frame(**kwargs):
        calls.append((kwargs["pts_ms"], kwargs["calibration_version"]))
        sess._stop.set()
        return []

    sess.pipeline.process_frame = process_frame
    sess.frame_queue.put((FRAME, 1, 1.0, 0))
    sess.frame_queue.put((FRAME, 2, 1.2, 1))
    sess._infer_loop()
    assert calls == [(2, 2)]


def test_reset_waits_for_inflight_inference():
    sess = session()
    entered = threading.Event()
    release = threading.Event()
    reset_started = threading.Event()
    reset_done = threading.Event()

    def process_frame(**kwargs):
        entered.set()
        assert release.wait(2)
        return []

    def reset_session():
        reset_started.set()
        sess.reset(2)
        reset_done.set()

    sess.pipeline.process_frame = process_frame
    sess.frame_queue.put((FRAME, 1, 1.0, 0))
    infer_thread = threading.Thread(target=sess._infer_loop)
    reset_thread = threading.Thread(target=reset_session)
    infer_thread.start()
    try:
        assert entered.wait(2)
        reset_thread.start()
        assert reset_started.wait(2)
        assert not reset_done.wait(0.05)
    finally:
        sess._stop.set()
        release.set()
        infer_thread.join(2)
        reset_thread.join(2)
    assert reset_done.is_set()
    assert sess.calibration_version == 2


def test_network_capture_gets_open_timeouts_and_is_released(monkeypatch):
    from analyzer import session as session_module
    sess = session()
    args = []
    released = []

    class Capture:
        def isOpened(self):
            sess._stop.set()
            return False

        def release(self):
            released.append(True)

    def capture(*capture_args):
        args.append(capture_args)
        return Capture()

    monkeypatch.setattr(session_module.cv2, "VideoCapture", capture)
    sess._decode_loop()
    assert len(args[0]) == 3
    assert args[0][2] == [session_module.cv2.CAP_PROP_OPEN_TIMEOUT_MSEC, 8000,
                          session_module.cv2.CAP_PROP_READ_TIMEOUT_MSEC, 8000]
    assert released == [True]
    assert sess._cap_ref["cap"] is None


def test_stopped_session_cannot_publish_late_detection():
    sess = session()
    sess.stop()
    sess._publish_detection({"confidence": 0.9})
    assert sess.publisher.events == []


def test_stale_session_rpc_does_not_close_or_reset_replacement():
    svc = AnalyzerServicer(SimpleNamespace(), DummyPublisher())
    stopped, reset = [], []
    svc.sessions["cam"] = SimpleNamespace(session_id="replacement", stop=lambda: stopped.append(True),
                                           reset=lambda *_args: reset.append(True))
    svc.CloseSession(analyzer_pb2.CloseSessionRequest(stream_id="cam", session_id="old"), None)
    svc.ResetSession(analyzer_pb2.ResetSessionRequest(stream_id="cam", session_id="old"), None)
    hb = svc.Heartbeat(analyzer_pb2.HeartbeatRequest(stream_id="cam", session_id="old"), None)
    assert stopped == [] and reset == []
    assert "cam" in svc.sessions
    assert hb.status == "missing"
    svc.CloseSession(analyzer_pb2.CloseSessionRequest(stream_id="cam"), None)
    assert stopped == [True]


def test_detection_subscription_filters_session_id():
    svc = AnalyzerServicer(SimpleNamespace(), DummyPublisher())
    q = queue.Queue()
    for session_id in ["old", "current"]:
        q.put({"session_id": session_id, "stream_id": "cam", "event_id": session_id,
               "type": "PERSON", "confidence": 0.9})
    unsubscribed = []
    svc.publisher.subscribe = lambda: q
    svc.publisher.unsubscribe = lambda subscription: unsubscribed.append(subscription)
    context = SimpleNamespace(is_active=lambda: True)
    detections = svc.StreamDetections(
        analyzer_pb2.StreamDetectionsRequest(stream_id="cam", session_id="current"), context)
    assert next(detections).session_id == "current"
    detections.close()
    assert unsubscribed == [q]


def test_audio_reconnect_reaps_previous_ffmpeg_process(monkeypatch):
    from analyzer.models import audio
    listener = AudioListener("fixture", SimpleNamespace(), lambda _event: None)
    calls = []

    class Process:
        stdout = io.BytesIO(b"")

        def kill(self):
            calls.append("kill")

        def wait(self, timeout):
            calls.append("wait")
            listener._stop_event.set()

    monkeypatch.setattr(audio.subprocess, "Popen", lambda *_args, **_kwargs: Process())
    listener.run()
    assert calls == ["kill", "wait"]
    assert listener.proc is None
    assert Process.stdout.closed


def test_audio_thread_can_be_joined_after_stop():
    listener = AudioListener("fixture", SimpleNamespace(), lambda _event: None)
    listener.stop()
    listener.start()
    listener.join(timeout=2)
    assert not listener.is_alive()


def test_explicit_empty_detectors_survive_protobuf_defaults():
    from analyzer.server import enabled_detectors_from_request
    disabled = analyzer_pb2.OpenSessionRequest(detector_config_json=b'{"enabled_detectors":[]}')
    assert enabled_detectors_from_request(disabled) == []
    omitted = analyzer_pb2.OpenSessionRequest()
    assert "person" in enabled_detectors_from_request(omitted)
    explicit = analyzer_pb2.OpenSessionRequest(enabled_detectors=["pose"])
    assert enabled_detectors_from_request(explicit) == ["pose"]


def test_explicit_empty_detectors_emit_no_real_or_mock_events(monkeypatch):
    from analyzer.models.person_pet import YoloOnnx

    def unexpected_load(*_args, **_kwargs):
        raise AssertionError("Disabled detectors must not load models")

    monkeypatch.setattr(YoloOnnx, "try_load", unexpected_load)
    pipe = pipeline([])
    assert pipe.enabled == set()
    assert process(pipe, 1.0) == []
    sess = StreamSession("s1", "cam", "mock://fixture", 1, 5, [],
                         "/nonexistent/models", 1, DummyPublisher())
    sess._infer_frame(FRAME, 1000, 1.0)
    assert sess.frames_processed == 1
    assert sess.publisher.events == []


def test_preview_encodes_once_on_demand(monkeypatch):
    from analyzer import session as module
    encode = module.cv2.imencode
    calls = []

    def counted(*args):
        calls.append(True)
        return encode(*args)

    monkeypatch.setattr(module.cv2, "imencode", counted)
    sess = session()
    sess._update_latest_jpeg(FRAME)
    sess._update_latest_jpeg(FRAME)
    assert sess.has_frame and not calls
    assert sess.get_latest_camera_jpeg() == sess.get_latest_jpeg()
    assert len(calls) == 1


def test_capture_publishes_new_frame_while_preview_is_encoding(monkeypatch):
    from analyzer import session as module
    from concurrent.futures import ThreadPoolExecutor

    encode = module.cv2.imencode
    encoding = threading.Event()
    release = threading.Event()
    calls = []

    def paused_encode(extension, frame, options):
        calls.append(frame)
        if len(calls) == 1:
            encoding.set()
            assert release.wait(3)
        return encode(extension, frame, options)

    monkeypatch.setattr(module.cv2, "imencode", paused_encode)
    sess = session()
    sess._update_latest_jpeg(FRAME)
    new_frame = np.full_like(FRAME, 255)
    with ThreadPoolExecutor(2) as pool:
        snapshot = pool.submit(sess.get_latest_camera_jpeg)
        try:
            assert encoding.wait(3)
            pool.submit(sess._update_latest_jpeg, new_frame).result(timeout=1)
        finally:
            release.set()
        old_jpeg = snapshot.result(timeout=3)

    new_jpeg = sess.get_latest_camera_jpeg()
    assert new_jpeg and old_jpeg and new_jpeg != old_jpeg
    assert new_jpeg == sess.get_latest_jpeg()
    assert len(calls) == 2 and calls[0] is FRAME and calls[1] is new_frame


def test_hardware_decode_failure_releases_process_and_falls_back(monkeypatch):
    from analyzer import session as module
    sess = session()
    closed = []

    class FailedHardware:
        codec = "hevc"
        input_fps = 20

        def __init__(self, *args):
            pass

        def read(self):
            raise EOFError("decoder unavailable")

        def release(self):
            closed.append("hardware")

    class Software:
        def isOpened(self):
            return True

        def getBackendName(self):
            return "test"

        def get(self, prop):
            return 0

        def grab(self):
            return True

        def retrieve(self):
            return True, FRAME

        def release(self):
            closed.append("software")

    monkeypatch.setenv("ANALYZER_VIDEO_DECODER", "vaapi")
    monkeypatch.setattr(module, "IntelCapture", FailedHardware)
    monkeypatch.setattr(module.cv2, "VideoCapture", lambda *args: Software())
    update = sess._update_latest_jpeg

    def stop_after_publish(*args):
        update(*args)
        sess._stop.set()

    monkeypatch.setattr(sess, "_update_latest_jpeg", stop_after_publish)
    sess._decode_loop()
    assert sess.has_frame and closed == ["hardware", "software"]
