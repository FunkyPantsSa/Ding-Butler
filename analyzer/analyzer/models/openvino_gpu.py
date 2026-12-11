from __future__ import annotations

import logging
import os
import threading
from functools import lru_cache
from pathlib import Path
from typing import NamedTuple
from weakref import WeakValueDictionary


logger = logging.getLogger("analyzer.onnx")


@lru_cache(maxsize=1)
def gpu_core():
    import openvino as ov

    core = ov.Core()
    if not any(device == "GPU" or device.startswith("GPU.") for device in core.available_devices):
        raise RuntimeError("OpenVINO GPU is unavailable; check the Intel OpenCL driver and /dev/dri/renderD*")
    return core


_compiled = WeakValueDictionary()
_compile_lock = threading.Lock()


def compile_model(path: str, input_shape: tuple[int, ...] | None, precision: str):
    core = gpu_core()
    model = core.read_model(path)
    if input_shape is not None:
        model.reshape({model.input(0): list(input_shape)})
    # The Intel driver can spin a host CPU while polling a GPU queue. At
    # camera sampling rates the low throttle keeps that wait less expensive.
    compiled = core.compile_model(model, "GPU", {
        "INFERENCE_PRECISION_HINT": precision,
        "GPU_QUEUE_THROTTLE": "LOW",
    })
    devices = compiled.get_property("EXECUTION_DEVICES")
    if not devices or any(device != "GPU" and not device.startswith("GPU.") for device in devices):
        raise RuntimeError("OpenVINO model execution requires an Intel GPU")
    logger.info("Loaded ONNX model %s with OpenVINO on %s precision=%s", Path(path).name, ", ".join(devices), precision)
    return compiled


class TensorInfo(NamedTuple):
    name: str
    shape: list[int | None]
    type: str


def tensor_info(port) -> TensorInfo:
    return TensorInfo(
        port.get_any_name(),
        [dimension.get_length() if dimension.is_static else None for dimension in port.partial_shape],
        f"tensor({port.element_type.get_type_name().replace('f32', 'float')})",
    )


class OpenVINOSession:
    """Expose the tensor metadata and synchronous inference used by the ONNX detectors."""

    def __init__(self, model_path: str, input_shape: tuple[int, ...] | None = None) -> None:
        path = Path(model_path).resolve()
        info = path.stat()
        precision = os.getenv("ANALYZER_GPU_INFERENCE_PRECISION", "f32")
        if precision not in {"f32", "f16"}:
            raise ValueError("ANALYZER_GPU_INFERENCE_PRECISION must be f32 or f16")
        key = (path, info.st_ino, info.st_mtime_ns, info.st_size, input_shape, precision)
        with _compile_lock:
            self.model = _compiled.get(key)
            if self.model is None:
                self.model = compile_model(str(path), input_shape, precision)
                _compiled[key] = self.model
        # Share compiled weights across streams, keeping each synchronous request independent.
        self.request = self.model.create_infer_request()

    def get_inputs(self) -> list[TensorInfo]:
        return [tensor_info(port) for port in self.model.inputs]

    def get_outputs(self) -> list[TensorInfo]:
        return [tensor_info(port) for port in self.model.outputs]

    def get_providers(self) -> list[str]:
        return ["OpenVINO " + device for device in self.model.get_property("EXECUTION_DEVICES")]

    def run(self, output_names, inputs):
        result = self.request.infer(inputs)
        if output_names is None:
            return list(result.values())
        return [result[name] for name in output_names]
