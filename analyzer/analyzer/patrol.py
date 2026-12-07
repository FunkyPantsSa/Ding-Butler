"""Static patrol images run independently of the live detector pipeline."""
from __future__ import annotations

import base64
import json
import os
import re
import threading
import time
from dataclasses import dataclass
from urllib.parse import urlsplit

import cv2
import numpy as np
import requests
from urllib3.exceptions import HTTPError as TransportError, ReadTimeoutError

VERSION = "opencv-patrol-v2"
QUESTIONS = {
    "new_object": "Is there a new object in image B compared with image A?",
    "removed_object": "Has an object present in image A disappeared in image B?",
    "door_changed": "Is a door visibly more open or more closed in image B compared with image A?",
}
_SMOLVLM2 = "SmolVLM2-2.2B-Instruct"
_INVENTORY_PROMPT = ("Name the visible portable objects that are in contact with the largest piece of "
                     "furniture in the center. Give a short comma-separated list.")
_SCENE_CONTEXT = {"chair", "couch", "curtain", "door", "floor", "furniture", "sofa", "table", "wall", "window"}
_VERDICT_GRAMMAR = 'root ::= "yes" | "no" | "unclear"'
_CPU_SLOT = threading.BoundedSemaphore(1)
_MODEL_SLOT = threading.BoundedSemaphore(1)


def photo(encoded: str) -> np.ndarray:
    if not isinstance(encoded, str) or len(encoded) > 11_184_812:
        raise ValueError("invalid image")
    raw = base64.b64decode(encoded, validate=True)
    image = cv2.imdecode(np.frombuffer(raw, dtype=np.uint8), cv2.IMREAD_COLOR)
    if image is None or min(image.shape[:2]) < 32 or image.size > 50_000_000:
        raise ValueError("invalid image dimensions")
    return image


def reduced(image: np.ndarray, width: int = 640) -> np.ndarray:
    h, w = image.shape[:2]
    if w <= width:
        return image
    return cv2.resize(image, (width, max(1, round(h * width / w))), interpolation=cv2.INTER_AREA)


def _normalized(gray: np.ndarray) -> np.ndarray:
    lo, hi = np.percentile(gray[::3, ::3], (5, 95))
    return np.clip((gray.astype(np.float32) - lo) * (185 / max(hi - lo, 22)) + 35, 0, 255).astype(np.uint8)


def _overlay_mask(h: int, w: int) -> np.ndarray:
    mask = np.full((h, w), 255, np.uint8)
    # Typical camera clocks are in the top corners, outside the valid scene.
    mask[:round(h * .075), :round(w * .44)] = 0
    mask[:round(h * .075), round(w * .56):] = 0
    return mask


def _ir_switch(a: np.ndarray, b: np.ndarray) -> bool:
    def color(image):
        sample = image[::4, ::4].astype(np.int16)
        return float(np.mean(np.ptp(sample, axis=2) > 17))
    one, two = color(a), color(b)
    return min(one, two) < .012 and max(one, two) > .065


def _looks_concealed(image: np.ndarray) -> bool:
    # Missing HEVC references can produce a nearly neutral mid-gray frame
    # with enough visible blocks to pass the background stability check.
    sample = image[::8, ::8]
    darkest, lightest = sample.min(axis=2), sample.max(axis=2)
    gray = (darkest >= 120) & (lightest <= 136) & (lightest - darkest <= 8)
    if float(np.mean(gray)) < .8:
        return False
    luma = cv2.cvtColor(sample, cv2.COLOR_BGR2GRAY)
    neutral = (luma >= 128) & (luma <= 132) & (lightest - darkest <= 6)
    return float(np.mean(neutral)) >= .7


