import os
import sys
from pathlib import Path

import numpy as np

# Ensure analyzer/ is importable as package root
ANALYZER_PKG_PARENT = str(Path(__file__).resolve().parent.parent)
if ANALYZER_PKG_PARENT not in sys.path:
    sys.path.insert(0, ANALYZER_PKG_PARENT)

from analyzer.detectors.pipeline import DetectorPipeline
from analyzer.detectors.tracker import SimpleTracker
from analyzer.models.pose import PostureSM
from analyzer.models.stgcn import FallClassifier
from analyzer.session import make_synthetic_frame


def test_tracker_stable_id():
    tr = SimpleTracker(min_hits=2)
    now = 100.0
    dets = [{"bbox": [100, 100, 180, 260], "cls": 0, "score": 0.9}]
    tracks = []
    for i in range(6):
        b = dets[0]["bbox"]
        dets[0]["bbox"] = [b[0] + 4, b[1], b[2] + 4, b[3]]
        tracks = tr.update(dets, now=now + i * 0.2)
    assert len(tracks) == 1
    assert tracks[0].tid == 1


def test_posture_fall_transition():
    sm = PostureSM()
    # Build upright shoulder (5,6) and hip (11,12) keypoints
    def make_kpts(stand=True):
        k = [[0.0, 0.0, 0.0] for _ in range(17)]
        if stand:
            k[5] = [100, 100, 0.9]
            k[6] = [120, 100, 0.9]
            k[11] = [100, 180, 0.9]
            k[12] = [120, 180, 0.9]
        else:
            k[5] = [100, 200, 0.9]
            k[6] = [100, 210, 0.9]
            k[11] = [180, 200, 0.9]
            k[12] = [180, 210, 0.9]
        return k

    sm.update(1, make_kpts(True), [90, 90, 130, 220], 10.0)
    sm.update(1, make_kpts(True), [90, 90, 130, 220], 10.2)
    assert sm.sm[1]["state"] == "stand"
    sm.update(1, make_kpts(False), [90, 190, 200, 230], 10.8)
    res = sm.update(1, make_kpts(False), [90, 190, 200, 230], 11.0)
    assert res["posture"] == "lie"
    assert res["fall_candidate"] is True


def test_stgcn_missing_degrades_gracefully():
    model = FallClassifier.try_load("/nonexistent/models")
    assert model is None


def test_pipeline_loads_and_processes_fixture():
    model_dir = os.path.join(ANALYZER_PKG_PARENT, "..", "models")
    pipe = DetectorPipeline(model_dir=model_dir)
    # ST-GCN is absent, so degraded must be True without crashing
    assert pipe.degraded is True
    frame = make_synthetic_frame("cam1", 1)
    events = pipe.process_frame(frame, "sess1", "cam1", calibration_version=1, pts_ms=1000, now=1.0)
    assert isinstance(events, list)


def test_disabled_optional_model_does_not_mark_pipeline_degraded(monkeypatch):
    from analyzer.detectors import pipeline as pipeline_module

    monkeypatch.setattr(pipeline_module.YoloOnnx, "try_load", lambda *args, **kwargs: object())
    pipe = DetectorPipeline(model_dir="/nonexistent/models", enabled=["person"])
    assert pipe.degraded is False


def test_pipeline_with_all_detectors_disabled_is_not_degraded():
    pipe = DetectorPipeline(model_dir="/nonexistent/models", enabled=[])
    assert pipe.degraded is False
    assert pipe.loaded_detectors == ["synthetic_mock"]


def test_video_fixture_session_decoding(tmp_path):
    import time
    import cv2
    from analyzer.session import StreamSession

    vid_path = str(tmp_path / "fixture.avi")
    fourcc = cv2.VideoWriter_fourcc(*"MJPG")
    writer = cv2.VideoWriter(vid_path, fourcc, 5.0, (320, 240))
    for i in range(6):
        writer.write(make_synthetic_frame("fixture", i, w=320, h=240))
    writer.release()

    class DummyPub:
        def __init__(self):
            self.events = []
            self.frames = []

        def publish_detection(self, evt, trace_id=""):
            self.events.append(evt)
            return "1-0"

        def publish_frame(self, frame):
            self.frames.append(frame)
            return "1-0"

        def renew_lease(self, *a, **kw):
            pass

        def release_lease(self, *a, **kw):
            pass

    pub = DummyPub()
    model_dir = os.path.join(ANALYZER_PKG_PARENT, "..", "models")
    sess = StreamSession(
        session_id="s_fix",
        stream_id="cam_fix",
        source_url=vid_path,
        calibration_version=1,
        target_fps=10,
        enabled_detectors=["person", "pose"],
        model_dir=model_dir,
        ort_threads=1,
        publisher=pub,  # type: ignore
        mock_fallback=False,
    )
    sess.start()
    time.sleep(1.0)
    sess.stop()
    assert sess.frames_processed >= 2
    assert len(pub.frames) >= 2
    assert all(frame["kind"] == "analysis_frame" and frame["capabilities"]["PET"] == "not_run" for frame in pub.frames)
    assert len({frame["frame_id"] for frame in pub.frames}) == len(pub.frames)


def test_frame_targets_keep_unified_pet_identity_without_changing_legacy_tracks():
    from analyzer.models.person_pet import CAT, DOG

    pipe = DetectorPipeline("/nonexistent/models", enabled=["pet"])
    image = np.zeros((240, 320, 3), dtype=np.uint8)
    seen = []

    def run(timestamp, *objects):
        pipe.det = lambda *_args: [
            {"bbox": list(box), "cls": species, "score": score}
            for species, box, score in objects
        ]
        events = pipe.process_frame(image, "session", "camera", 1, int(timestamp * 1000), timestamp)
        seen.extend(events)
        return pipe.frame_targets

    left = [30, 40, 110, 130]
    right = [170, 40, 250, 130]
    assert "track_id" not in run(1.0, (CAT, left, .95))[0]
    dog_first = run(1.5, (DOG, left, .95))[0]
    unified = dog_first["track_id"]
    assert dog_first["raw_species"] == "dog" and dog_first["stable_species"] == ""
    assert seen == []
    assert run(2.0, (CAT, left, .95))[0]["track_id"] == unified
    run(2.5, (CAT, left, .95), (DOG, right, .95))
    pets = run(3.0, (CAT, left, .95), (DOG, right, .95))
    assert pets[0]["track_id"] == unified and pets[0]["stable_species"] == "cat"
    assert pets[0]["species_confirmed_at_ms"] == 3000
    assert pets[0]["track_id"] != pets[1]["track_id"]
    assert {event["payload"]["species"] for event in seen} == {"cat", "dog"}
    assert all(event["track_id"].startswith("t") for event in seen)
    assert run(3.5, (DOG, left, .95))[0]["stable_species"] == "cat"
    borderline = run(4.0, (DOG, right, .4))
    assert len(borderline) == 1 and "track_id" not in borderline[0]
    assert run(4.5) == [] and pipe.frame_capabilities == {"PET": "complete", "PERSON": "not_run"}
