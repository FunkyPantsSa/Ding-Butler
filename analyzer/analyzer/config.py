from __future__ import annotations

import hashlib
import hmac
import os
from dataclasses import dataclass, field


class ConfigurationError(ValueError):
    """Invalid configuration identified by key, without echoing its value."""


def env_int(name: str, default: str) -> int:
    try:
        return int(os.getenv(name, default))
    except ValueError:
        raise ConfigurationError(f"{name} must be an integer") from None


@dataclass
class AnalyzerConfig:
    grpc_addr: str = field(default_factory=lambda: os.getenv("ANALYZER_GRPC_ADDR", "127.0.0.1:9092"))
    http_addr: str = field(default_factory=lambda: os.getenv("ANALYZER_HTTP_ADDR", "127.0.0.1:8092"))
    redis_addr: str = field(default_factory=lambda: os.getenv("ANALYZER_REDIS_ADDR", "127.0.0.1:6379"))
    redis_password: str = field(default_factory=lambda: os.getenv("ANALYZER_REDIS_PASSWORD", ""), repr=False)
    redis_db: int = field(default_factory=lambda: env_int("ANALYZER_REDIS_DB", "0"))
    model_dir: str = field(default_factory=lambda: os.getenv("ANALYZER_MODEL_DIR", "./models"))
    target_fps: int = field(default_factory=lambda: env_int("ANALYZER_TARGET_FPS", "5"))
    instance_id: str = field(default_factory=lambda: os.getenv("ANALYZER_INSTANCE_ID", "analyzer-1"))
    mock_fallback: bool = field(default_factory=lambda: os.getenv("ANALYZER_MOCK_FALLBACK", "true").lower() in ("1", "true", "yes"))
    ort_threads: int = field(default_factory=lambda: env_int("ORT_THREADS", "2"))

    def __post_init__(self) -> None:
        if self.grpc_addr.startswith(":"):
            self.grpc_addr = "0.0.0.0" + self.grpc_addr
        if self.http_addr.startswith(":"):
            self.http_addr = "0.0.0.0" + self.http_addr

    @property
    def redis_host(self) -> str:
        if ":" in self.redis_addr:
            return self.redis_addr.rsplit(":", 1)[0].strip("[]")
        return self.redis_addr

    @property
    def redis_port(self) -> int:
        if ":" in self.redis_addr:
            return int(self.redis_addr.rsplit(":", 1)[1])
        return 6379

    @property
    def model_token(self) -> str:
        explicit = os.getenv("ANALYZER_MODEL_TOKEN", "")
        if explicit:
            return explicit
        secret = os.getenv("BFF_SESSION_SECRET", "")
        return hmac.new(secret.encode("utf-8"), b"ding-butler/analyzer-models/v1", hashlib.sha256).hexdigest() if secret else ""

    @property
    def service_token(self) -> str:
        explicit = os.getenv("ANALYZER_SERVICE_TOKEN", "").strip()
        if explicit:
            return explicit
        secret = os.getenv("BFF_SESSION_SECRET", "")
        return hmac.new(secret.encode("utf-8"), b"ding-butler/analyzer-service/v1", hashlib.sha256).hexdigest() if secret else ""