def _candidate_transforms(a, b, mask):
    yield np.eye(2, 3, dtype=np.float32)
    h, w = a.shape
    window = cv2.createHanningWindow((w, h), cv2.CV_32F)
    (dx, dy), response = cv2.phaseCorrelate(
        a.astype(np.float32) * (mask > 0), b.astype(np.float32) * (mask > 0), window)
    if response > .08:
        yield np.array([[1., 0., dx], [0., 1., dy]], dtype=np.float32)
    detector = cv2.ORB_create(nfeatures=900, fastThreshold=13)
    ka, da = detector.detectAndCompute(a, mask)
    kb, db = detector.detectAndCompute(b, mask)
    if da is None or db is None or len(db) < 2:
        return
    matches = [m for m, n in cv2.BFMatcher(cv2.NORM_HAMMING).knnMatch(da, db, k=2) if m.distance < .75 * n.distance]
    if len(matches) < 10:
        return
    estimate, inliers = cv2.estimateAffinePartial2D(
        np.float32([ka[m.queryIdx].pt for m in matches]),
        np.float32([kb[m.trainIdx].pt for m in matches]), ransacReprojThreshold=2.5)
    if estimate is not None and inliers.sum() >= 9:
        yield estimate.astype(np.float32)


@dataclass
class Aligned:
    a: np.ndarray
    b: np.ndarray
    mask: np.ndarray
    transform: np.ndarray
    quality: float


