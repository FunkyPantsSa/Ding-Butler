from __future__ import annotations

import json
import logging
import queue
from typing import Dict, List, Optional

import redis

from analyzer.runtime_log import FailureLog
from analyzer.startup import failure_reason

logger = logging.getLogger("analyzer.publisher")


class EventPublisher:
    """Publishes DetectionEvent dicts to Redis Stream detection.events and renews stream leases."""

    def __init__(self, host: str, port: int, instance_id: str, password: str = "", db: int = 0) -> None:
        self.instance_id = instance_id
        self.client = redis.Redis(
            host=host,
            port=port,
            password=password or None,
            db=db,
            decode_responses=True,
            protocol=2,  # The BFF's embedded Redis implements RESP2.
            socket_connect_timeout=3,
            socket_timeout=3,
        )
        self.subscribers: List[queue.Queue] = []
        self._failures = FailureLog(logger)

    def ping(self) -> bool:
        try:
            return bool(self.client.ping())
        except Exception:
            return False

    def publish_detection(self, evt: dict, trace_id: str = "") -> Optional[str]:
        return self._publish(evt, trace_id, broadcast=True)

    def publish_frame(self, frame: dict) -> str | None:
        return self._publish(frame, "", broadcast=False)

    def _publish(self, evt: dict, trace_id: str, broadcast: bool) -> str | None:
        data = json.dumps(evt, ensure_ascii=False)
        fields: Dict[str, str] = {"data": data}
        if trace_id:
            fields["trace_id"] = trace_id
        # Broadcast to local gRPC stream listeners (if any)
        for q in list(self.subscribers) if broadcast else ():
            try:
                q.put_nowait(evt)
            except queue.Full:
                try:
                    q.get_nowait()
                    q.put_nowait(evt)
                except Exception:
                    pass
        try:
            msg_id = self.client.xadd("detection.events", fields, maxlen=100000, approximate=True)
            self._failures.recovered("redis_publish")
            return str(msg_id)
        except Exception as exc:
            self._failures.failed("redis_publish", failure_reason(exc),
                                  f"stream_id={evt.get('stream_id')!r} session_id={evt.get('session_id')!r}")
            return None

    def renew_lease(self, stream_id: str, session_id: str, ttl_sec: int = 30) -> None:
        try:
            self.client.set(f"stream:lease:{stream_id}", self.instance_id, ex=ttl_sec)
            self.client.set(f"stream:session:{stream_id}", session_id, ex=ttl_sec * 2)
            self._failures.recovered("redis_lease_renew")
        except Exception as exc:
            self._failures.failed("redis_lease_renew", failure_reason(exc),
                                  f"stream_id={stream_id!r} session_id={session_id!r}")

    def release_lease(self, stream_id: str) -> None:
        try:
            self.client.delete(f"stream:lease:{stream_id}")
            self._failures.recovered("redis_lease_release")
        except Exception as exc:
            self._failures.failed("redis_lease_release", failure_reason(exc), f"stream_id={stream_id!r}")

    def subscribe(self) -> queue.Queue:
        q: queue.Queue = queue.Queue(maxsize=256)
        self.subscribers.append(q)
        return q

    def unsubscribe(self, q: queue.Queue) -> None:
        if q in self.subscribers:
            self.subscribers.remove(q)
