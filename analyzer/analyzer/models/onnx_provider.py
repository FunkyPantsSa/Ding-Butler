from __future__ import annotations

import logging
import os
import platform
from typing import List, Optional, Sequence, Union

import onnxruntime as ort

logger = logging.getLogger("analyzer.onnx")

Provider = Union[str, tuple]


def execution_providers(
    system: Optional[str] = None,
    available: Optional[Sequence[str]] = None,
    macos_version: Optional[str] = None,
) -> List[Provider]:
    """Prefer Apple's CoreML CPU+GPU backend on macOS, with CPU as fallback."""
    system = system or platform.system()
    available = available if available is not None else ort.get_available_providers()

    if system == "Darwin" and "CoreMLExecutionProvider" in available:
        options = {"MLComputeUnits": "CPUAndGPU"}
        version = platform.mac_ver()[0] if macos_version is None else macos_version
        # MLProgram supports the current ONNX operators on macOS 12+, while
        # older Macs can keep using CoreML's NeuralNetwork format.
        if version and int(version.split(".")[0]) >= 12:
            options["ModelFormat"] = "MLProgram"
        return [
            ("CoreMLExecutionProvider", options),
            "CPUExecutionProvider",
        ]
    return ["CPUExecutionProvider"]


def intel_gpu_enabled() -> bool:
    return os.getenv("ANALYZER_BACKEND") == "openvino-gpu"


def create_inference_session(model_path: str, session_options=None, *, input_shape=None, device="auto"):
    """Create an ONNX session using the preferred backend, falling back on init errors."""
    if device == "gpu" or (device == "auto" and intel_gpu_enabled()):
        from analyzer.models.openvino_gpu import OpenVINOSession

        return OpenVINOSession(model_path, input_shape)
    providers = ["CPUExecutionProvider"] if device == "cpu" else execution_providers()
    try:
        session = ort.InferenceSession(model_path, session_options, providers=providers)
    except Exception as exc:
        if providers[0] == "CPUExecutionProvider":
            raise
        logger.warning(
            "CoreML session initialization failed for %s; retrying on CPU: %s",
            model_path,
            exc,
        )
        session = ort.InferenceSession(
            model_path,
            session_options,
            providers=["CPUExecutionProvider"],
        )
    logger.info(
        "Loaded ONNX model %s with execution providers %s",
        os.path.basename(model_path),
        session.get_providers(),
    )
    return session
