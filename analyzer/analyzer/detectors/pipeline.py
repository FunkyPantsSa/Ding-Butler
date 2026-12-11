from __future__ import annotations

import os
import time
from typing import Dict, List, Optional
import numpy as np

from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, confidence_threshold as normalize_threshold, meets_confidence
from analyzer.detectors.tracker import SimpleTracker
from analyzer.models.audio import YamnetOnnx
from analyzer.models.fire_smoke import FireSmokeDetector
from analyzer.models.person_pet import CAT, DOG, PERSON, YoloOnnx
from analyzer.models.pose import MobilityFilter, PostureSM
from analyzer.models.stgcn import FallClassifier


def _preview_box(bbox, width: int, height: int) -> Optional[dict]:
    x1, y1, x2, y2 = bbox
    left, top = max(0.0, x1 / width), max(0.0, y1 / height)
    right, bottom = min(1.0, x2 / width), min(1.0, y2 / height)
    if right <= left or bottom <= top:
        return None
    return {"x": left, "y": top, "w": right - left, "h": bottom - top}


def _event_box(bbox, width: int, height: int) -> dict:
    x1, y1, x2, y2 = bbox
    width, height = max(width, 1), max(height, 1)
    return {
        "x": max(0.0, min(1.0, x1 / width)),
        "y": max(0.0, min(1.0, y1 / height)),
        "w": max(0.0, min(1.0, (x2 - x1) / width)),
        "h": max(0.0, min(1.0, (y2 - y1) / height)),
    }


