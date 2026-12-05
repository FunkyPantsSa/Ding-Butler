import json
import sys
from pathlib import Path

import numpy as np

ANALYZER_PKG_PARENT = str(Path(__file__).resolve().parent.parent)
if ANALYZER_PKG_PARENT not in sys.path:
    sys.path.insert(0, ANALYZER_PKG_PARENT)

from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, meets_confidence, threshold_from_config
from analyzer.models.audio import YamnetOnnx
from analyzer.models.person_pet import YoloOnnx


def test_threshold_config_defaults_on_missing_or_invalid_input():
    assert threshold_from_config(b'{"confidence_threshold": 0.7}') == 0.7
    assert threshold_from_config(b"") == DEFAULT_CONFIDENCE_THRESHOLD
    assert threshold_from_config(b"not-json") == DEFAULT_CONFIDENCE_THRESHOLD
    assert threshold_from_config(json.dumps({"confidence_threshold": 1.01}).encode()) == DEFAULT_CONFIDENCE_THRESHOLD
    assert threshold_from_config(json.dumps({"confidence_threshold": True}).encode()) == DEFAULT_CONFIDENCE_THRESHOLD


def test_threshold_comparison_is_inclusive_and_rejects_invalid_scores():
    assert meets_confidence(0.5, 0.5)
    assert meets_confidence(1.0, 1.0)
    assert not meets_confidence(0.4999, 0.5)
    assert not meets_confidence(float("nan"), 0.0)
    assert not meets_confidence(True, 0.0)


def test_person_pet_model_includes_score_equal_to_configured_threshold():
    class FakeSession:
        def run(self, *_args):
            # One box with one class score, exactly at the boundary.
            return [np.array([[[320.0], [320.0], [100.0], [100.0], [0.5]]], dtype=np.float32)]

    model = YoloOnnx.__new__(YoloOnnx)
    model.sess = FakeSession()
    model.input = "images"
    model.is_pose = False

    detections = model(np.zeros((360, 640, 3), dtype=np.uint8), score_th=0.5)
    assert len(detections) == 1
    assert detections[0]["score"] == 0.5


def test_audio_detector_uses_the_same_configured_threshold():
    class FakeSession:
        def run(self, *_args):
            return [np.array([[0.5]], dtype=np.float32)]

    model = YamnetOnnx.__new__(YamnetOnnx)
    model.sess = FakeSession()
    model.inp = "audio"
    model.groups = {"AUDIO_ALARM": [0]}
    model.score_th = 0.5

    assert model.infer(np.zeros(10, dtype=np.float32)) == [
        {"type": "AUDIO_ALARM", "confidence": 0.5}
    ]
