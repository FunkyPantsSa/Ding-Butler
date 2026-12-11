from __future__ import annotations

import os
from typing import Dict, List, Optional, Tuple

import cv2
import numpy as np
from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, confidence_threshold
from analyzer.models.onnx_provider import create_inference_session

PERSON, CAT, DOG = 0, 15, 16
CLASS_NAMES: Dict[int, str] = {PERSON: "person", CAT: "cat", DOG: "dog"}


def letterbox(img: np.ndarray, new: int = 640) -> Tuple[np.ndarray, float, int, int]:
    h, w = img.shape[:2]
    r = min(new / h, new / w)
    nh, nw = int(h * r), int(w * r)
    top, left = (new - nh) // 2, (new - nw) // 2
    canvas = np.full((new, new, 3), 114, np.uint8)
    canvas[top : top + nh, left : left + nw] = cv2.resize(img, (nw, nh))
    return canvas, r, left, top


class YoloOnnx:
    def __init__(self, path: str, threads: int = 2, providers: Optional[List[str]] = None, *, device: str = "auto") -> None:
        import onnxruntime as ort

        so = ort.SessionOptions()
        so.intra_op_num_threads = threads
        if providers is None:
            self.sess = create_inference_session(path, so, device=device)
        else:
            self.sess = ort.InferenceSession(path, so, providers=providers)
        self.input = self.sess.get_inputs()[0].name
        out_shape = self.sess.get_outputs()[0].shape
        self.is_pose = len(out_shape) >= 2 and out_shape[1] == 56

    @classmethod
    def try_load(cls, path: str, threads: int = 2, *, device: str = "auto") -> Optional["YoloOnnx"]:
        if not path or not os.path.exists(path):
            return None
        return cls(path, threads=threads, device=device)

    def __call__(self, img: np.ndarray, score_th: float = DEFAULT_CONFIDENCE_THRESHOLD) -> List[dict]:
        score_th = confidence_threshold(score_th)
        im, r, dx, dy = letterbox(img)
        x = cv2.dnn.blobFromImage(im, scalefactor=1.0 / 255.0, swapRB=True)
        pred = self.sess.run(None, {self.input: x})[0][0].T
        boxes_raw = pred[:, :4]
        cls_ids = None
        kpts = None
        if self.is_pose:
            scores = pred[:, 4]
            kpts = pred[:, 5:].reshape(-1, 17, 3)
        else:
            scores = pred[:, 4:].max(axis=1)

        keep = np.isfinite(scores) & (scores >= score_th) & (scores <= 1.0)
        boxes_raw, scores = boxes_raw[keep], scores[keep]
        if not self.is_pose and len(scores):
            cls_ids = pred[keep, 4:].argmax(axis=1)
        kpts = kpts[keep] if kpts is not None else None
        if not len(scores):
            return []

        xy = boxes_raw[:, :2] - boxes_raw[:, 2:] / 2
        wh = boxes_raw[:, 2:]
        boxes_px = np.concatenate([xy, wh], axis=1)
        # OpenCV NMS uses a strict > comparison. Scores already passed the
        # inclusive filter above; keep boundary values, including zero.
        nms_scores = np.maximum(scores, np.finfo(np.float32).tiny).tolist()
        if cls_ids is not None:
            idx = cv2.dnn.NMSBoxesBatched(
                boxes_px.tolist(), nms_scores, cls_ids.tolist(), 0.0, 0.45
            )
        else:
            idx = cv2.dnn.NMSBoxes(boxes_px.tolist(), nms_scores, 0.0, 0.45)

        out: List[dict] = []
        for i in np.array(idx).flatten():
            bx, by, w, h = boxes_px[i]
            x1, y1 = (bx - dx) / r, (by - dy) / r
            x2, y2 = (bx + w - dx) / r, (by + h - dy) / r
            det = {
                "bbox": [float(x1), float(y1), float(x2), float(y2)],
                "score": float(scores[i]),
                "cls": int(cls_ids[i]) if not self.is_pose else PERSON,
            }
            if kpts is not None:
                k = kpts[i]
                det["kpts"] = [
                    [float((p[0] - dx) / r), float((p[1] - dy) / r), float(p[2])] for p in k
                ]
            out.append(det)
        return out
