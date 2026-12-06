import sys
from pathlib import Path

import pytest

ANALYZER_PKG_PARENT = str(Path(__file__).resolve().parent.parent)
if ANALYZER_PKG_PARENT not in sys.path:
    sys.path.insert(0, ANALYZER_PKG_PARENT)

from analyzer.models import onnx_provider


def test_macos_prefers_coreml_configured_for_cpu_and_gpu():
    assert onnx_provider.execution_providers(
        system="Darwin",
        available=["CoreMLExecutionProvider", "CPUExecutionProvider"],
        macos_version="14.6.1",
    ) == [
        ("CoreMLExecutionProvider", {"MLComputeUnits": "CPUAndGPU", "ModelFormat": "MLProgram"}),
        "CPUExecutionProvider",
    ]


def test_macos_11_keeps_the_compatible_neural_network_format():
    assert onnx_provider.execution_providers(
        system="Darwin",
        available=["CoreMLExecutionProvider", "CPUExecutionProvider"],
        macos_version="11.7.10",
    ) == [
        ("CoreMLExecutionProvider", {"MLComputeUnits": "CPUAndGPU"}),
        "CPUExecutionProvider",
    ]


def test_non_macos_uses_cpu_even_if_coreml_is_listed():
    assert onnx_provider.execution_providers(
        system="Linux",
        available=["CoreMLExecutionProvider", "CPUExecutionProvider"],
    ) == ["CPUExecutionProvider"]


def test_macos_without_coreml_uses_cpu():
    assert onnx_provider.execution_providers(
        system="Darwin",
        available=["CPUExecutionProvider"],
    ) == ["CPUExecutionProvider"]


def test_coreml_session_initialization_retries_with_cpu(monkeypatch):
    calls = []

    class FakeSession:
        @staticmethod
        def get_providers():
            return ["CPUExecutionProvider"]

    def fake_session(model_path, session_options, providers):
        calls.append(providers)
        if providers[0][0] == "CoreMLExecutionProvider":
            raise RuntimeError("CoreML cannot load this model")
        return FakeSession()

    monkeypatch.setattr(onnx_provider, "execution_providers", lambda: [
        ("CoreMLExecutionProvider", {"MLComputeUnits": "CPUAndGPU"}),
        "CPUExecutionProvider",
    ])
    monkeypatch.setattr(onnx_provider.ort, "InferenceSession", fake_session)

    result = onnx_provider.create_inference_session("model.onnx", "options")

    assert isinstance(result, FakeSession)
    assert calls == [
        [("CoreMLExecutionProvider", {"MLComputeUnits": "CPUAndGPU"}), "CPUExecutionProvider"],
        ["CPUExecutionProvider"],
    ]


def test_openvino_gpu_session_does_not_fall_back_to_onnx_runtime(monkeypatch):
    from analyzer.models import openvino_gpu

    def fail_gpu(path, input_shape):
        assert path == "yamnet.onnx"
        assert input_shape == (16000,)
        raise RuntimeError("GPU unavailable")

    monkeypatch.setenv("ANALYZER_BACKEND", "openvino-gpu")
    monkeypatch.setattr(openvino_gpu, "OpenVINOSession", fail_gpu)
    with pytest.raises(RuntimeError, match="GPU unavailable"):
        onnx_provider.create_inference_session("yamnet.onnx", input_shape=(16000,))
