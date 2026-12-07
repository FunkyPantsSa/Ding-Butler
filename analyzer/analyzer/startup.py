"""Service-owned startup diagnostics; all formatting fails closed for credentials."""
from __future__ import annotations

import importlib
import json
import logging
import os
import platform
import re
import socket
import time
from pathlib import Path
from urllib.parse import parse_qsl, urlencode, urlsplit, urlunsplit

from analyzer.config import AnalyzerConfig, ConfigurationError


CONFIG_FIELDS = (
    ("ANALYZER_GRPC_ADDR", "grpc_addr", "127.0.0.1:9092"),
    ("ANALYZER_HTTP_ADDR", "http_addr", "127.0.0.1:8092"),
    ("ANALYZER_REDIS_ADDR", "redis_addr", "127.0.0.1:6379"),
    ("ANALYZER_REDIS_PASSWORD", "redis_password", ""),
    ("ANALYZER_REDIS_DB", "redis_db", "0"),
    ("ANALYZER_MODEL_DIR", "model_dir", "./models"),
    ("ANALYZER_TARGET_FPS", "target_fps", "5"),
    ("ANALYZER_INSTANCE_ID", "instance_id", "analyzer-1"),
    ("ANALYZER_MOCK_FALLBACK", "mock_fallback", "true"),
    ("ORT_THREADS", "ort_threads", "2"),
)
SECRET_KEYS = {"ANALYZER_REDIS_PASSWORD", "ANALYZER_MODEL_TOKEN", "ANALYZER_SERVICE_TOKEN", "BFF_SESSION_SECRET"}


def safe_url(value: str) -> str:
    try:
        url = urlsplit(value)
        if any(char.isspace() or char in "\"'" for char in url.netloc):
            return "<redacted invalid URL>"
        host = url.hostname or ""
        if ":" in host:
            host = "[" + host + "]"
        if url.port is not None:
            host += ":" + str(url.port)
        if url.username is not None or url.password is not None:
            host = "***:***@" + host
        # Paths and query values may contain signed or opaque tokens.
        path = "/***" if url.path not in {"", "/"} else url.path
        query = urlencode([(key, "***") for key, _ in parse_qsl(url.query, keep_blank_values=True)])
        return urlunsplit((url.scheme, host, path, query, "***" if url.fragment else ""))
    except ValueError:
        return "<redacted invalid URL>"


def safe_value(key: str, value: object) -> str:
    if value is None or value == "":
        return "<empty>"
    if key in SECRET_KEYS:
        return "***"
    if isinstance(value, bool):
        return str(value).lower()
    value = str(value)
    if key.endswith("_ADDR") and "://" not in value:
        # A plain listener/Redis endpoint cannot carry URL userinfo, queries,
        # fragments or escapes. Hide malformed endpoints before validation,
        # including encoded delimiters that a later parser might interpret.
        if any(char in value for char in "@?#%/\"'=;&") or any(char.isspace() for char in value):
            return "<redacted invalid endpoint>"
    if "://" in value:
        return safe_url(value)
    if any(char in value for char in "@?#%") or re.match(r"^[a-zA-Z][a-zA-Z0-9+.-]+:/", value):
        return "<redacted credential-like value>"
    return value


def _log_field(logger: logging.Logger, key: str, value: object, source: str, via: str = "") -> None:
    logger.info("[analyzer] config %s=%s source=%s%s", key,
                json.dumps(safe_value(key, value), ensure_ascii=False), source,
                " via=" + via if via else "")


def log_startup_config(cfg: AnalyzerConfig | None, logger: logging.Logger) -> None:
    """Only service-consumed settings are listed; unrelated process secrets stay private."""
    for key, attribute, default in CONFIG_FIELDS:
        value = getattr(cfg, attribute) if cfg is not None else os.getenv(key, default)
        if cfg is None and attribute in {"redis_db", "target_fps", "ort_threads"}:
            try:
                value = int(value)
            except ValueError:
                value = "<invalid integer>"
        _log_field(logger, key, value, "environment" if key in os.environ else "default")
    model_dir = cfg.model_dir if cfg is not None else os.getenv("ANALYZER_MODEL_DIR", "./models")
    for key, filename in (("FIRE_MODEL", "fire-smoke-yolov8n.onnx"), ("FALL_GCN_MODEL", "fall_stgcn.onnx"),
                          ("AUDIO_MODEL", "yamnet.onnx"), ("AUDIO_CLASS_MAP", "yamnet_class_map.csv")):
        _log_field(logger, key, os.getenv(key, str(Path(model_dir) / filename)),
                   "environment" if key in os.environ else "derived", "ANALYZER_MODEL_DIR" if key not in os.environ else "")
    shared = os.getenv("BFF_SESSION_SECRET", "")
    _log_field(logger, "BFF_SESSION_SECRET", shared, "environment" if "BFF_SESSION_SECRET" in os.environ else "default")
    for key, attribute in (("ANALYZER_MODEL_TOKEN", "model_token"), ("ANALYZER_SERVICE_TOKEN", "service_token")):
        explicit = os.getenv(key, "")
        if key == "ANALYZER_SERVICE_TOKEN":
            explicit = explicit.strip()
        value = getattr(cfg, attribute) if cfg is not None else explicit or shared
        source = "environment" if explicit else "derived" if shared else "default"
        _log_field(logger, key, value, source, "BFF_SESSION_SECRET" if source == "derived" else "")


