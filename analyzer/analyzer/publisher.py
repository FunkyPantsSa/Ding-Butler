from __future__ import annotations

import json
import logging
import queue
from typing import Dict, List, Optional
import redis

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
            socket_timeout=3,
        )
        self.subscribers: List[queue.Queue] = []

    def ping(self) -> bool:
        try:
            return bool(self.client.ping())
        except Exception:
            return False

    def publish_detection(self, evt: dict, trace_id: str = "") -> Optional[str]:
        data = json.dumps(evt, ensure_ascii=False)
        fields: Dict[str, str] = {"data": data}
        if trace_id:
            fields["trace_id"] = trace_id
        # Broadcast to local gRPC stream listeners (if any)
        for q in list(self.subscribers):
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
            return str(msg_id)
        except Exception as exc:
            logger.warning("redis xadd failed: %s", exc)
            return None

    def renew_lease(self, stream_id: str, session_id: str, ttl_sec: int = 30) -> None:
        try:
            self.client.set(f"stream:lease:{stream_id}", self.instance_id, ex=ttl_sec)
            self.client.set(f"stream:session:{stream_id}", session_id, ex=ttl_sec * 2)
        except Exception as exc:
            logger.debug("lease renew failed for %s: %s", stream_id, exc)

    def release_lease(self, stream_id: str) -> None:
        try:
            self.client.delete(f"stream:lease:{stream_id}")
        except Exception:
            pass

    def subscribe(self) -> queue.Queue:
        q: queue.Queue = queue.Queue(maxsize=256)
        self.subscribers.append(q)
        return q

    def unsubscribe(self, q: queue.Queue) -> None:
        if q in self.subscribers:
            self.subscribers.remove(q)
