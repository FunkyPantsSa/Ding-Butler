from __future__ import annotations

import collections
import os
from typing import Optional
import numpy as np

from analyzer.models.person_pet import YoloOnnx
from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, confidence_threshold


class FireSmokeDetector:
    def __init__(
        self,
        model_path: str,
        class_names=("smoke", "fire"),
        score_th: float = DEFAULT_CONFIDENCE_THRESHOLD,
        window_sec: float = 6.0,
        min_hits: int = 2,
        *,
        device: str = "auto",
    ) -> None:
        self.model = YoloOnnx(model_path, threads=1, device=device)
        self.names = list(class_names)
        self.score_th = confidence_threshold(score_th)
        self.window_sec = window_sec
        self.min_hits = min_hits
        self.hits: collections.deque = collections.deque()
        self.latest_detections: list[dict] = []

    @classmethod
    def try_load(cls, model_dir: str, score_th: float = DEFAULT_CONFIDENCE_THRESHOLD, *, device: str = "auto") -> Optional["FireSmokeDetector"]:
        path = os.getenv("FIRE_MODEL", os.path.join(model_dir, "fire-smoke-yolov8n.onnx"))
        if not path or not os.path.exists(path):
            return None
        return cls(path, score_th=score_th, device=device)

    def reset(self) -> None:
        self.hits.clear()
        self.latest_detections = []

    def update(self, frame: np.ndarray, now: float) -> Optional[dict]:
        self.latest_detections = []
        h, w = frame.shape[:2]
        dets = []
        for d in self.model(frame, self.score_th):
            x1, y1, x2, y2 = d["bbox"]
            if (x2 - x1) * (y2 - y1) < 0.0005 * w * h:
                continue
            label = self.names[d["cls"]] if d["cls"] < len(self.names) else "fire"
            dets.append((now, label, float(d["score"]), d["bbox"]))
        self.hits.extend(dets)
        self.latest_detections = [{"label": label, "score": score, "bbox": bbox} for _, label, score, bbox in dets]
        while self.hits and now - self.hits[0][0] > self.window_sec:
            self.hits.popleft()
        if not dets:
            return None
        best = max(dets, key=lambda item: item[2])
        return {"label": best[1], "score": best[2], "bbox": best[3], "hits": len(self.hits)}
