from __future__ import annotations

from typing import Dict, Optional, Tuple
import numpy as np


class PostureSM:
    """Posture state machine (stand / sit / lie) with hysteresis per track_id."""

    HYS = 2

    def __init__(self, stand_aspect_max: float = 0.9, lying_aspect_min: float = 1.1) -> None:
        self.stand_aspect_max = stand_aspect_max
        self.lying_aspect_min = lying_aspect_min
        self.sm: Dict[int, dict] = {}

    def reset(self) -> None:
        self.sm.clear()

    def _geom(self, kpts: Optional[list], bbox: list) -> Tuple[Optional[float], Optional[float], float]:
        x1, y1, x2, y2 = bbox
        aspect = (x2 - x1) / max(y2 - y1, 1e-6)
        if not kpts:
            return None, None, aspect

        def mid(i: int, j: int):
            a, b = kpts[i], kpts[j]
            if a[2] > 0.3 and b[2] > 0.3:
                return (a[0] + b[0]) / 2, (a[1] + b[1]) / 2
            return None

        ms = mid(5, 6)
        mh = mid(11, 12)
        if not ms or not mh:
            return None, None, aspect
        vx, vy = mh[0] - ms[0], mh[1] - ms[1]
        angle = float(abs(np.degrees(np.arctan2(vx, vy))))
        return angle, float(np.hypot(vx, vy)), aspect

    def _state_of(self, angle: Optional[float], aspect: float) -> str:
        if angle is None:
            if aspect > self.lying_aspect_min:
                return "lie"
            if aspect < self.stand_aspect_max:
                return "stand"
            return "unknown"
        if angle < 35:
            return "stand"
        if angle > 65:
            return "lie"
        return "sit"

    def update(self, tid: int, kpts: Optional[list], bbox: list, now: float) -> dict:
        st = self.sm.setdefault(
            tid,
            {
                "state": "unknown",
                "cand": None,
                "cand_n": 0,
                "last_stand_ts": now,
                "lying_since": None,
                "kpts_ok": False,
                "fall_flag": False,
            },
        )
        if st["state"] == "stand":
            st["last_stand_ts"] = now
        angle, _, aspect = self._geom(kpts, bbox)
        st["kpts_ok"] = angle is not None
        new = self._state_of(angle, aspect)
        fall_trigger = False
        if new == st["state"] or new == "unknown":
            st["cand"], st["cand_n"] = None, 0
        else:
            st["cand_n"] = st["cand_n"] + 1 if st["cand"] == new else 1
            st["cand"] = new
            if st["cand_n"] >= self.HYS:
                prev, st["state"] = st["state"], new
                st["cand"], st["cand_n"] = None, 0
                if new == "stand":
                    st["last_stand_ts"] = now
                    st["fall_flag"] = False
                if new == "lie":
                    st["lying_since"] = now
                    if prev == "stand" and now - st["last_stand_ts"] < 2.5 and st["kpts_ok"] and not st["fall_flag"]:
                        st["fall_flag"] = True
                        fall_trigger = True
                else:
                    st["lying_since"] = None
        return {
            "posture": st["state"],
            "angle_deg": angle,
            "aspect": aspect,
            "kpts_ok": st["kpts_ok"],
            "fall_candidate": fall_trigger,
            "lying_sec": (now - st["lying_since"]) if st["lying_since"] else 0.0,
            "is_child": self._is_child(kpts, st["state"]),
            "energy": self._energy(st, kpts, bbox, now),
            "still_sec": (now - st.get("last_move", now)),
        }

    @staticmethod
    def _is_child(kpts: Optional[list], posture: str) -> bool:
        if not kpts or posture != "stand":
            return False
        def pt(idx: int):
            return (kpts[idx][0], kpts[idx][1]) if kpts[idx][2] > 0.3 else None
        def mid(a, b):
            if a and b:
                return ((a[0] + b[0]) / 2, (a[1] + b[1]) / 2)
            return a or b
        nose = pt(0)
        hip = mid(pt(11), pt(12))
        ankle = mid(pt(15), pt(16))
        if not (nose and hip and ankle):
            return False
        body = float(np.hypot(ankle[0] - nose[0], ankle[1] - nose[1]))
        leg = float(np.hypot(ankle[0] - hip[0], ankle[1] - hip[1]))
        return body >= 10.0 and (leg / body) < 0.46

    @staticmethod
    def _energy(st: dict, kpts: Optional[list], bbox: list, now: float) -> float:
        x1, y1, x2, y2 = bbox
        diag = max(float(np.hypot(x2 - x1, y2 - y1)), 1.0)
        cx, cy = (x1 + x2) / 2, (y1 + y2) / 2
        prev_kpts = st.get("prev_kpts")
        prev_center = st.get("prev_center", (cx, cy))
        energy = None
        if prev_kpts and kpts:
            dists = [
                np.hypot(a[0] - b[0], a[1] - b[1])
                for a, b in zip(prev_kpts, kpts)
                if a[2] > 0.3 and b[2] > 0.3
            ]
            if dists:
                energy = float(np.mean(dists)) / diag
        if energy is None:
            energy = float(np.hypot(cx - prev_center[0], cy - prev_center[1])) / diag
        st["prev_kpts"] = kpts
        st["prev_center"] = (cx, cy)
        if energy > 0.02 or "last_move" not in st:
            st["last_move"] = now
        return round(energy, 4)


class MobilityFilter:
    """Filters stationary statues/furniture that never moved >= th * W."""

    def __init__(self, th: float = 0.04, jumps_needed: int = 2) -> None:
        self.th = th
        self.jumps_needed = jumps_needed
        self.seen: Dict[int, dict] = {}

    def reset(self) -> None:
        self.seen.clear()

    def update(self, tid: int, center: Tuple[float, float], width: float) -> bool:
        cx, cy = center
        m = self.seen.setdefault(tid, {"ax": cx, "ay": cy, "jumps": 0})
        if abs(cx - m["ax"]) + abs(cy - m["ay"]) > self.th * max(width, 1.0):
            m["ax"], m["ay"] = cx, cy
            m["jumps"] += 1
        return m["jumps"] >= self.jumps_needed
