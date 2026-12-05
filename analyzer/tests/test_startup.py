import io
import logging
import os
from pathlib import Path
import subprocess
import sys
from unittest.mock import Mock

import pytest
import redis

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

from analyzer.config import AnalyzerConfig, ConfigurationError
from analyzer.startup import check_redis, load_startup_config, run_check, safe_value


@pytest.fixture
def startup_logger():
    output = io.StringIO()
    logger = logging.getLogger("analyzer.startup.test")
    handler = logging.StreamHandler(output)
    logger.addHandler(handler)
    logger.setLevel(logging.INFO)
    try:
        yield logger, output
    finally:
        logger.removeHandler(handler)


def clear_config(monkeypatch):
    for key in list(os.environ):
        if key.startswith("ANALYZER_") or key in {"BFF_SESSION_SECRET", "BFF_EMBEDDED_REDIS", "ORT_THREADS", "FIRE_MODEL", "AUDIO_MODEL", "AUDIO_CLASS_MAP", "FALL_GCN_MODEL"}:
            monkeypatch.delenv(key)


def test_configuration_reads_current_environment_for_each_instance(monkeypatch):
    clear_config(monkeypatch)
    first = AnalyzerConfig()
    monkeypatch.setenv("ANALYZER_REDIS_ADDR", "cache.local:6380")
    monkeypatch.setenv("ANALYZER_REDIS_PASSWORD", "test-private-password")
    monkeypatch.setenv("ANALYZER_REDIS_DB", "4")
    second = AnalyzerConfig()
    assert first.redis_addr == "127.0.0.1:6379"
    assert (second.redis_addr, second.redis_db) == ("cache.local:6380", 4)
    assert "test-private-password" not in repr(second)
    monkeypatch.setenv("ANALYZER_REDIS_DB", "invalid-private-value")
    with pytest.raises(ConfigurationError, match="ANALYZER_REDIS_DB must be an integer") as error:
        AnalyzerConfig()
    assert "invalid-private-value" not in str(error.value)


def test_service_logs_effective_defaults_and_derived_tokens(monkeypatch, startup_logger):
    clear_config(monkeypatch)
    logger, output = startup_logger
    monkeypatch.setenv("BFF_SESSION_SECRET", "test-private-shared-signing-secret")
    monkeypatch.setenv("ANALYZER_REDIS_PASSWORD", "test-private-cache-password")
    monkeypatch.setenv("ANALYZER_HTTP_ADDR", ":18092")
    monkeypatch.setenv("UNRELATED_API_SECRET", "test-private-unrelated-secret")
    cfg = load_startup_config(logger)
    assert cfg is not None
    text = output.getvalue()
    assert "startup pid=" in text and "runtime=Python/" in text and "cwd=" in text
    assert 'ANALYZER_HTTP_ADDR="0.0.0.0:18092" source=environment' in text
    assert 'ANALYZER_REDIS_DB="0" source=default' in text
    assert 'ANALYZER_SERVICE_TOKEN="***" source=derived via=BFF_SESSION_SECRET' in text
    assert 'ANALYZER_REDIS_PASSWORD="***" source=environment' in text
    assert "configuration check OK" in text
    for secret in ("test-private-shared-signing-secret", "test-private-cache-password", "test-private-unrelated-secret", cfg.service_token, cfg.model_token):
        assert secret not in text


@pytest.mark.parametrize("value", [
    "https://test-private-user:test-private%40password@models.local/private-path?token=private-query#private-fragment",
    "https://test-private-user:'test-private password'@models.local/private-path",
    "https:/test-private-user:test-private-password@models.local/private-path",
])
def test_config_url_credentials_fail_closed(value):
    shown = safe_value("ANALYZER_MODEL_DIR", value)
    for secret in ("test-private-user", "test-private%40password", "test-private-password", "test-private password", "private-path", "private-query", "private-fragment"):
        assert secret not in shown


def test_invalid_configuration_still_logs_safely_before_initialization(monkeypatch, startup_logger):
    clear_config(monkeypatch)
    logger, output = startup_logger
    monkeypatch.setenv("ANALYZER_REDIS_DB", "not-an-integer")
    monkeypatch.setenv("ANALYZER_REDIS_PASSWORD", "test-private-cache-password")
    assert load_startup_config(logger) is None
    assert "startup pid=" in output.getvalue()
    assert "ANALYZER_REDIS_DB must be an integer" in output.getvalue()
    assert "not-an-integer" not in output.getvalue()
    assert "test-private-cache-password" not in output.getvalue()


@pytest.mark.parametrize("exception,reason", [
    (redis.exceptions.AuthenticationError("test-private-password @private-host"), "authentication failed"),
    (redis.exceptions.TimeoutError("test-private-password @private-host"), "timeout"),
    (redis.exceptions.ConnectionError("Connection refused with test-private-password @private-host"), "connection refused"),
])
def test_redis_failures_report_safe_category_and_timing(exception, reason, startup_logger):
    logger, output = startup_logger
    client = Mock()
    client.ping.side_effect = exception
    assert not check_redis(AnalyzerConfig(redis_addr="cache.local:6380", redis_db=3), logger, client)
    text = output.getvalue()
    assert 'endpoint="cache.local:6380" db=3 elapsed=' in text
    assert reason in text
    assert "test-private-password" not in text and "private-host" not in text


