from __future__ import annotations

import base64
import hmac
import json
import logging
import re
import secrets
import threading
import time
from collections.abc import Callable
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, unquote, urlsplit

from analyzer import patrol
from analyzer.auth import authorized_service
from analyzer.model_manager import DownloadConflict, ModelManager

logger = logging.getLogger("analyzer.http")


def _diagnostic_route(path: str) -> str:
    path = path.split("?", 1)[0].split("#", 1)[0]
    if path in {"/healthz", "/metrics", "/models", "/models/downloads", "/models/devices", "/patrol/compare", "/patrol/review"}:
        return path
    for prefix in ("/snapshot/", "/snapshot-with-boxes/", "/live-detections/", "/event-frame/"):
        if path.startswith(prefix):
            return prefix + "{stream_id}"
    return "<unmatched>"


def start_health_server(
    addr: str,
    status_fn: Callable[[], dict],
    snapshot_fn: Callable[[str], bytes | None] | None = None,
    model_manager: ModelManager | None = None,
    model_token: str = "",
    service_token: str = "",
    live_detections_fn: Callable[..., dict] | None = None,
    snapshot_with_boxes_fn: Callable[[str], tuple[bytes, bytes, int] | None] | None = None,
    event_frame_fn: Callable[[str, str], bytes | None] | None = None,
) -> ThreadingHTTPServer:
    host, port_s = addr.rsplit(":", 1) if ":" in addr else ("127.0.0.1", addr)
    port = int(port_s)

    class Handler(BaseHTTPRequestHandler):
        def handle_one_request(self):
            started = time.monotonic()
            self._request_id = secrets.token_hex(16)
            self._response_status = None
            self._diagnostic_method = "<unknown>"
            self._diagnostic_route = "<unmatched>"
            reason = "none"
            try:
                return super().handle_one_request()
            except Exception as exc:
                reason = type(exc).__name__  # Exception text can contain private URLs.
                raise
            finally:
                status = self._response_status
                if reason != "none" or (status is not None and (status >= 400 or self._diagnostic_method == "POST")):
                    logger.log(
                        logging.ERROR if reason != "none" or status >= 500 else logging.WARNING if status >= 400 else logging.INFO,
                        "request_id=%r method=%r route=%s status=%d elapsed_ms=%.0f reason=%s",
                        self._request_id, self._diagnostic_method, self._diagnostic_route,
                        status if status is not None else 500, (time.monotonic() - started) * 1000, reason,
                    )

        def parse_request(self):
            parsed = super().parse_request()
            if parsed:
                ids = self.headers.get_all("X-Request-ID", [])
                if len(ids) == 1 and re.fullmatch(r"[A-Za-z0-9_.-]{1,128}", ids[0]):
                    self._request_id = ids[0]
                self._diagnostic_method = self.command
                self._diagnostic_route = _diagnostic_route(self.path)
            return parsed

        def send_response(self, code, message=None):
            self._response_status = code
            super().send_response(code, message)
            self.send_header("X-Request-ID", self._request_id)

        def authorize_models(self) -> bool:
            if not model_token:
                self.json_response(503, {"error": "模型管理内部凭据未配置；请让 BFF 与 Analyzer 共享 BFF_SESSION_SECRET，或配置相同的模型管理 token"})
                return False
            if not hmac.compare_digest(self.headers.get("X-Analyzer-Model-Token", "").encode("utf-8"), model_token.encode("utf-8")):
                self.json_response(401, {"error": "模型管理内部鉴权失败，请检查 BFF 与 Analyzer 的 token 配置"})
                return False
            return True

        def json_response(self, status: int, data: dict):
            body = json.dumps(data, ensure_ascii=False).encode("utf-8")
            self.send_response(status)
            self.send_header("Content-Type", "application/json; charset=utf-8")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)

        def jpeg_response(self, jpg: bytes | None):
            if jpg is None:
                self.send_response(404)
                self.end_headers()
                return
            self.send_response(200)
            self.send_header("Content-Type", "image/jpeg")
            self.send_header("Content-Length", str(len(jpg)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(jpg)

        def do_GET(self):
            parsed = urlsplit(self.path)
            if parsed.path == "/models" and model_manager is not None:
                if not self.authorize_models():
                    return
                profiles = parse_qs(parsed.query).get("profile", ["auto"])
                try:
                    if len(profiles) != 1:
                        raise ValueError("仅能选择一个系统预设")
                    self.json_response(200, model_manager.status(profiles[0]))
                except ValueError as exc:
                    self.json_response(400, {"error": str(exc)})
            elif self.path == "/healthz":
                body = json.dumps(status_fn()).encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(body)
            elif parsed.path.startswith("/live-detections/") and live_detections_fn is not None:
                if not authorized_service(self.headers.get_all("Authorization", []), service_token):
                    self.json_response(401, {"error": "service authentication required"})
                    return
                sid = unquote(parsed.path[len("/live-detections/"):])
                query = parse_qs(parsed.query)
                if query.get("image") == ["1"]:
                    data = live_detections_fn(sid, True, query.get("after", [""])[0])
                    jpg = data.pop("jpeg", None)
                    if jpg is not None:
                        data["jpeg"] = base64.b64encode(jpg).decode("ascii")
                else:
                    data = live_detections_fn(sid)
                self.json_response(200, data)
            elif parsed.path.startswith("/event-frame/") and event_frame_fn is not None:
                if not authorized_service(self.headers.get_all("Authorization", []), service_token):
                    self.json_response(401, {"error": "service authentication required"})
                    return
                sid = unquote(parsed.path[len("/event-frame/"):])
                event_id = parse_qs(parsed.query).get("event_id", [""])[0]
                self.jpeg_response(event_frame_fn(sid, event_id) if re.fullmatch(r"de_[a-f0-9]{16}", event_id) else None)
            elif parsed.path.startswith("/snapshot-with-boxes/") and snapshot_with_boxes_fn is not None:
                if not authorized_service(self.headers.get_all("Authorization", []), service_token):
                    self.json_response(401, {"error": "service authentication required"})
                    return
                sid = unquote(parsed.path[len("/snapshot-with-boxes/"):])
                snapshot = snapshot_with_boxes_fn(sid)
                if snapshot is None:
                    self.send_response(404)
                    self.end_headers()
                    return
                jpg, boxed, frame_ms = snapshot
                self.json_response(200, {"jpeg": base64.b64encode(jpg).decode("ascii"),
                                         "annotated_jpeg": base64.b64encode(boxed).decode("ascii"),
                                         "wall_time_ms": frame_ms})
            elif self.path.startswith("/snapshot/") and snapshot_fn is not None:
                if not authorized_service(self.headers.get_all("Authorization", []), service_token):
                    self.json_response(401, {"error": "service authentication required"})
                    return
                sid = self.path[len("/snapshot/"):].split("?")[0]
                self.jpeg_response(snapshot_fn(sid))
            elif self.path == "/metrics":
                st = status_fn()
                lines = [
                    f'analyzer_sessions_active {len(st.get("sessions", {}))}',
                    f'analyzer_degraded {1 if st.get("degraded") else 0}',
                ]
                for sid, info in st.get("sessions", {}).items():
                    lines.append(f'decode_fps{{stream_id="{sid}"}} {info.get("decode_fps", 0)}')
                    lines.append(f'infer_latency_ms{{detector="pipeline",stream_id="{sid}"}} {info.get("infer_latency_ms", 0)}')
                    lines.append(f'queue_depth{{service="analyzer",stream_id="{sid}"}} {info.get("queue_depth", 0)}')
                self.send_response(200)
                self.send_header("Content-Type", "text/plain; version=0.0.4")
                self.end_headers()
                self.wfile.write(("\n".join(lines) + "\n").encode("utf-8"))
            else:
                self.send_response(404)
                self.end_headers()

        def do_POST(self):
            route = urlsplit(self.path).path
            if route in {"/patrol/compare", "/patrol/review"}:
                if not authorized_service(self.headers.get_all("Authorization", []), service_token):
                    self.json_response(401, {"reason": "unauthorized"})
                    return
                try:
                    length = int(self.headers.get("Content-Length", "0"))
                    if not 0 < length <= 34 * 1024 * 1024:
                        self.json_response(413, {"reason": "invalid_request_size"})
                        return
                    body = json.loads(self.rfile.read(length))
                except (ValueError, UnicodeDecodeError):
                    self.json_response(400, {"reason": "invalid_request"})
                    return
                status, result = patrol.handle(body, route == "/patrol/review")
                self.json_response(status, result)
                return
            if route not in {"/models/downloads", "/models/devices"} or model_manager is None:
                self.json_response(404, {"error": "not found"})
                return
            if not self.authorize_models():
                return
            try:
                length = int(self.headers.get("Content-Length", "0"))
                if length <= 0 or length > 16384:
                    self.json_response(413 if length > 16384 else 400, {"error": "模型配置请求必须是小于 16 KiB 的 JSON 对象"})
                    return
                data = json.loads(self.rfile.read(length))
                result = model_manager.save_devices(data) if route == "/models/devices" else model_manager.submit(data)
            except DownloadConflict as exc:
                self.json_response(409, {"error": str(exc)})
            except (ValueError, UnicodeDecodeError) as exc:
                self.json_response(400, {"error": str(exc)})
            except OSError:
                logger.exception("Could not save model device settings")
                self.json_response(500, {"error": "保存推理设备设置失败，请检查模型目录权限"})
            else:
                self.json_response(200 if route == "/models/devices" else 202, result)

        def log_message(self, format, *args):
            return

    srv = ThreadingHTTPServer((host or "127.0.0.1", port), Handler)
    t = threading.Thread(target=srv.serve_forever, daemon=True, name="analyzer-health")
    t.start()
    return srv
