"""Bound repetitive runtime failures and report recovery without exception payloads."""
from __future__ import annotations

import logging
import threading
import time


class FailureLog:
    def __init__(self, logger: logging.Logger, context: str = "", repeat_sec: float = 30.0) -> None:
        self.logger = logger
        self.context = context
        self.repeat_sec = repeat_sec
        self.lock = threading.Lock()
        self.failures: dict[str, dict] = {}

    def failed(self, operation: str, reason: str, context: str = "") -> None:
        # Callers supply a fixed reason or exception class, never exception text,
        # which may include camera URLs, credentials or signed download URLs.
        now = time.monotonic()
        with self.lock:
            state = self.failures.setdefault(operation, {"first": now, "last_log": None, "count": 0})
            state["count"] += 1
            if state["last_log"] is not None and now - state["last_log"] < self.repeat_sec:
                return
            state["last_log"] = now
            self.logger.warning(
                "operation=%s status=failed %s %s reason=%s failures=%d elapsed_ms=%.0f",
                operation, self.context, context, reason, state["count"], (now - state["first"]) * 1000,
            )

    def recovered(self, operation: str, context: str = "") -> None:
        with self.lock:
            state = self.failures.pop(operation, None)
            if state is not None:
                self.logger.info(
                    "operation=%s status=recovered %s %s failures=%d elapsed_ms=%.0f",
                    operation, self.context, context, state["count"],
                    (time.monotonic() - state["first"]) * 1000,
                )
