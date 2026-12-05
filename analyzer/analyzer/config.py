from __future__ import annotations

import hashlib
import hmac
import os
from dataclasses import dataclass


@dataclass
class AnalyzerConfig:
    grpc_addr: str = os.getenv("ANALYZER_GRPC_ADDR", "0.0.0.0:9092")
    http_addr: str = os.getenv("ANALYZER_HTTP_ADDR", "0.0.0.0:8092")
    redis_addr: str = os.getenv("ANALYZER_REDIS_ADDR", "127.0.0.1:6379")
    redis_password: str = os.getenv("ANALYZER_REDIS_PASSWORD", "")
    redis_db: int = int(os.getenv("ANALYZER_REDIS_DB", "0"))
    model_dir: str = os.getenv("ANALYZER_MODEL_DIR", "./models")
    target_fps: int = int(os.getenv("ANALYZER_TARGET_FPS", "5"))
    instance_id: str = os.getenv("ANALYZER_INSTANCE_ID", "analyzer-1")
    mock_fallback: bool = os.getenv("ANALYZER_MOCK_FALLBACK", "true").lower() in ("1", "true", "yes")
    ort_threads: int = int(os.getenv("ORT_THREADS", "2"))

    def __post_init__(self) -> None:
        if self.grpc_addr.startswith(":"):
            self.grpc_addr = "0.0.0.0" + self.grpc_addr
        if self.http_addr.startswith(":"):
            self.http_addr = "0.0.0.0" + self.http_addr

    @property
    def redis_host(self) -> str:
        if ":" in self.redis_addr:
            return self.redis_addr.rsplit(":", 1)[0]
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
