import json
import sys
from pathlib import Path
from types import SimpleNamespace

import numpy as np
import pytest

ANALYZER_PKG_PARENT = str(Path(__file__).resolve().parent.parent)
if ANALYZER_PKG_PARENT not in sys.path:
    sys.path.insert(0, ANALYZER_PKG_PARENT)

from analyzer.analysis_resolution import resize_for_analysis, resolution_from_config
from analyzer.pb.analyzer.v1 import analyzer_pb2
from analyzer.server import AnalyzerServicer


def test_resolution_config_defaults_and_rejects_unknown_values():
    assert resolution_from_config(b"") == "original"
    assert resolution_from_config(b"invalid") == "original"
    assert resolution_from_config(b'{"analysis_resolution":"720p"}') == "720p"
    assert resolution_from_config(b'{"analysis_resolution":"8k"}') == "original"


def test_analysis_resize_caps_landscape_and_portrait_without_upscaling():
    landscape = np.zeros((2160, 3840, 3), dtype=np.uint8)
    resized_landscape = resize_for_analysis(landscape, "720p")
    assert resized_landscape.shape == (720, 1280, 3)

    portrait = np.zeros((1920, 1080, 3), dtype=np.uint8)
    resized_portrait = resize_for_analysis(portrait, "480p")
    assert resized_portrait.shape == (853, 480, 3)

    small = np.zeros((240, 320, 3), dtype=np.uint8)
    assert resize_for_analysis(small, "1080p") is small
    assert resize_for_analysis(small, "original") is small


def test_open_session_passes_per_camera_analysis_resolution(monkeypatch):
    from analyzer import server as server_module

    created = {}

    class FakePipeline:
        def __init__(self):
            self.loaded_detectors = []
            self.model_version = "test"
            self.degraded = False

    class FakeSession:
        def __init__(self, **kwargs):
            created.update(kwargs)
            self.session_id = kwargs["session_id"]
            self.stream_id = kwargs["stream_id"]
            self.pipeline = FakePipeline()

        def start(self):
            pass

    monkeypatch.setattr(server_module, "StreamSession", FakeSession)
    cfg = SimpleNamespace(
        target_fps=5,
        model_dir="/models",
        ort_threads=1,
        mock_fallback=False,
        instance_id="test-analyzer",
    )
    servicer = AnalyzerServicer(cfg, SimpleNamespace())
    request = analyzer_pb2.OpenSessionRequest(
        session_id="session-1",
        stream_id="cam-1",
        internal_rtsp_url="rtsp://fixture",
        detector_config_json=json.dumps({"analysis_resolution": "720p"}).encode(),
    )

    servicer.OpenSession(request, None)

    assert created["analysis_resolution"] == "720p"
    assert created["target_fps"] == 5


def test_device_load_failure_keeps_existing_analysis_session(monkeypatch):
    from analyzer import server as server_module

    def incompatible_model(**kwargs):
        assert kwargs["model_devices"] == {"person_pet": "cpu", "audio": "gpu"}
        raise RuntimeError("model could not compile")

    monkeypatch.setattr(server_module, "StreamSession", incompatible_model)
    cfg = SimpleNamespace(target_fps=5, model_dir="/models", ort_threads=1, mock_fallback=False)
    manager = SimpleNamespace(session_devices=lambda: {"person_pet": "cpu", "audio": "gpu"})
    servicer = AnalyzerServicer(cfg, SimpleNamespace(), manager)
    existing = SimpleNamespace(calibration_version=2, pipeline=SimpleNamespace(enabled={"person"}))
    servicer.sessions["cam-1"] = existing
    with pytest.raises(RuntimeError, match="could not compile"):
        servicer.OpenSession(analyzer_pb2.OpenSessionRequest(stream_id="cam-1", enabled_detectors=["person"]), None)
    assert servicer.sessions["cam-1"] is existing
