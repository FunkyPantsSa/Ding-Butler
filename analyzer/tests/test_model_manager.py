import hashlib
import json
import os
import sys
import threading
import time
from dataclasses import replace
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import pytest
import requests

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from analyzer.config import AnalyzerConfig
from analyzer.health import start_health_server

from analyzer import model_manager as mm

DATA = b"fixture ONNX bytes, verified separately with the real pinned models"


@pytest.fixture
def manager(tmp_path, monkeypatch):
    artifact = replace(mm.DETECTION, size=len(DATA), sha256=hashlib.sha256(DATA).hexdigest())
    monkeypatch.setattr(mm, "DETECTION", artifact)
    manager = mm.ModelManager(str(tmp_path), system="Linux", machine="x86_64", validator=lambda *_: None)
    yield manager
    manager.close()


def transport(monkeypatch, data=DATA, entered=None, release=None, fail=None):
    class Response:
        def __enter__(self):
            return self

        def __exit__(self, *_):
            pass

        def raise_for_status(self):
            if fail:
                raise fail

        def iter_content(self, chunk_size):
            yield data[:5]
            if entered is not None:
                entered.set()
            if release is not None:
                assert release.wait(4), "test did not release the download worker"
            yield data[5:]

    class Client:
        def __enter__(self):
            return self

        def __exit__(self, *_):
            pass

        def get(self, url, **kwargs):
            assert url.startswith("https://huggingface.co/")
            assert kwargs["stream"] is True
            return Response()

    monkeypatch.setattr(mm.requests, "Session", Client)


def finished(manager, job_id):
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        job = next(item for item in manager.status()["jobs"] if item["id"] == job_id)
        if job["status"] not in mm.ACTIVE_STATES:
            return job
        time.sleep(0.01)
    raise AssertionError("download did not finish")


def submit_person(manager, **kwargs):
    return manager.submit({"model_ids": ["person_pet"], **kwargs})["jobs"][0]["id"]


@pytest.mark.parametrize("system,profile,variant", [
    ("Darwin", "macos", "fp32"), ("Linux", "linux", "uint8"),
    ("Windows", "windows", "uint8"), ("Unknown", "fp32", "fp32"),
])
def test_auto_uses_analyzer_system_and_fp32_override(tmp_path, system, profile, variant):
    manager = mm.ModelManager(str(tmp_path), system=system, machine="arm64")
    catalog = manager.status()
    assert catalog["environment"]["system"] == system
    assert catalog["environment"]["architecture"] == "arm64"
    assert catalog["selected_profile"] == profile
    assert next(m for m in catalog["models"] if m["id"] == "pose")["variant"] == variant
    assert next(m for m in manager.status("fp32")["models"] if m["id"] == "pose")["variant"] == "fp32"


@pytest.mark.parametrize("payload", [
    None, [], {"model_ids": []}, {"model_ids": "person_pet"},
    {"model_ids": ["../escape"]}, {"model_ids": ["audio"]},
    {"model_ids": ["person_pet", "person_pet"]}, {"model_ids": [None]},
    {"model_ids": ["person_pet"], "force": "true"},
    {"model_ids": ["person_pet"], "profile": []},
    {"model_ids": ["person_pet"], "profile": "unknown"},
    {"model_ids": ["person_pet"], "url": "http://localhost/private"},
    {"model_ids": ["person_pet", "pose", "audio"]},
])
def test_invalid_requests_do_not_queue_partial_work(manager, payload):
    with pytest.raises(ValueError):
        manager.submit(payload)
    assert manager.status()["jobs"] == []


def test_download_persists_checked_weight_and_variant(manager, monkeypatch):
    transport(monkeypatch)
    checked = []
    manager.validator = lambda path, mid: checked.append((path.read_bytes(), mid))
    job = finished(manager, submit_person(manager))
    assert job["status"] == "completed"
    assert job["downloaded_bytes"] == job["total_bytes"] == len(DATA)
    assert checked == [(DATA, "person_pet")]
    assert (manager.root / "yolov8n.onnx").read_bytes() == DATA
    fresh = mm.ModelManager(str(manager.root), system="Linux")
    installed = fresh.status()["models"][0]
    assert installed["installed"] and installed["installed_variant"] == "fp32"
    assert not list(manager.root.glob("*.part"))


def test_existing_local_weights_are_skipped_unless_explicitly_replaced(manager, monkeypatch):
    target = manager.root / "yolov8n.onnx"
    target.write_bytes(b"existing local model")
    transport(monkeypatch)
    response = manager.submit({"model_ids": ["person_pet"]})
    assert response == {"jobs": [], "skipped": ["person_pet"]}
    assert target.read_bytes() == b"existing local model"
    assert finished(manager, submit_person(manager, force=True))["status"] == "completed"
    assert target.read_bytes() == DATA


