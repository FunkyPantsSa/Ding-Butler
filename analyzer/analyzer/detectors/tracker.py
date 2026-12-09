from __future__ import annotations

import time
from typing import Dict, List, Optional, Tuple


class Track:
    __slots__ = (
        "tid",
        "cls",
        "bbox",
        "score",
        "hits",
        "misses",
        "first_seen",
        "last_seen",
        "centers",
        "posture",
        "last_posture_ts",
        "observation",
    )

    def __init__(self, tid: int, det: dict, now: float) -> None:
        self.tid = tid
        self.observation = det
        self.cls = int(det["cls"])
        self.bbox = list(det["bbox"])
        self.score = float(det["score"])
        self.hits = 1
        self.misses = 0.0
        self.first_seen = now
        self.last_seen = now
        x1, y1, x2, y2 = self.bbox
        self.centers: List[Tuple[float, float]] = [((x1 + x2) / 2, (y1 + y2) / 2)]
        self.posture: Optional[str] = None
        self.last_posture_ts = now

    def center(self) -> Tuple[float, float]:
        return self.centers[-1]

    def age(self, now: float) -> float:
        return now - self.first_seen


class SimpleTracker:
    """Lightweight IoU + center-distance fallback tracker for multi-fps streams."""

    def __init__(self, iou_th: float = 0.3, max_misses: float = 1.5, min_hits: int = 2, conservative: bool = False) -> None:
        self.iou_th = iou_th
        self.max_misses = max_misses
        self.min_hits = min_hits
        self.conservative = conservative
        self.observed: list[Track] = []
        self.tracks: Dict[int, Track] = {}
        self._next_id = 1

    @staticmethod
    def _iou(a: List[float], b: List[float]) -> float:
        ax1, ay1, ax2, ay2 = a
        bx1, by1, bx2, by2 = b
        ix = max(0.0, min(ax2, bx2) - max(ax1, bx1))
        iy = max(0.0, min(ay2, by2) - max(ay1, by1))
        inter = ix * iy
        if inter <= 0:
            return 0.0
        ua = (ax2 - ax1) * (ay2 - ay1) + (bx2 - bx1) * (by2 - by1) - inter
        return inter / max(ua, 1e-6)

    def reset(self) -> None:
        self.tracks.clear()
        self.observed = []
        self._next_id = 1

    def update(self, dets: List[dict], now: Optional[float] = None) -> List[Track]:
        now = now if now is not None else time.time()
        # Expire before association: a new arrival after a decode gap must not
        # inherit the previous person's posture and inactivity history.
        for tid in list(self.tracks):
            if now - self.tracks[tid].last_seen > self.max_misses:
                del self.tracks[tid]
        unmatched = list(range(len(dets)))
        observed: list[Track] = []
        if self.conservative:
            # Keep ambiguous overlaps independent instead of selecting a target
            # based on detection order. Project the latest observed movement.
            predicted = {t.tid: self._project(t, now) for t in self.tracks.values()}
            choices = {
                t.tid: [i for i, det in enumerate(dets)
                        if det["cls"] == t.cls and self._iou(predicted[t.tid], det["bbox"]) > self.iou_th]
                for t in self.tracks.values()
            }
            for tid, candidates in choices.items():
                if len(candidates) == 1 and sum(candidates[0] in other for other in choices.values()) == 1:
                    i = candidates[0]
                    unmatched.remove(i)
                    track = self.tracks[tid]
                    self._refresh(track, dets[i], now)
                    observed.append(track)
        else:
            observed = self._associate(dets, unmatched, now)

        for di in unmatched:
            t = Track(self._next_id, dets[di], now)
            self._next_id += 1
            self.tracks[t.tid] = t
            observed.append(t)

        self.observed = observed
        return [t for t in self.tracks.values() if t.hits >= self.min_hits and t in observed]

    @staticmethod
    def _project(t: Track, now: float) -> list[float]:
        if len(t.centers) < 2 or now - t.last_seen > 1.5:
            return t.bbox
        cx, cy = t.centers[-1]
        px, py = t.centers[-2]
        return [t.bbox[0] + cx - px, t.bbox[1] + cy - py,
                t.bbox[2] + cx - px, t.bbox[3] + cy - py]

    def _associate(self, dets: list[dict], unmatched: list[int], now: float) -> list[Track]:
        observed = []

        for t in list(self.tracks.values()):
            best = None
            best_iou = self.iou_th
            for di in unmatched:
                if int(dets[di]["cls"]) != t.cls:
                    continue
                iou = self._iou(t.bbox, dets[di]["bbox"])
                if iou > best_iou:
                    best, best_iou = di, iou
            if best is not None:
                unmatched.remove(best)
                self._refresh(t, dets[best], now)
                observed.append(t)
            else:
                t.misses = now - t.last_seen

        # Center-distance fallback so sudden falls (vertical -> horizontal bbox) preserve track_id
        for t in list(self.tracks.values()):
            if t in observed or not unmatched:
                continue
            x1, y1, x2, y2 = t.bbox
            diag = ((x2 - x1) ** 2 + (y2 - y1) ** 2) ** 0.5
            cx, cy = t.center()
            best = None
            best_d = 0.6 * diag
            for di in unmatched:
                if int(dets[di]["cls"]) != t.cls:
                    continue
                bx1, by1, bx2, by2 = dets[di]["bbox"]
                d = (((bx1 + bx2) / 2 - cx) ** 2 + ((by1 + by2) / 2 - cy) ** 2) ** 0.5
                if d < best_d:
                    best, best_d = di, d
            if best is not None:
                unmatched.remove(best)
                self._refresh(t, dets[best], now)
                observed.append(t)

        return observed

    @staticmethod
    def _refresh(t: Track, det: dict, now: float) -> None:
        t.observation = det
        t.bbox = list(det["bbox"])
        t.score = float(det["score"])
        t.hits += 1
        t.misses = 0.0
        t.last_seen = now
        x1, y1, x2, y2 = t.bbox
        t.centers.append(((x1 + x2) / 2, (y1 + y2) / 2))
        t.centers = t.centers[-120:]