def _aligned(a: np.ndarray, b: np.ndarray, mode: str) -> tuple[Aligned | None, str]:
    a, b = reduced(a), reduced(b)
    h, w = b.shape[:2]
    if abs(a.shape[1] / a.shape[0] - w / h) > .035:
        return None, "alignment_failed"
    if a.shape != b.shape:
        a = cv2.resize(a, (w, h), interpolation=cv2.INTER_AREA)
    if _ir_switch(a, b):
        return None, "infrared_switch"
    gray_a = cv2.cvtColor(a, cv2.COLOR_BGR2GRAY)
    gray_b = cv2.cvtColor(b, cv2.COLOR_BGR2GRAY)
    if mode == "stable":
        exposure_delta = float(np.median(gray_b[::3, ::3].astype(np.int16) - gray_a[::3, ::3]))
        if abs(exposure_delta) > 13:
            return None, "exposure_unstable"
    a, b = [cv2.GaussianBlur(_normalized(g), (3, 3), 0) for g in (gray_a, gray_b)]
    mask = _overlay_mask(h, w)
    # Correlate high-frequency structure in cells so local moving subjects
    # cannot dominate the transform or conceal a different field of view.
    b_detail = b.astype(np.float32) - cv2.GaussianBlur(b, (0, 0), 3).astype(np.float32)
    best = None
    best_score = -1.
    point_background_verified = False
    for transform in _candidate_transforms(a, b, mask):
        scale = float(np.hypot(*transform[:, 0]))
        angle = abs(float(np.degrees(np.arctan2(transform[1, 0], transform[0, 0]))))
        center = transform @ np.array([w / 2, h / 2, 1.])
        shift = max(abs(center[0] - w / 2) / w, abs(center[1] - h / 2) / h)
        if not (.965 <= scale <= 1.035 and angle <= 3.5 and shift <= .07):
            continue
        valid = cv2.warpAffine(mask, transform, (w, h), flags=cv2.INTER_NEAREST) & mask
        valid = cv2.erode(valid, np.ones((5, 5), np.uint8))
        if np.count_nonzero(valid) < np.count_nonzero(mask) * .80:
            continue
        warped = cv2.warpAffine(a, transform, (w, h))
        a_detail = warped.astype(np.float32) - cv2.GaussianBlur(warped, (0, 0), 3).astype(np.float32)
        scores = {}
        for row in range(5):
            for col in range(7):
                tile = np.s_[row*h//5:(row+1)*h//5, col*w//7:(col+1)*w//7]
                keep = valid[tile] > 0
                if np.mean(keep) < .6:
                    continue
                x, y = a_detail[tile][keep], b_detail[tile][keep]
                if max(float(np.std(x)), float(np.std(y))) < 2.4:
                    continue
                power = float(np.linalg.norm(x) * np.linalg.norm(y))
                scores[row, col] = float(np.dot(x, y)) / max(power, 1.)
        if len(scores) < 6:
            continue
        correlations = np.array(list(scores.values()))
        fraction = float(np.mean(correlations > .55))
        median = float(np.median(correlations))
        quality = min(fraction, median)
        score = .6 * fraction + .4 * median
        if score > best_score:
            best_score = score
            best = Aligned(cv2.warpAffine(gray_a, transform, (w, h)), gray_b, valid, transform, quality)
            point_background_verified = False
            # When a local change covers part of the scene, require a closer
            # pose and strong matching background across the whole image.
            if (mode == "point_view" and fraction >= .60 and median >= .80 and
                    shift <= .02 and angle <= 1. and .985 <= scale <= 1.015):
                quadrants = {(row >= 2, col >= 3) for (row, col), corr in scores.items() if corr >= .75}
                point_background_verified = len(quadrants) == 4 and np.count_nonzero(correlations >= .75) >= 10
    quality_min = .68 if mode in {"view", "point_view"} else .52
    if best is None or (best.quality < quality_min and not point_background_verified):
        return None, "alignment_failed"
    if mode == "stable":
        center = best.transform @ np.array([w / 2, h / 2, 1.])
        if np.linalg.norm(center - (w / 2, h / 2)) > max(2.5, w*.007) or abs(float(best.transform[1, 0])) > .012:
            return None, "frame_unstable"
    return best, ""


def _box(x, y, w, h, scale_w, scale_h):
    return {key: round(float(value), 6) for key, value in
            zip(("x", "y", "w", "h"), (x/scale_w, y/scale_h, w/scale_w, h/scale_h))}


def _inverse_box(rect, transform, w, h):
    x, y, rw, rh = rect
    corners = np.array([[x, y, 1], [x+rw, y, 1], [x, y+rh, 1], [x+rw, y+rh, 1]])
    points = corners @ cv2.invertAffineTransform(transform).T
    low = np.maximum(points.min(axis=0), 0)
    high = np.minimum(points.max(axis=0), (w, h))
    return _box(*low, *(high-low), w, h)


def compare(before: np.ndarray, after: np.ndarray, mode: str = "compare", region: dict | None = None) -> dict:
    result = {"status": "unclear", "algorithm_version": VERSION}
    if _looks_concealed(before) or _looks_concealed(after):
        return {**result, "reason": "frame_corrupt"}
    aligned, reason = _aligned(before, after, mode)
    if aligned is None:
        return {**result, "reason": reason}
    h, w = aligned.b.shape
    x, y, rw, rh = cv2.boundingRect(aligned.mask)
    result.update(transform=aligned.transform.flatten().tolist(), overlap=_box(x, y, rw, rh, w, h),
                  alignment=round(aligned.quality, 4))
    if mode != "compare":
        return {**result, "status": "verified"}
    mask = aligned.mask.copy()
    if region is not None:
        x, y, rw, rh = (float(region[key]) for key in ("x", "y", "w", "h"))
        if not (0 <= x < 1 and 0 <= y < 1 and 0 < rw <= 1-x+1e-8 and 0 < rh <= 1-y+1e-8):
            raise ValueError("invalid region")
        roi = np.zeros_like(mask)
        roi[round(y*h):round((y+rh)*h), round(x*w):round((x+rw)*w)] = 255
        mask &= roi
    area = np.count_nonzero(mask)
    if area < 100:
        return {**result, "reason": "insufficient_overlap"}
    before_gray = cv2.GaussianBlur(aligned.a, (3, 3), 0).astype(np.float32)
    after_gray = cv2.GaussianBlur(aligned.b, (3, 3), 0).astype(np.float32)
    background = aligned.mask[::2, ::2] > 0
    left, right = before_gray[::2, ::2][background], after_gray[::2, ::2][background]
    # Fit exposure on paired background intensities. Median bins keep a local
    # object from shifting the global tone curve for every other pixel.
    levels = []
    for value in range(16, 240, 16):
        samples = (left >= value) & (left < value + 16)
        if np.count_nonzero(samples) >= 50:
            levels.append((float(np.median(left[samples])), float(np.median(right[samples]))))
    gain = 1.
    if len(levels) >= 4:
        x, y = np.array(levels).T
        gain = float(np.clip(np.polyfit(x, y, 1)[0], .65, 1.45))
    bias = float(np.median(right - gain * left))
    difference = (np.abs(after_gray - (gain * before_gray + bias)) > 23).astype(np.uint8) * 255 & mask
    difference = cv2.morphologyEx(difference, cv2.MORPH_OPEN, np.ones((3, 3), np.uint8))
    difference = cv2.morphologyEx(difference, cv2.MORPH_CLOSE, np.ones((7, 7), np.uint8)) & mask
    _, _, components, _ = cv2.connectedComponentsWithStats(difference)
    regions = sorted((tuple(int(v) for v in stat) for stat in components[1:] if stat[4] >= max(30, area * .0012)),
                     key=lambda stat: stat[4], reverse=True)
    ratio = sum(stat[4] for stat in regions) / area
    chosen = [stat[:4] for stat in regions[:16]]
    return {**result, "status": "changed" if chosen else "unchanged", "area_ratio": round(ratio, 6),
            "boxes": [_box(*rect, w, h) for rect in chosen],
            "previous_boxes": [_inverse_box(rect, aligned.transform, w, h) for rect in chosen]}


def _cropped(image, boxes, size):
    h, w = image.shape[:2]
    left = min(b["x"] for b in boxes)
    top = min(b["y"] for b in boxes)
    right = max(b["x"] + b["w"] for b in boxes)
    bottom = max(b["y"] + b["h"] for b in boxes)
    crop_w, crop_h = size
    cx, cy = (left + right) * w / 2, (top + bottom) * h / 2
    x, y = int(np.clip(cx - crop_w / 2, 0, w - crop_w)), int(np.clip(cy - crop_h / 2, 0, h - crop_h))
    return reduced(image[y:y+crop_h, x:x+crop_w], 480)


def _model_answer(endpoint, model_id, content, *, max_tokens=8, grammar=_VERDICT_GRAMMAR, read_timeout=32):
    payload = {"model": model_id, "messages": [{"role": "user", "content": content}],
               "temperature": 0, "max_tokens": max_tokens, "stream": False}
    if grammar is None:
        payload["repeat_penalty"] = 1.12
    else:
        payload["grammar"] = grammar
    with requests.post(endpoint + "/v1/chat/completions", json=payload,
                       timeout=(3, read_timeout), allow_redirects=False, stream=True) as response:
        if response.status_code != 200:
            raise requests.RequestException("model unavailable")
        response.raw.decode_content = True
        raw = response.raw.read(4097)
        if len(raw) > 4096:
            raise ValueError("oversized response")
        return json.loads(raw)["choices"][0]["message"]["content"].strip().lower()


def _portable_objects(answer: str) -> set[str]:
    if answer.rstrip(".") in {"none", "no objects", "nothing", "empty"}:
        return set()
    objects = {name.strip() for name in answer.rstrip(".").split(",")}
    if len(objects) > 6 or any(not re.fullmatch(r"[a-z]+(?:[ -][a-z]+){0,3}", name) for name in objects):
        raise ValueError("invalid inventory")
    return objects - _SCENE_CONTEXT


def review(before: np.ndarray, after: np.ndarray, boxes: list, previous_boxes: list, question: str) -> dict:
    endpoint = os.getenv("ANALYZER_PATROL_MODEL_URL", "").rstrip("/")
    if not endpoint:
        return {"state": "skipped", "reason": "model_unavailable"}
    parsed = urlsplit(endpoint)
    if parsed.scheme not in {"http", "https"} or not parsed.hostname or parsed.username or parsed.query or parsed.fragment:
        return {"state": "failed", "reason": "model_configuration"}
    if question not in QUESTIONS or not boxes or len(boxes) != len(previous_boxes) or len(boxes) > 16:
        raise ValueError("invalid review request")
    h, w = min(before.shape[0], after.shape[0]), min(before.shape[1], after.shape[1])
    if min(w, h) < 160:
        return {"state": "skipped", "reason": "crop_too_small"}
    before, after = [cv2.resize(image, (w, h), interpolation=cv2.INTER_AREA) for image in (before, after)]
    model_id = os.getenv("ANALYZER_PATROL_MODEL_ID", "SmolVLM-256M-Instruct")
    inventory = model_id == _SMOLVLM2 and question == "new_object"
    if inventory:
        # A single foreground region gives this model enough detail to name
        # small items. Direct yes/no prompting called unchanged samples added.
        primary = max(range(len(boxes)), key=lambda i: boxes[i]["w"] * boxes[i]["h"])
        boxes, previous_boxes = [boxes[primary]], [previous_boxes[primary]]
    def span(boxes, begin, length):
        return max(b[begin] + b[length] for b in boxes) - min(b[begin] for b in boxes)
    size = (min(w, max(160, round(w * (max(span(boxes, "x", "w"), span(previous_boxes, "x", "w")) + .14)))),
            min(h, max(160, round(h * (max(span(boxes, "y", "h"), span(previous_boxes, "y", "h")) + .14)))))
    images = []
    for image, regions in ((before, previous_boxes), (after, boxes)):
        ok, jpg = cv2.imencode(".jpg", _cropped(image, regions, size))
        if not ok:
            return {"state": "skipped", "reason": "crop_unavailable"}
        images.append({"type": "image_url", "image_url": {
            "url": "data:image/jpeg;base64," + base64.b64encode(jpg).decode("ascii")}})
    started = time.monotonic()
    result = {"backend": f"llama.cpp/{model_id}"}
    try:
        if inventory:
            def identify(image):
                prompt = [image, {"type": "text", "text": _INVENTORY_PROMPT}]
                return _portable_objects(_model_answer(endpoint, model_id, prompt,
                                                       max_tokens=30, grammar=None, read_timeout=16))

            previous_objects, current_objects = map(identify, images)
            answer = "yes" if current_objects - previous_objects else "no"
        else:
            content = [
                {"type": "text", "text": "A (previous)"}, images[0],
                {"type": "text", "text": "B (current)"}, images[1],
                {"type": "text", "text": QUESTIONS[question] + " Answer only yes, no, or unclear."},
            ]
            answer = _model_answer(endpoint, model_id, content)
        if answer in {"yes", "no", "unclear"}:
            result.update(state="done", answer=answer)
        else:
            result.update(state="failed", reason="model_invalid_output")
    except (requests.Timeout, TimeoutError, ReadTimeoutError):
        result.update(state="failed", reason="model_timeout")
    except (requests.RequestException, OSError, TransportError):
        result.update(state="failed", reason="model_unavailable")
    except (ValueError, KeyError, IndexError, TypeError, AttributeError):
        result.update(state="failed", reason="model_invalid_output")
    result["runtime_ms"] = round((time.monotonic() - started) * 1000)
    return result


def handle(payload: dict, model: bool) -> tuple[int, dict]:
    if not isinstance(payload, dict):
        return 400, {"reason": "invalid_request"}
    slot = _MODEL_SLOT if model else _CPU_SLOT
    if not slot.acquire(blocking=False):
        return 429, {"reason": "busy"}
    try:
        if model:
            return 200, review(photo(payload["before"]), photo(payload["after"]), payload["boxes"],
                               payload["previous_boxes"], payload["question"])
        mode = payload.get("mode", "compare")
        if mode == "stable":
            samples = payload["samples"]
            if len(samples) != 3:
                raise ValueError("three samples required")
            images = [photo(frame) for frame in samples]
            for previous, current in zip(images, images[1:]):
                result = compare(previous, current, mode)
                if result["status"] != "verified":
                    return 200, result
            return 200, result
        if mode not in {"view", "point_view", "compare"}:
            raise ValueError("invalid mode")
        return 200, compare(photo(payload["before"]), photo(payload["after"]), mode, payload.get("region"))
    except (ValueError, KeyError, TypeError, cv2.error, OverflowError):
        return 422, {"status": "unclear", "reason": "invalid_image"}
    finally:
        slot.release()
