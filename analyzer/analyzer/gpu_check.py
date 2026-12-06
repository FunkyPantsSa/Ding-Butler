"""Run one inference per installed model on the configured Intel GPU."""
from __future__ import annotations

import logging
from time import monotonic

import numpy as np

from analyzer.config import AnalyzerConfig
from analyzer.model_manager import ModelManager
from analyzer.models.audio import AUDIO_WINDOW_SEC, SR
from analyzer.models.openvino_gpu import OpenVINOSession, gpu_core
from analyzer.models.stgcn import T, V


def main() -> None:
    logging.basicConfig(level=logging.INFO)
    core = gpu_core()
    print(core.get_property("GPU", "FULL_DEVICE_NAME"), flush=True)
    vision_shape = (1, 3, 640, 640)
    model_shapes = {
        "person_pet": vision_shape,
        "pose": vision_shape,
        "fire_smoke": vision_shape,
        "audio": (int(AUDIO_WINDOW_SEC * SR),),
        "stgcn": (1, 3, T, V),
    }
    catalog = ModelManager(AnalyzerConfig().model_dir)
    for model_id, shape in model_shapes.items():
        path, *assets = catalog.model_paths(model_id)
        if not all(file.is_file() for file in (path, *assets)):
            print(f"{model_id}: missing model or companion file", flush=True)
            continue
        session = OpenVINOSession(str(path), shape if model_id == "audio" else None)
        name = session.get_inputs()[0].name
        started = monotonic()
        outputs = session.run(None, {name: np.zeros(shape, np.float32)})
        if not outputs or any(not np.isfinite(output).all() for output in outputs):
            raise RuntimeError(f"{model_id}: invalid inference output")
        elapsed_ms = (monotonic() - started) * 1000
        print(f"{model_id}: GPU inference OK ({elapsed_ms:.0f} ms)", flush=True)


if __name__ == "__main__":
    main()
