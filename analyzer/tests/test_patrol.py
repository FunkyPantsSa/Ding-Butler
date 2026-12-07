import base64

import cv2
import numpy as np

from analyzer import patrol


def scene(seed=19):
    rng = np.random.default_rng(seed)
    frame = np.full((360, 640, 3), 95, np.uint8)
    for _ in range(190):
        x, y = rng.integers((0, 0), (630, 350))
        color = tuple(int(v) for v in rng.integers(35, 210, 3))
        cv2.rectangle(frame, (x, y), (x + 12, y + 8), color, -1)
    return frame


def test_patrol_comparison_advances_from_changed_scene():
    before = scene()
    shifted = cv2.warpAffine(before, np.float32([[1, 0, 4], [0, 1, -3]]), (640, 360))
    shifted = cv2.convertScaleAbs(shifted, alpha=1, beta=18)
    assert patrol.compare(before, shifted)["status"] == "unchanged"
    cv2.rectangle(shifted, (375, 195), (430, 240), (15, 180, 245), -1)
    changed = patrol.compare(before, shifted)
    assert changed["status"] == "changed"
    assert len(changed["boxes"]) == len(changed["previous_boxes"]) == 1
    assert 0.55 < changed["boxes"][0]["x"] < 0.65
    assert changed["boxes"][0]["x"] > changed["previous_boxes"][0]["x"]
    assert 0.006 < changed["area_ratio"] < 0.035
    assert patrol.compare(shifted, shifted)["status"] == "unchanged"
    assert patrol.compare(shifted, before)["status"] == "changed"
    assert patrol.compare(before, shifted, region={"x": .1, "y": .1, "w": .3, "h": .6})["status"] == "unchanged"


def test_patrol_rejects_wrong_view_infrared_camera_motion_and_obstruction():
    before = scene()
    assert patrol.compare(before, scene(301), "view")["reason"] == "alignment_failed"
    washed = before.copy()
    washed[70:320, 40:615] = 10
    assert patrol.compare(before, washed)["status"] == "unclear"
    infrared = cv2.cvtColor(cv2.cvtColor(before, cv2.COLOR_BGR2GRAY), cv2.COLOR_GRAY2BGR)
    assert patrol.compare(before, infrared)["reason"] == "infrared_switch"
    pan = cv2.warpAffine(before, np.float32([[1, 0, 17], [0, 1, 5]]), (640, 360))
    assert patrol.compare(before, pan, "stable")["reason"] == "frame_unstable"
    exposure = cv2.convertScaleAbs(before, alpha=1, beta=28)
    assert patrol.compare(before, exposure, "stable")["reason"] == "exposure_unstable"
    subject = before.copy()
    cv2.rectangle(subject, (260, 140), (320, 300), (100, 30, 215), -1)
    assert patrol.compare(before, subject, "stable")["status"] == "verified"


def test_point_view_verifies_local_occlusion_with_distributed_background():
    before = scene()
    after = before.copy()
    cv2.rectangle(after, (85, 150), (350, 359), (25, 210, 190), -1)
    assert patrol.compare(before, after, "view")["status"] == "unclear"
    assert patrol.compare(before, after, "point_view")["status"] == "verified"
    assert patrol.compare(before, after)["status"] == "changed"

    one_side = before.copy()
    cv2.rectangle(one_side, (0, 0), (223, 359), (25, 210, 190), -1)
    assert patrol.compare(before, one_side, "point_view")["status"] == "unclear"
    assert patrol.compare(before, scene(301), "point_view")["status"] == "unclear"


def test_patrol_rejects_gray_decoder_concealment_in_stability_window():
    gray = np.full((360, 640, 3), 130, np.uint8)
    for i in range(18):
        cv2.rectangle(gray, (15 + i * 30, 40 + i * 10), (33 + i * 30, 62 + i * 10), (133, 137, 135), -1)
    assert patrol.compare(gray, gray, "stable")["reason"] == "frame_corrupt"

    before = scene()
    images = [base64.b64encode(cv2.imencode(".jpg", image)[1]).decode() for image in (before, before, gray)]
    status, result = patrol.handle({"mode": "stable", "samples": images}, False)
    assert status == 200 and result["status"] == "unclear" and result["reason"] == "frame_corrupt"


def test_patrol_bad_image_and_optional_model(monkeypatch):
    status, result = patrol.handle({"before": "invalid", "after": "invalid"}, False)
    assert status == 422 and result["reason"] == "invalid_image"
    before = scene()
    after = before.copy()
    cv2.rectangle(after, (375, 195), (430, 240), (15, 180, 245), -1)
    delta = patrol.compare(before, after)
    jpg = [base64.b64encode(cv2.imencode(".jpg", photo)[1]).decode() for photo in (before, after)]
    data = {"before": jpg[0], "after": jpg[1], "boxes": delta["boxes"], "previous_boxes": delta["previous_boxes"], "question": "new_object"}
    monkeypatch.delenv("ANALYZER_PATROL_MODEL_URL", raising=False)
    assert patrol.handle(data, True) == (200, {"state": "skipped", "reason": "model_unavailable"})

    class FakeRaw:
        def read(self, limit):
            assert limit == 4097
            return b'{"choices":[{"message":{"content":"yes"}}]}'

    class FakeResponse:
        status_code = 200
        raw = FakeRaw()
        def __enter__(self):
            return self
        def __exit__(self, *args):
            return False

    def post(url, *, json, **kwargs):
        assert url == "http://127.0.0.1:8199/v1/chat/completions"
        assert json["model"] == "test-vision-model"
        prompt = json["messages"][0]["content"]
        assert [part["type"] for part in prompt] == ["text", "image_url", "text", "image_url", "text"]
        assert prompt[0]["text"] == "A (previous)" and prompt[2]["text"] == "B (current)"
        assert prompt[1]["image_url"]["url"] != prompt[3]["image_url"]["url"]
        assert json["max_tokens"] == 8 and not kwargs["allow_redirects"]
        return FakeResponse()

    monkeypatch.setenv("ANALYZER_PATROL_MODEL_URL", "http://127.0.0.1:8199")
    monkeypatch.setenv("ANALYZER_PATROL_MODEL_ID", "test-vision-model")
    monkeypatch.setattr(patrol.requests, "post", post)
    status, result = patrol.handle(data, True)
    assert status == 200 and result["state"] == "done" and result["answer"] == "yes"
    assert result["backend"] == "llama.cpp/test-vision-model"


def test_smolvlm2_addition_compares_foreground_inventories(monkeypatch):
    before = scene()
    after = before.copy()
    cv2.rectangle(after, (375, 195), (430, 240), (15, 180, 245), -1)
    delta = patrol.compare(before, after)
    monkeypatch.setenv("ANALYZER_PATROL_MODEL_URL", "http://127.0.0.1:8199")
    monkeypatch.setenv("ANALYZER_PATROL_MODEL_ID", "SmolVLM2-2.2B-Instruct")
    responses = iter(("chair, sofa", "chair, box", "chair, box", "box, chair", "chair, box", "sofa, chair"))

    def answer(endpoint, model_id, content, **kwargs):
        assert [part["type"] for part in content] == ["image_url", "text"]
        assert kwargs["grammar"] is None
        return next(responses)

    monkeypatch.setattr(patrol, "_model_answer", answer)
    for outcome in ("yes", "no", "no"):
        result = patrol.review(before, after, delta["boxes"], delta["previous_boxes"], "new_object")
        assert result["state"] == "done" and result["answer"] == outcome
