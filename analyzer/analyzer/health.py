from __future__ import annotations

import hmac
import json
import threading
from collections.abc import Callable
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

from analyzer.model_manager import DownloadConflict, ModelManager


def start_health_server(
    addr: str,
    status_fn: Callable[[], dict],
    snapshot_fn: Callable[[str], bytes | None] | None = None,
    model_manager: ModelManager | None = None,
    model_token: str = "",
) -> ThreadingHTTPServer:
    host, port_s = addr.rsplit(":", 1) if ":" in addr else ("0.0.0.0", addr)
    port = int(port_s)

    class Handler(BaseHTTPRequestHandler):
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
            elif self.path.startswith("/snapshot/") and snapshot_fn is not None:
                sid = self.path[len("/snapshot/"):].split("?")[0]
                jpg = snapshot_fn(sid)
                if jpg:
                    self.send_response(200)
                    self.send_header("Content-Type", "image/jpeg")
                    self.send_header("Content-Length", str(len(jpg)))
                    self.end_headers()
                    self.wfile.write(jpg)
                else:
                    self.send_response(404)
                    self.end_headers()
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
            if urlsplit(self.path).path != "/models/downloads" or model_manager is None:
                self.json_response(404, {"error": "not found"})
                return
            if not self.authorize_models():
                return
            try:
                length = int(self.headers.get("Content-Length", "0"))
                if length <= 0 or length > 16384:
                    self.json_response(413 if length > 16384 else 400, {"error": "下载请求必须是小于 16 KiB 的 JSON 对象"})
                    return
                data = json.loads(self.rfile.read(length))
                result = model_manager.submit(data)
            except DownloadConflict as exc:
                self.json_response(409, {"error": str(exc)})
            except (ValueError, UnicodeDecodeError) as exc:
                self.json_response(400, {"error": str(exc)})
            else:
                self.json_response(202, result)

        def log_message(self, format, *args):
            return

    srv = ThreadingHTTPServer((host or "0.0.0.0", port), Handler)
    t = threading.Thread(target=srv.serve_forever, daemon=True, name="analyzer-health")
    t.start()
    return srv