class DetectorPipeline:
    """Runs enabled multimodal detectors on frames and outputs normalized DetectionEvent dicts."""

    def __init__(
        self,
        model_dir: str,
        enabled: Optional[List[str]] = None,
        ort_threads: int = 2,
        confidence_threshold: float = DEFAULT_CONFIDENCE_THRESHOLD,
        model_devices: Optional[dict[str, str]] = None,
    ) -> None:
        self.model_dir = model_dir
        self.confidence_threshold = normalize_threshold(confidence_threshold)
        self.enabled = set(enabled if enabled is not None else ["person", "pet", "pose", "fire", "smoke", "audio", "stgcn"])
        devices = model_devices or {}
        use_stgcn = {"pose", "stgcn"} <= self.enabled
        self.det = YoloOnnx.try_load(
            os.path.join(model_dir, "yolov8n.onnx"), threads=ort_threads, device=devices.get("person_pet", "auto"),
        ) if self.enabled.intersection({"person", "pet", "pose"}) else None
        self.pose = YoloOnnx.try_load(
            os.path.join(model_dir, "yolov8n-pose.onnx"), threads=ort_threads, device=devices.get("pose", "auto"),
        ) if "pose" in self.enabled else None
        self.stgcn = FallClassifier.try_load(
            model_dir, device=devices.get("stgcn", "auto"),
        ) if use_stgcn and self.pose else None
        self.fire = FireSmokeDetector.try_load(
            model_dir, self.confidence_threshold, device=devices.get("fire_smoke", "auto"),
        ) if self.enabled.intersection({"fire", "smoke"}) else None
        self.audio = YamnetOnnx.try_load(
            model_dir, self.confidence_threshold, device=devices.get("audio", "auto"),
        ) if "audio" in self.enabled else None

        self.tracker = SimpleTracker(min_hits=2)
        self.pet_tracker = SimpleTracker(min_hits=2, max_misses=5.0, conservative=True)
        self.pet_species: dict = {}
        self.frame_targets: list = []
        self.frame_capabilities: dict = {}
        self.posture = PostureSM()
        self.mobility = MobilityFilter()
        # Preview results describe this frame before temporal alert confirmation.
        self.live_detections: List[dict] = []

        # A missing optional model only degrades this pipeline when that
        # detector is enabled. The previous check marked every session as
        # degraded whenever the optional ST-GCN files were absent, even when
        # the user had explicitly disabled ST-GCN (or all detectors).
        missing_enabled_model = (
            (bool(self.enabled.intersection({"person", "pet"})) and self.det is None)
            or ("pose" in self.enabled and self.pose is None)
            or ("stgcn" in self.enabled and self.stgcn is None)
            or (bool(self.enabled.intersection({"fire", "smoke"})) and self.fire is None)
            or ("audio" in self.enabled and self.audio is None)
        )
        self.degraded = missing_enabled_model
        self.loaded_detectors: List[str] = []
        if self.det:
            self.loaded_detectors.extend(["person", "pet"])
        if self.pose:
            self.loaded_detectors.append("pose")
        if self.stgcn:
            self.loaded_detectors.append("stgcn")
        if self.fire:
            self.loaded_detectors.append("fire_smoke")
        if self.audio:
            self.loaded_detectors.append("audio")
        if self.enabled and not self.loaded_detectors:
            self.loaded_detectors.append("synthetic_mock")

    @property
    def model_backends(self) -> dict[str, str]:
        models = {
            "person_pet": self.det, "pose": self.pose, "stgcn": self.stgcn,
            "fire_smoke": self.fire.model if self.fire else None, "audio": self.audio,
        }
        return {name: ", ".join(model.sess.get_providers()) for name, model in models.items() if model is not None}

    @property
    def model_version(self) -> str:
        tag = "yolov8n" if self.det else "mock"
        if self.pose:
            tag += "+pose"
        if self.stgcn:
            tag += "+stgcn"
        else:
            tag += "+posture-fallback"
        return tag

    def reset(self) -> None:
        self.live_detections = []
        self.tracker.reset()
        self.pet_tracker.reset()
        self.pet_species.clear()
        self.frame_targets = []
        self.frame_capabilities = {}
        self.posture.reset()
        self.mobility.reset()
        if self.stgcn:
            self.stgcn.reset()
        if self.fire:
            self.fire.reset()

    def process_frame(
        self,
        frame: np.ndarray,
        session_id: str,
        stream_id: str,
        calibration_version: int,
        pts_ms: int,
        now: Optional[float] = None,
    ) -> List[dict]:
        now = now if now is not None else time.time()
        h, w = frame.shape[:2]
        wall_time_ms = int(now * 1000)
        events: List[dict] = []
        self.live_detections = []
        preview: List[dict] = []

        raw_dets: List[dict] = []
        uncertain: list[dict] = []
        if self.det is not None:
            # Retain borderline boxes as unknown evidence. The original
            # emission threshold still gates all detections and tracker updates.
            candidate_threshold = min(self.confidence_threshold, 0.35)
            for d in self.det(frame, candidate_threshold):
                wanted = (d["cls"] == PERSON and self.enabled.intersection({"person", "pose"})) or (
                    d["cls"] in (CAT, DOG) and "pet" in self.enabled
                )
                if wanted and meets_confidence(d["score"], self.confidence_threshold):
                    raw_dets.append(d)
                elif wanted and meets_confidence(d["score"], candidate_threshold):
                    uncertain.append(d)

        has_person = any(d["cls"] == PERSON for d in raw_dets)
        pose_dets: List[dict] = []
        if self.pose is not None and "pose" in self.enabled and (has_person or self.det is None):
            pose_dets = [
                d for d in self.pose(frame, self.confidence_threshold)
                if meets_confidence(d["score"], self.confidence_threshold)
            ]
            # If detection model is missing, feed pose person boxes into tracker
            if self.det is None:
                raw_dets.extend(pose_dets)

        for detection in raw_dets:
            kind = "PERSON" if detection["cls"] == PERSON else "PET"
            if kind == "PERSON" and not self.enabled.intersection({"person", "pose", "stgcn"}):
                continue
            if kind == "PET" and "pet" not in self.enabled:
                continue
            bbox = _preview_box(detection["bbox"], w, h)
            if bbox is None:
                continue
            species = {CAT: "cat", DOG: "dog"}.get(detection["cls"])
            preview.append(self._make_event(
                session_id, stream_id, kind, detection["score"],
                bbox,
                "", pts_ms, wall_time_ms, calibration_version, {"species": species} if species else {},
            ))

        tracks = self.tracker.update(raw_dets, now=now)
        # Per-track temporal state must expire with the tracker on long-running streams.
        active_ids = self.tracker.tracks.keys()
        for state in (self.posture.sm, self.mobility.seen, self.stgcn.buf if self.stgcn else {}):
            for tid in list(state):
                if tid not in active_ids:
                    del state[tid]
        for tr in tracks:
            norm_bbox = _event_box(tr.bbox, w, h)
            moved = self.mobility.update(tr.tid, tr.center(), w)
            if tr.cls == PERSON and self.enabled.intersection({"person", "pose"}):
                kpts = self._match_kpts(tr.bbox, pose_dets)
                pinfo = self.posture.update(tr.tid, kpts, tr.bbox, now)
                stgcn_prob = self.stgcn.update(tr.tid, now, kpts) if (self.stgcn and kpts) else None
                payload = {
                    "moved": moved,
                    "posture": pinfo["posture"],
                    "lying_sec": round(pinfo["lying_sec"], 2),
                    "fall_candidate": pinfo["fall_candidate"],
                    "stgcn_prob": stgcn_prob,
                    "is_child": pinfo["is_child"],
                    "energy": pinfo["energy"],
                    "still_sec": round(pinfo["still_sec"], 1),
                    "degraded": self.degraded,
                }
                track_id = f"t{tr.tid}"
                if "person" in self.enabled:
                    events.append(self._make_event(
                        session_id, stream_id, "PERSON", tr.score, norm_bbox,
                        track_id, pts_ms, wall_time_ms, calibration_version, payload,
                    ))
                if "pose" in self.enabled and (pinfo["fall_candidate"] or pinfo["posture"] == "lie" or pinfo["still_sec"] >= 30):
                    events.append(self._make_event(
                        session_id, stream_id, "POSE", tr.score, norm_bbox,
                        track_id, pts_ms, wall_time_ms, calibration_version,
                        {**payload, "angle_deg": pinfo["angle_deg"]},
                    ))
            elif tr.cls in (CAT, DOG) and "pet" in self.enabled:
                events.append(
                    self._make_event(
                        session_id=session_id,
                        stream_id=stream_id,
                        det_type="PET",
                        confidence=tr.score,
                        bbox=norm_bbox,
                        track_id=f"t{tr.tid}",
                        pts_ms=pts_ms,
                        wall_time_ms=wall_time_ms,
                        calibration_version=calibration_version,
                        payload={"species": "cat" if tr.cls == CAT else "dog", "moved": moved},
                    )
                )

        if self.fire is not None:
            fres = self.fire.update(frame, now)
            current_fire = getattr(self.fire, "latest_detections", [fres] if fres else [])
            for detection in current_fire:
                if detection["label"] not in self.enabled:
                    continue
                bbox = _preview_box(detection["bbox"], w, h)
                if bbox is None:
                    continue
                preview.append(self._make_event(
                    session_id, stream_id, detection["label"].upper(), detection["score"],
                    bbox,
                    "", pts_ms, wall_time_ms, calibration_version, {},
                ))
            if fres and fres["label"] in self.enabled:
                events.append(
                    self._make_event(
                        session_id=session_id,
                        stream_id=stream_id,
                        det_type="SMOKE" if fres["label"] == "smoke" else "FIRE",
                        confidence=fres["score"],
                        bbox=_event_box(fres["bbox"], w, h),
                        track_id="fire0",
                        pts_ms=pts_ms,
                        wall_time_ms=wall_time_ms,
                        calibration_version=calibration_version,
                        payload={"hits": fres["hits"], "label": fres["label"]},
                    )
                )

        self.live_detections = [event for event in preview if meets_confidence(event["confidence"], self.confidence_threshold)]
        events = [event for event in events if meets_confidence(event["confidence"], self.confidence_threshold)]
        self._collect_frame_targets(raw_dets, events, w, h, now)
        for det in uncertain:
            kind = "PERSON" if det["cls"] == PERSON else "PET"
            if self.frame_capabilities[kind] == "complete":
                self.frame_targets.append({
                    "capability": kind, "confidence": float(det["score"]), "bbox": _preview_box(det["bbox"], w, h),
                    "raw_species": {CAT: "cat", DOG: "dog"}.get(det["cls"], ""),
                })
        return events

    def _collect_frame_targets(self, detections: list[dict], events: list[dict], w: int, h: int, now: float) -> None:
        self.frame_capabilities = {
            "PERSON": "complete" if "person" in self.enabled and (self.det is not None or self.pose is not None) else "not_run",
            "PET": "complete" if "pet" in self.enabled and self.det is not None else "not_run",
        }
        event_by_track = {(event["type"], event["track_id"]): event for event in events}
        legacy = {id(track.observation): track for track in self.tracker.observed}
        pets = [{**det, "cls": CAT, "original": det} for det in detections if det["cls"] in (CAT, DOG)]
        self.pet_tracker.update(pets, now=now)
        pet_tracks = {id(track.observation["original"]): track for track in self.pet_tracker.observed}
        self.pet_species = {tid: evidence for tid, evidence in self.pet_species.items() if tid in self.pet_tracker.tracks}
        self.frame_targets = []
        for det in detections:
            kind = "PERSON" if det["cls"] == PERSON else "PET"
            if self.frame_capabilities[kind] != "complete":
                continue
            old = legacy.get(id(det))
            event = event_by_track.get((kind, f"t{old.tid}")) if old else None
            track = pet_tracks.get(id(det)) if kind == "PET" else old
            confirmed = track is not None and track.hits >= 2
            target = {
                "capability": kind,
                "confidence": float(det["score"]),
                "bbox": _preview_box(det["bbox"], w, h),
            }
            if confirmed:
                target["track_id"] = f"p{track.tid}" if kind == "PET" else f"t{track.tid}"
            if event is not None:
                target["event_id"] = event["event_id"]
                if kind == "PERSON":
                    target["attributes"] = {k: event["payload"][k] for k in ("moved", "is_child")}
            if kind == "PET":
                raw = "cat" if det["cls"] == CAT else "dog"
                target["raw_species"] = raw
                if track is not None:
                    target.update(self._observe_species(track.tid, raw, int(now * 1000)))
            self.frame_targets.append(target)

    def _observe_species(self, tid: int, raw: str, now_ms: int) -> dict:
        stable, confirmed_at, pending, hits = self.pet_species.get(tid, ("", 0, "", 0))
        hits = hits + 1 if raw == pending else 1
        if raw != stable and hits >= 3:
            stable, confirmed_at = raw, now_ms
        self.pet_species[tid] = (stable, confirmed_at, raw, hits)
        return {"stable_species": stable, "species_confirmed_at_ms": confirmed_at}

    def _match_kpts(self, bbox: List[float], pose_dets: List[dict]) -> Optional[list]:
        best_iou = 0.25
        best_kpts = None
        for pd in pose_dets:
            iou = SimpleTracker._iou(bbox, pd["bbox"])
            if iou > best_iou:
                best_iou = iou
                best_kpts = pd.get("kpts")
        return best_kpts

    def _make_event(
        self,
        session_id: str,
        stream_id: str,
        det_type: str,
        confidence: float,
        bbox: dict,
        track_id: str,
        pts_ms: int,
        wall_time_ms: int,
        calibration_version: int,
        payload: Dict,
    ) -> dict:
        import uuid

        return {
            "event_id": f"de_{uuid.uuid4().hex[:16]}",
            "session_id": session_id,
            "stream_id": stream_id,
            "type": det_type,
            "confidence": float(confidence),
            "bbox": bbox,
            "track_id": track_id,
            "pts": {"value": int(pts_ms), "timebase": "1/1000"},
            "wall_time_ms": int(wall_time_ms),
            "calibration_version": int(calibration_version),
            "model_version": self.model_version,
            "payload": payload,
        }