@pytest.mark.parametrize("bad_data", [DATA[:-1], DATA + b"extra", b"x" * len(DATA)])
def test_integrity_failure_preserves_existing_weight_and_cleans_partial(manager, monkeypatch, bad_data):
    target = manager.root / "yolov8n.onnx"
    target.write_bytes(b"keep me")
    transport(monkeypatch, data=bad_data)
    job = finished(manager, submit_person(manager, force=True))
    assert job["status"] == "failed"
    assert target.read_bytes() == b"keep me"
    assert not list(manager.root.glob("*.part"))
    assert not (manager.root / ".downloads" / "person_pet.json").exists()


def test_incompatible_onnx_does_not_replace_and_retry_succeeds(manager, monkeypatch):
    transport(monkeypatch)
    def incompatible(*_):
        raise mm.DownloadError("fixture incompatible")
    manager.validator = incompatible
    assert finished(manager, submit_person(manager))["status"] == "failed"
    assert not (manager.root / "yolov8n.onnx").exists()
    manager.validator = lambda *_: None
    assert finished(manager, submit_person(manager))["status"] == "completed"


def test_network_error_does_not_expose_cdn_tokens(manager, monkeypatch):
    transport(monkeypatch, fail=requests.HTTPError("https://cdn.example/model?secret=must-not-leak"))
    job = finished(manager, submit_person(manager))
    assert job["status"] == "failed"
    assert "must-not-leak" not in job["error"]
    assert not (manager.root / "yolov8n.onnx").exists()


def test_readonly_directory_is_reported_as_failed(manager, monkeypatch):
    original = Path.mkdir
    def readonly(path, *args, **kwargs):
        if path == manager.root:
            raise PermissionError("read-only model directory")
        return original(path, *args, **kwargs)
    monkeypatch.setattr(Path, "mkdir", readonly)
    job = finished(manager, submit_person(manager))
    assert job["status"] == "failed" and "read-only" in job["error"]


def test_inflight_progress_and_duplicate_model_rejected_across_profiles(manager, monkeypatch):
    entered, release = threading.Event(), threading.Event()
    transport(monkeypatch, entered=entered, release=release)
    try:
        job_id = submit_person(manager, profile="macos")
        assert entered.wait(2)
        job = manager.status()["jobs"][0]
        assert job["status"] == "downloading" and job["downloaded_bytes"] == 5
        with pytest.raises(mm.DownloadConflict):
            submit_person(manager, profile="windows", force=True)
        release.set()
        assert finished(manager, job_id)["status"] == "completed"
    finally:
        release.set()


def test_concurrent_local_install_is_not_overwritten_without_confirmation(manager, monkeypatch):
    entered, release = threading.Event(), threading.Event()
    transport(monkeypatch, entered=entered, release=release)
    try:
        job_id = submit_person(manager)
        assert entered.wait(2)
        (manager.root / "yolov8n.onnx").write_bytes(b"new local install")
        release.set()
        assert finished(manager, job_id)["status"] == "failed"
        assert (manager.root / "yolov8n.onnx").read_bytes() == b"new local install"
    finally:
        release.set()


def test_local_edit_invalidates_managed_variant_receipt(manager, monkeypatch):
    transport(monkeypatch)
    assert finished(manager, submit_person(manager))["status"] == "completed"
    target = manager.root / "yolov8n.onnx"
    modified = target.stat().st_mtime_ns + 1000000000
    target.write_bytes(b"x" * len(DATA))
    os.utime(target, ns=(modified, modified))
    assert manager.status()["models"][0]["installed_variant"] == "local"


def test_manual_audio_requires_class_map_and_honors_path_overrides(manager, monkeypatch, tmp_path):
    audio = tmp_path / "custom-audio.onnx"
    classes = tmp_path / "custom-classes.csv"
    monkeypatch.setenv("AUDIO_MODEL", str(audio))
    monkeypatch.setenv("AUDIO_CLASS_MAP", str(classes))
    audio.write_bytes(b"audio model")
    assert not next(m for m in manager.status()["models"] if m["id"] == "audio")["installed"]
    classes.write_text("index,mid,display_name\n")
    model = next(m for m in manager.status()["models"] if m["id"] == "audio")
    assert model["installed"] and not model["downloadable"]


