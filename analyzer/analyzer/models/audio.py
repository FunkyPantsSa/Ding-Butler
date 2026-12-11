from __future__ import annotations

import csv
import logging
import os
import shutil
import subprocess
import threading
import time
from typing import Callable, Dict, List, Optional
import numpy as np

from analyzer.confidence import DEFAULT_CONFIDENCE_THRESHOLD, confidence_threshold, meets_confidence
from analyzer.models.onnx_provider import create_inference_session
from analyzer.runtime_log import FailureLog

SR = 16000
AUDIO_WINDOW_SEC = 1.0
logger = logging.getLogger("analyzer.audio")

GROUPS: Dict[str, List[str]] = {
    "AUDIO_ALARM": ["Smoke detector, smoke alarm", "Fire alarm", "Alarm", "Buzzer"],
    "GLASS_BREAK": ["Glass", "Shatter", "Smash, crash", "Breaking"],
    "SCREAM": ["Screaming", "Crying, sobbing", "Groan", "Whimper", "Wail, moan", "Shout", "Yell"],
    "CRY": ["Baby cry, infant cry"],
    "PET_VOCAL": ["Hiss", "Caterwaul", "Howl", "Whimper (dog)", "Growling"],
}
class YamnetOnnx:
    def __init__(self, model_path: str, class_map_path: str, score_th: float = DEFAULT_CONFIDENCE_THRESHOLD, *, device: str = "auto") -> None:
        import onnxruntime as ort

        so = ort.SessionOptions()
        so.intra_op_num_threads = 1
        self.sess = create_inference_session(model_path, so, input_shape=(int(AUDIO_WINDOW_SEC * SR),), device=device)
        self.inp = self.sess.get_inputs()[0].name
        self.score_th = confidence_threshold(score_th)
        with open(class_map_path, encoding="utf-8") as f:
            self.names = [row["display_name"] for row in csv.DictReader(f)]
        idx = {n: i for i, n in enumerate(self.names)}
        self.groups = {g: [idx[n] for n in ns if n in idx] for g, ns in GROUPS.items()}

    @classmethod
    def try_load(cls, model_dir: str, score_th: float = DEFAULT_CONFIDENCE_THRESHOLD, *, device: str = "auto") -> Optional["YamnetOnnx"]:
        mp = os.getenv("AUDIO_MODEL", os.path.join(model_dir, "yamnet.onnx"))
        cp = os.getenv("AUDIO_CLASS_MAP", os.path.join(model_dir, "yamnet_class_map.csv"))
        if not (os.path.exists(mp) and os.path.exists(cp)):
            return None
        return cls(mp, cp, score_th=score_th, device=device)

    def infer(self, wav: np.ndarray) -> List[dict]:
        scores = self.sess.run(None, {self.inp: wav.astype(np.float32)})[0]
        s = scores.max(axis=0) if scores.ndim == 2 else scores
        events = []
        for g, ids in self.groups.items():
            if not ids:
                continue
            sc = float(s[ids].max())
            if meets_confidence(sc, self.score_th):
                events.append({"type": g, "confidence": sc})
        return events


class AudioListener(threading.Thread):
    """Background 16kHz PCM ffmpeg + YAMNet listener; gracefully skips if ffmpeg/model missing."""

    def __init__(self, source: str, model: YamnetOnnx, on_event: Callable[[dict], None], win: float = AUDIO_WINDOW_SEC, hop: float = 0.5) -> None:
        super().__init__(daemon=True, name="analyzer-audio")
        self.source = source
        self.model = model
        self.on_event = on_event
        self.win = win
        self.hop = hop
        self._stop_event = threading.Event()
        self._proc_lock = threading.Lock()
        self.proc = None
        self._last_pcm_at = 0.0
        self._failures = FailureLog(logger, "listener=audio")

    @property
    def source_available(self) -> bool:
        """A loaded listener is ready only while actual decoded PCM is fresh."""
        return (
            self.is_alive()
            and not self._stop_event.is_set()
            and self._last_pcm_at > 0
            and 0 <= time.monotonic() - self._last_pcm_at <= max(3.0, self.hop * 4)
        )

    @classmethod
    def start_if_available(cls, source: str, model: Optional[YamnetOnnx], on_event: Callable[[dict], None]) -> Optional["AudioListener"]:
        if not source or source.startswith("mock://") or model is None or not shutil.which("ffmpeg"):
            return None
        listener = cls(source, model, on_event)
        listener.start()
        return listener

    def stop(self, wait: bool = True) -> None:
        self._stop_event.set()
        self._close_process()
        if wait and self.is_alive() and threading.current_thread() is not self:
            self.join(timeout=2.0)

    def _close_process(self) -> None:
        self._last_pcm_at = 0.0
        with self._proc_lock:
            proc, self.proc = self.proc, None
        if proc is not None:
            try:
                proc.kill()
                proc.wait(timeout=2)
            except Exception:
                pass
            finally:
                if proc.stdout is not None:
                    proc.stdout.close()

    def run(self) -> None:
        hop_bytes = int(self.hop * SR) * 2
        while not self._stop_event.is_set():
            ring = np.zeros(int(self.win * SR), np.float32)
            cmd = ["ffmpeg", "-loglevel", "error"]
            if self.source.startswith("rtsp"):
                cmd += ["-rtsp_transport", "tcp"]
            cmd += ["-i", self.source, "-vn", "-ac", "1", "-ar", str(SR), "-f", "s16le", "-"]
            try:
                with self._proc_lock:
                    if self._stop_event.is_set():
                        break
                    proc = subprocess.Popen(cmd, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)
                    self.proc = proc
                while not self._stop_event.is_set() and proc.stdout is not None:
                    raw = proc.stdout.read(hop_bytes)
                    if not raw or len(raw) < hop_bytes:
                        break
                    # Silence still proves that a real audio track is decoding.
                    self._last_pcm_at = time.monotonic()
                    chunk = np.frombuffer(raw, np.int16).astype(np.float32) / 32768.0
                    ring = np.concatenate([ring[len(chunk):], chunk])
                    level_db = 20 * np.log10(np.sqrt(np.mean(ring ** 2)) + 1e-9)
                    if level_db < -60:
                        self._failures.recovered("decode_inference")
                        continue
                    for ev in self.model.infer(ring):
                        if self._stop_event.is_set():
                            break
                        self.on_event(ev)
                    self._failures.recovered("decode_inference")
            except FileNotFoundError:
                return
            except Exception as exc:
                if not self._stop_event.is_set():
                    self._failures.failed("decode_inference", type(exc).__name__)
            finally:
                self._close_process()
            self._stop_event.wait(2.0)