def load_startup_config(logger: logging.Logger) -> AnalyzerConfig | None:
    try:
        cwd = os.getcwd()
    except OSError:
        cwd = "<unavailable>"
    logger.info("[analyzer] startup pid=%d runtime=Python/%s cwd=%s", os.getpid(), platform.python_version(), json.dumps(cwd))
    try:
        cfg = AnalyzerConfig()
    except ConfigurationError as exc:
        log_startup_config(None, logger)
        logger.error("[analyzer] configuration FAILED: %s", exc)
        return None
    log_startup_config(cfg, logger)
    try:
        if cfg.redis_db < 0:
            raise ConfigurationError("ANALYZER_REDIS_DB must not be negative")
        if cfg.target_fps < 1 or cfg.ort_threads < 1:
            raise ConfigurationError("ANALYZER_TARGET_FPS and ORT_THREADS must be positive")
        if not cfg.redis_addr or any(char in cfg.redis_addr for char in "/@?#%\"'=;& \t\r\n"):
            raise ConfigurationError("ANALYZER_REDIS_ADDR must be host[:port]; credentials belong in ANALYZER_REDIS_PASSWORD")
        try:
            port = cfg.redis_port
        except ValueError:
            raise ConfigurationError("ANALYZER_REDIS_ADDR port must be an integer") from None
        if not 1 <= port <= 65535:
            raise ConfigurationError("ANALYZER_REDIS_ADDR port must be between 1 and 65535")
        for key, address in (("ANALYZER_GRPC_ADDR", cfg.grpc_addr), ("ANALYZER_HTTP_ADDR", cfg.http_addr)):
            if any(char in address for char in "/@?#%\"'=;& \t\r\n"):
                raise ConfigurationError(f"{key} must be a host:port listener address")
            try:
                port = int(address.rsplit(":", 1)[1])
            except (ValueError, IndexError):
                raise ConfigurationError(f"{key} must contain an integer listener port") from None
            if not 0 <= port <= 65535:
                raise ConfigurationError(f"{key} port must be between 0 and 65535")
    except ConfigurationError as exc:
        logger.error("[analyzer] configuration FAILED: %s", exc)
        return None
    logger.info("[analyzer] configuration check OK")
    return cfg


def failure_reason(exc: Exception) -> str:
    """Never include client exception text, which can embed connection credentials."""
    try:
        from redis import exceptions as redis_errors
        if isinstance(exc, redis_errors.AuthenticationError):
            return "authentication failed; check ANALYZER_REDIS_PASSWORD and Redis ACL"
        if isinstance(exc, redis_errors.NoPermissionError):
            return "Redis ACL permission denied"
        if isinstance(exc, redis_errors.TimeoutError):
            return "connection timeout"
    except ImportError:
        pass
    if isinstance(exc, (TimeoutError, socket.timeout)):
        return "connection timeout"
    chain = exc
    for _ in range(5):
        if isinstance(chain, socket.gaierror):
            return "DNS lookup failed"
        if isinstance(chain, ConnectionRefusedError):
            return "connection refused; check Redis listener and port"
        chain = chain.__cause__ or chain.__context__
        if chain is None:
            break
    # Redis may discard the structured socket exception when wrapping it.
    message = str(exc).lower()
    if "connection refused" in message:
        return "connection refused; check Redis listener and port"
    if "name or service not known" in message or "nodename nor servname" in message:
        return "DNS lookup failed"
    if isinstance(exc, ImportError):
        return "required Python dependency is unavailable"
    return "connection failed; check Redis endpoint, routing and server logs"


def check_redis(cfg: AnalyzerConfig, logger: logging.Logger, client=None) -> bool:
    started = time.monotonic()
    owned = client is None
    try:
        if owned:
            import redis
            from redis.backoff import NoBackoff
            from redis.retry import Retry
            client = redis.Redis(host=cfg.redis_host, port=cfg.redis_port, password=cfg.redis_password or None,
                                 db=cfg.redis_db, protocol=2, socket_connect_timeout=5, socket_timeout=5,
                                 retry=Retry(NoBackoff(), 0))
        client.ping()
    except Exception as exc:
        logger.error("[analyzer] Redis startup check FAILED endpoint=%s db=%d elapsed=%.3fs reason=%s",
                     json.dumps(safe_value("ANALYZER_REDIS_ADDR", cfg.redis_addr)), cfg.redis_db,
                     time.monotonic() - started, failure_reason(exc))
        return False
    finally:
        if owned and client is not None:
            client.close()
    logger.info("[analyzer] Redis startup check OK endpoint=%s db=%d elapsed=%.3fs",
                json.dumps(safe_value("ANALYZER_REDIS_ADDR", cfg.redis_addr)), cfg.redis_db, time.monotonic() - started)
    return True


def check_dependencies(logger: logging.Logger) -> bool:
    for name in ("grpc", "redis", "numpy", "cv2", "requests", "analyzer.pb.analyzer.v1.analyzer_pb2_grpc"):
        try:
            importlib.import_module(name)
        except (ImportError, RuntimeError, OSError):
            logger.error("[analyzer] Python dependency check FAILED module=%s; install the analyzer package dependencies", name)
            return False
    logger.info("[analyzer] Python dependency check OK")
    return True


def run_check(cfg: AnalyzerConfig, logger: logging.Logger) -> int:
    if not check_dependencies(logger):
        return 1
    embedded = "BFF_EMBEDDED_REDIS" in os.environ and os.getenv("BFF_EMBEDDED_REDIS") in {"", "1", "true", "TRUE"}
    if embedded:
        _log_field(logger, "BFF_EMBEDDED_REDIS", True, "environment")
        logger.info("[analyzer] Redis startup check DEFERRED: embedded Redis is checked by the analyzer after BFF starts")
        return 0
    return 0 if check_redis(cfg, logger) else 1