def request(base, path, payload=None, raw=None, token="test-model-token"):
    data = json.dumps(payload).encode() if payload is not None else raw
    req = Request(base + path, data=data, headers={"Content-Type": "application/json", "X-Analyzer-Model-Token": token})
    try:
        response = urlopen(req, timeout=3)
    except HTTPError as exc:
        response = exc
    with response:
        return response.code, json.load(response)


def test_http_catalog_download_conflict_and_request_validation(manager, monkeypatch):
    entered, release = threading.Event(), threading.Event()
    transport(monkeypatch, entered=entered, release=release)
    server = start_health_server("127.0.0.1:0", lambda: {"status": "ok"}, model_manager=manager, model_token="test-model-token")
    base = "http://127.0.0.1:" + str(server.server_address[1])
    try:
        assert request(base, "/healthz") == (200, {"status": "ok"})
        assert request(base, "/models", token="")[0] == 401
        assert request(base, "/models/downloads", {"model_ids": ["person_pet"]}, token="test-wrong-token")[0] == 401
        code, catalog = request(base, "/models?profile=macos")
        assert code == 200 and catalog["selected_profile"] == "macos"
        assert request(base, "/models?profile=unknown")[0] == 400
        assert request(base, "/models?profile=macos&profile=linux")[0] == 400
        for raw in [b"null", b"[]", b"invalid", b'{"model_ids":["person_pet"],"profile":[]}', b"x" * 16385]:
            assert request(base, "/models/downloads", raw=raw)[0] in (400, 413)
        code, result = request(base, "/models/downloads", {"model_ids": ["person_pet"]})
        assert code == 202 and result["jobs"]
        assert entered.wait(2)
        assert request(base, "/models/downloads", {"model_ids": ["person_pet"]})[0] == 409
        release.set()
        assert finished(manager, result["jobs"][0]["id"])["status"] == "completed"
        assert request(base, "/models/downloads", {"model_ids": ["person_pet"]})[1]["skipped"] == ["person_pet"]
    finally:
        release.set()
        server.shutdown()
        server.server_close()


def test_model_endpoints_fail_closed_without_internal_token(manager):
    server = start_health_server("127.0.0.1:0", lambda: {"status": "ok"}, model_manager=manager)
    base = "http://127.0.0.1:" + str(server.server_address[1])
    try:
        assert request(base, "/models")[0] == 503
        assert request(base, "/models/downloads", {"model_ids": ["person_pet"]})[0] == 503
        assert request(base, "/models/devices", {"default_device": "cpu", "model_devices": {}})[0] == 503
        assert request(base, "/healthz")[0] == 200
        assert manager.status()["jobs"] == []
    finally:
        server.shutdown()
        server.server_close()


def test_device_preferences_are_authenticated_validated_and_restored(manager, monkeypatch):
    monkeypatch.setattr(manager, "gpu_name", lambda: "Intel test GPU")
    settings = {"default_device": "gpu", "model_devices": {"audio": "cpu"}}
    server = start_health_server("127.0.0.1:0", lambda: {}, model_manager=manager, model_token="test-model-token")
    base = "http://127.0.0.1:" + str(server.server_address[1])
    try:
        assert request(base, "/models/devices", settings, token="")[0] == 401
        assert request(base, "/models/devices", settings) == (200, settings)
        assert request(base, "/models")[1]["devices"] == settings
        reloaded = mm.ModelManager(str(manager.root))
        assert reloaded.session_devices() == {
            "person_pet": "gpu", "pose": "gpu", "stgcn": "gpu", "fire_smoke": "gpu", "audio": "cpu",
        }
        monkeypatch.setattr(manager, "gpu_name", lambda: "")
        assert request(base, "/models/devices", settings)[0] == 400
        assert request(base, "/models/devices", {"default_device": "cpu", "model_devices": {"unknown": "gpu"}})[0] == 400
        assert request(base, "/models")[1]["devices"] == settings
    finally:
        server.shutdown()
        server.server_close()


def test_model_token_uses_explicit_value_or_scoped_hmac(monkeypatch):
    import hmac
    monkeypatch.delenv("ANALYZER_MODEL_TOKEN", raising=False)
    monkeypatch.delenv("BFF_SESSION_SECRET", raising=False)
    cfg = AnalyzerConfig()
    assert cfg.model_token == ""
    monkeypatch.setenv("BFF_SESSION_SECRET", "fixture-shared-session-secret")
    assert cfg.model_token == hmac.new(b"fixture-shared-session-secret", b"ding-butler/analyzer-models/v1", hashlib.sha256).hexdigest()
    assert cfg.model_token != "fixture-shared-session-secret"
    monkeypatch.setenv("ANALYZER_MODEL_TOKEN", "explicit-service-token")
    assert cfg.model_token == "explicit-service-token"
