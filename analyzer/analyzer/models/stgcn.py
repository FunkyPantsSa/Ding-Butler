from __future__ import annotations

import os
from collections import deque
from typing import Dict, Optional
import numpy as np
from analyzer.models.onnx_provider import create_inference_session

WINDOW_SEC = 4.0
T = 20
V = 17
KP_TH = 0.3
MAX_GAP = 1.0


def resample(samples, t_end: float, window: float = WINDOW_SEC, frames: int = T):
    out = np.zeros((frames, V, 3), np.float32)
    if not samples:
        return out, 0.0
    ts = np.array([s[0] for s in samples], np.float64)
    grid = t_end - window + np.arange(frames) * window / (frames - 1)
    good = 0
    for j, t in enumerate(grid):
        i = int(np.searchsorted(ts, t, side="right")) - 1
        a = samples[i][1] if i >= 0 else None
        b = samples[i + 1][1] if i + 1 < len(samples) else None
        ta = ts[i] if i >= 0 else -1e18
        tb = ts[i + 1] if i + 1 < len(samples) else 1e18
        if a is not None and b is not None and tb - ta <= MAX_GAP:
            w = (t - ta) / max(tb - ta, 1e-6)
            fr = np.where(
                (a[:, 2:3] > KP_TH) & (b[:, 2:3] > KP_TH),
                a * (1 - w) + b * w,
                np.where(a[:, 2:3] >= b[:, 2:3], a, b),
            )
        elif a is not None and t - ta <= MAX_GAP / 2:
            fr = a
        elif b is not None and tb - t <= MAX_GAP / 2:
            fr = b
        else:
            continue
        out[j] = fr
        if (fr[:, 2] > KP_TH).sum() >= 5:
            good += 1
    return out, good / frames


def normalize(win: np.ndarray) -> np.ndarray:
    x = win.copy()
    vis = x[..., 2] > KP_TH
    origin, scale = None, 0.0
    for t in range(x.shape[0]):
        v = vis[t]
        if v.sum() < 3:
            continue
        pts = x[t, v, :2]
        scale = max(scale, float(np.ptp(pts[:, 0])), float(np.ptp(pts[:, 1])))
        if origin is None:
            origin = x[t, [11, 12], :2].mean(0) if vis[t, 11] and vis[t, 12] else pts.mean(0)
    if origin is None or scale < 1e-3:
        return np.zeros((3,) + x.shape[:2], np.float32)
    x[..., :2] = (x[..., :2] - origin) / scale
    x[~vis] = 0
    return x.transpose(2, 0, 1).astype(np.float32)


def _softmax(z: np.ndarray) -> np.ndarray:
    z = z - z.max()
    e = np.exp(z)
    return e / e.sum()


class FallClassifier:
    """Optional ST-GCN ONNX fall classifier; degrades gracefully if model file is missing."""

    def __init__(self, path: str, threads: int = 1, min_cover: float = 0.6, *, device: str = "auto") -> None:
        import onnxruntime as ort

        so = ort.SessionOptions()
        so.intra_op_num_threads = threads
        self.sess = create_inference_session(path, so, device=device)
        self.input = self.sess.get_inputs()[0].name
        self.min_cover = min_cover
        self.buf: Dict[int, deque] = {}

    @classmethod
    def try_load(cls, model_dir: str, *, device: str = "auto") -> Optional["FallClassifier"]:
        path = os.getenv("FALL_GCN_MODEL", os.path.join(model_dir, "fall_stgcn.onnx"))
        if not path or not os.path.exists(path):
            return None
        try:
            return cls(path, device=device)
        except Exception:
            return None

    def reset(self) -> None:
        self.buf.clear()

    def update(self, tid: int, ts: float, kpts: Optional[list]) -> Optional[float]:
        b = self.buf.setdefault(tid, deque())
        b.append((ts, np.asarray(kpts, np.float32) if kpts else None))
        while b and ts - b[0][0] > WINDOW_SEC + MAX_GAP:
            b.popleft()
        win, cover = resample(list(b), ts)
        if cover < self.min_cover:
            return None
        x = normalize(win)[None].astype(np.float32)
        logits = self.sess.run(None, {self.input: x})[0]
        return float(_softmax(logits[0])[1])