def test_redis_success_logs_effective_endpoint(startup_logger):
    logger, output = startup_logger
    assert check_redis(AnalyzerConfig(redis_addr="cache.local:6380", redis_db=3), logger, Mock())
    assert 'Redis startup check OK endpoint="cache.local:6380" db=3 elapsed=' in output.getvalue()


def test_check_returns_failure_without_starting_service(monkeypatch, startup_logger):
    clear_config(monkeypatch)
    logger, output = startup_logger
    monkeypatch.setattr("analyzer.startup.check_dependencies", lambda _logger: True)
    monkeypatch.setattr("analyzer.startup.check_redis", lambda _cfg, _logger: False)
    assert run_check(AnalyzerConfig(), logger) == 1


def test_cli_check_is_service_owned_and_has_no_runtime_initialization(tmp_path):
    env = {key: value for key, value in os.environ.items() if not key.startswith("ANALYZER_") and key not in {"BFF_SESSION_SECRET", "ORT_THREADS"}}
    env.update({"PYTHONPATH": str(Path(__file__).resolve().parent.parent),
                "ANALYZER_MODEL_DIR": str(tmp_path / "uncreated-models"), "BFF_EMBEDDED_REDIS": "true",
                "ANALYZER_REDIS_PASSWORD": "test-private-password", "BFF_SESSION_SECRET": "test-private-shared-secret"})
    result = subprocess.run([sys.executable, "-m", "analyzer.server", "--check"], env=env,
                            capture_output=True, text=True, timeout=20)
    text = result.stdout + result.stderr
    assert result.returncode == 0, text
    assert "startup pid=" in text
    assert "ANALYZER_REDIS_PASSWORD=\"***\" source=environment" in text
    assert "Python dependency check OK" in text
    assert "Redis startup check DEFERRED" in text
    assert "gRPC listening" not in text and "HTTP health" not in text
    assert "test-private-password" not in text and "test-private-shared-secret" not in text
    assert not (tmp_path / "uncreated-models").exists()


def test_normal_cli_startup_logs_invalid_config_without_launcher_or_raw_values():
    env = dict(os.environ, PYTHONPATH=str(Path(__file__).resolve().parent.parent),
               ANALYZER_REDIS_DB="private-invalid-integer", ANALYZER_REDIS_PASSWORD="test-private-cache-password")
    result = subprocess.run([sys.executable, "-m", "analyzer.server"], env=env,
                            capture_output=True, text=True, timeout=10)
    text = result.stdout + result.stderr
    assert result.returncode == 1
    assert "startup pid=" in text
    assert 'ANALYZER_REDIS_PASSWORD="***" source=environment' in text
    assert "configuration FAILED: ANALYZER_REDIS_DB must be an integer" in text
    assert "Traceback" not in text
    assert "private-invalid-integer" not in text and "test-private-cache-password" not in text


@pytest.mark.parametrize("endpoint", [
    "cache:6379?password=test-private-token",
    "cache:6379#test-private-token",
    "test-private-user:test-private-token@cache:6379",
    "test-private-user:test-private-token%40cache:6379",
    "cache:6379%3fpassword%3dtest-private-token",
    "cache:6379%23test-private-token",
    "cache:6379 password='test-private-token'",
    "cache:6379'test-private-token'",
])
def test_invalid_endpoint_is_masked_in_normal_service_startup(endpoint):
    assert safe_value("ANALYZER_REDIS_ADDR", endpoint) == "<redacted invalid endpoint>"
    env = dict(os.environ, PYTHONPATH=str(Path(__file__).resolve().parent.parent),
               ANALYZER_REDIS_ADDR=endpoint, ANALYZER_REDIS_DB="0", ANALYZER_TARGET_FPS="5", ORT_THREADS="2")
    result = subprocess.run([sys.executable, "-m", "analyzer.server"], env=env,
                            capture_output=True, text=True, timeout=10)
    text = result.stdout + result.stderr
    assert result.returncode == 1
    assert 'ANALYZER_REDIS_ADDR="<redacted invalid endpoint>" source=environment' in text
    assert "configuration FAILED" in text
    assert "test-private-user" not in text and "test-private-token" not in text
    assert "Traceback" not in text


def test_model_directory_url_cannot_leak_through_derived_model_paths(monkeypatch, startup_logger):
    clear_config(monkeypatch)
    logger, output = startup_logger
    monkeypatch.setenv("ANALYZER_MODEL_DIR", "https://models.example/path?token=test-private-token")
    cfg = load_startup_config(logger)
    assert cfg is not None
    text = output.getvalue()
    assert "ANALYZER_MODEL_DIR=" in text
    for key in ("FIRE_MODEL", "FALL_GCN_MODEL", "AUDIO_MODEL", "AUDIO_CLASS_MAP"):
        assert key + '=\"<redacted credential-like value>\" source=derived' in text
    assert "test-private-token" not in text
