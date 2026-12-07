"""Cross-platform local stack runner (media + analyzer + bff + embedded Redis + web SPA)."""
from __future__ import annotations

import os
import pathlib
import argparse
import collections
import json
import re
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request
from typing import Callable, Iterable

ROOT = pathlib.Path(__file__).resolve().parent.parent

# Only documented, non-secret settings may be printed verbatim. Unknown keys
# from a private .env are hidden by default, even if their name looks harmless.
PUBLIC_ENV = set("""
TZ LOG_LEVEL BUTLER_BIND_HOST PYTHONPATH ORT_THREADS
BFF_HTTP_ADDR BFF_DB_DRIVER BFF_DB_PATH BFF_REDIS_ADDR BFF_REDIS_DB
BFF_EMBEDDED_REDIS BFF_MEDIA_GRPC BFF_MEDIA_PUBLIC_BASE BFF_MEDIA_INTERNAL_BASE
BFF_ANALYZER_GRPC BFF_ANALYZER_HTTP BFF_AUTH_OPTIONAL BFF_COOKIE_SECURE BFF_WEB_DIST
MEDIA_GRPC_ADDR MEDIA_HTTP_ADDR MEDIA_DB_DRIVER MEDIA_DB_PATH MEDIA_GO2RTC_BIN
MEDIA_GO2RTC_API MEDIA_INTERNAL_RTSP MEDIA_ADVERTISED_RTSP_BASE MEDIA_WEBRTC_ADDR
MEDIA_RECORD_DIR MEDIA_SNAPSHOT_DIR MEDIA_CLIP_DIR MEDIA_RECORD_SEGMENT_SEC
MEDIA_FFMPEG_BIN MEDIA_RECORD_RETAIN_MIN MEDIA_RECORD_ARCHIVE_RETAIN_DAYS
MEDIA_ONVIF_BASE MEDIA_MI_CREDS_PATH MEDIA_PUBLIC_BASE MEDIA_ANALYZER_HTTP
MEDIA_MOCK_FALLBACK MEDIA_STORAGE MEDIA_S3_ENDPOINT MEDIA_S3_BUCKET MEDIA_S3_REGION
MEDIA_S3_PREFIX MEDIA_S3_SECURE ANALYZER_GRPC_ADDR ANALYZER_HTTP_ADDR
ANALYZER_REDIS_ADDR ANALYZER_REDIS_DB ANALYZER_MODEL_DIR ANALYZER_TARGET_FPS
ANALYZER_INSTANCE_ID ANALYZER_MOCK_FALLBACK ANALYZER_PATROL_MODEL_URL ANALYZER_PATROL_MODEL_ID VITE_API_BASE
""".split())
PRIVATE_NAME = re.compile(r"PASSWORD|PASSWD|SECRET|TOKEN|KEY|CREDENTIAL|ADMIN_USER|USERNAME|USER_ID", re.I)
URL_PATTERN = re.compile(r"[a-zA-Z][a-zA-Z0-9+.-]*://[^\s<>\"']+")


def safe_url(value: str) -> str:
    try:
        url = urllib.parse.urlsplit(value)
        host = url.hostname or ""
        if ":" in host:
            host = f"[{host}]"
        if url.port is not None:
            host += f":{url.port}"
        if url.username is not None or url.password is not None:
            host = "***:***@" + host
        query = urllib.parse.urlencode([
            (key, val if key in {"sslmode", "connect_timeout"} else "***")
            for key, val in urllib.parse.parse_qsl(url.query, keep_blank_values=True)
        ])
        # HTTP/RTSP paths can carry credentials too; a DB name is useful for diagnostics.
        path = url.path if url.scheme in {"postgres", "postgresql"} else ("/***" if url.path not in {"", "/"} else url.path)
        return urllib.parse.urlunsplit((url.scheme, host, path, query, "***" if url.fragment else ""))
    except ValueError:
        return "<redacted invalid URL>"


def safe_value(key: str, value: str) -> str:
    if not value:
        return "<empty>"
    if key.endswith("_DATABASE_URL"):
        if "://" in value:
            return safe_url(value)
        try:
            fields = [item.split("=", 1) for item in shlex.split(value)]
            if not fields or any(len(item) != 2 for item in fields):
                return "<redacted connection string>"
            visible = {"host", "hostaddr", "port", "dbname", "sslmode", "connect_timeout"}
            return " ".join(f"{name}={json.dumps(val if name in visible else '***')}" for name, val in fields)
        except ValueError:
            return "<redacted connection string>"
    if PRIVATE_NAME.search(key) or key not in PUBLIC_ENV:
        return "***"
    return URL_PATTERN.sub(lambda match: safe_url(match.group()), value)


def log_redactor(env: dict[str, str], private_keys: Iterable[str] = ()) -> Callable[[str], str]:
    replacements: dict[str, str] = {}
    for key, value in env.items():
        if not value:
            continue
        if PRIVATE_NAME.search(key) or key.endswith("_DATABASE_URL") or key in private_keys:
            replacements[value] = safe_value(key, value)
        if "://" in value:
            try:
                url = urllib.parse.urlsplit(value)
                for private in (url.username, url.password):
                    if private:
                        replacements[private] = "***"
                        replacements[urllib.parse.unquote(private)] = "***"
                for name, private in urllib.parse.parse_qsl(url.query):
                    if private and name not in {"sslmode", "connect_timeout"}:
                        replacements[private] = "***"
            except ValueError:
                pass
        elif key.endswith("_DATABASE_URL"):
            try:
                for field in shlex.split(value):
                    name, _, private = field.partition("=")
                    if private and name in {"user", "password", "sslpassword"}:
                        replacements[private] = "***"
            except ValueError:
                pass
    ordered = sorted(replacements.items(), key=lambda item: len(item[0]), reverse=True)

    def redact(message: str) -> str:
        for private, replacement in ordered:
            message = message.replace(private, replacement)
        return URL_PATTERN.sub(lambda match: safe_url(match.group()), message)

    return redact


class ShutdownRequested(Exception):
    """Leave startup or monitoring and clean up all managed processes."""


class ProcessSupervisor:
    def __init__(self, redact: Callable[[str], str] | None = None) -> None:
        self.procs: list[subprocess.Popen] = []
        self.details: dict[int, dict] = {}
        self.stopping = False
        self.stop_signal: int | None = None
        self.redact = redact

    def request_stop(self, sig: int | None = None, *_: object) -> None:
        # Do not raise from a signal handler: it could interrupt Popen before
        # registration, or interrupt cleanup when Ctrl+C is pressed again.
        # A plain flag also avoids acquiring a non-reentrant Event lock here.
        self.stopping = True
        self.stop_signal = sig

    def check_stopped(self) -> None:
        if self.stopping:
            raise ShutdownRequested

    def start(self, command: list[str], *, cwd: pathlib.Path, env: dict,
              name: str | None = None, capture_output: bool = False) -> subprocess.Popen:
        self.check_stopped()
        options = {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP} if os.name == "nt" else {"start_new_session": True}
        if capture_output:
            options.update(stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, encoding="utf-8", errors="replace")
        proc = subprocess.Popen(command, cwd=str(cwd), env=env, **options)
        self.procs.append(proc)
        info = {"name": name or pathlib.Path(command[0]).name, "started": time.monotonic(),
                "tail": collections.deque(maxlen=12), "reader": None}
        self.details[proc.pid] = info
        if capture_output:
            redact = self.redact or log_redactor(env)

            def read_output() -> None:
                try:
                    for line in proc.stdout:
                        line = redact(line.rstrip())
                        info["tail"].append(line)
                        print(f"[dev_up:{info['name']}] {line}", flush=True)
                finally:
                    proc.stdout.close()

            info["reader"] = threading.Thread(target=read_output, daemon=True)
            info["reader"].start()
        if name:
            print(f"[dev_up] started {name}: pid={proc.pid} cwd={cwd}", flush=True)
        self.check_stopped()
        return proc

    def run(self, command: list[str], *, cwd: pathlib.Path, env: dict, name: str | None = None) -> None:
        proc = self.start(command, cwd=cwd, env=env, name=name, capture_output=name is not None)
        while proc.poll() is None:
            self.check_stopped()
            time.sleep(0.1)
        self.check_stopped()
        reader = self.details[proc.pid]["reader"]
        if reader:
            reader.join(timeout=1)
        # Completed builds must not leave stale IDs in a long-running dev
        # session: the OS can reuse them for unrelated process groups.
        if os.name == "nt" or not self._signal_group(proc, 0):
            self.procs.remove(proc)
        if proc.returncode:
            raise RuntimeError(self.exit_details(proc))

    def exit_details(self, proc: subprocess.Popen) -> str:
        info = self.details[proc.pid]
        code = proc.returncode
        status = f"exit code={code}"
        if code is not None and code < 0 and os.name != "nt":
            status += f" signal={signal.Signals(-code).name}"
        message = f"{info['name']} exited: pid={proc.pid} {status} uptime={time.monotonic() - info['started']:.2f}s"
        tail = list(info["tail"])
        if tail:
            message += "\n[dev_up] recent output:\n" + "\n".join(f"  [{info['name']}] {line}" for line in tail)
        return message

    def check_alive(self, procs: list[subprocess.Popen]) -> None:
        self.check_stopped()
        for proc in procs:
            if proc.poll() is not None:
                reader = self.details[proc.pid]["reader"]
                if reader:
                    reader.join(timeout=0.2)
                raise RuntimeError(self.exit_details(proc))

    @staticmethod
    def _signal_group(proc: subprocess.Popen, sig: int) -> bool:
        try:
            os.killpg(proc.pid, sig)
            return True
        except ProcessLookupError:
            return False

    def stop(self, timeout: float = 5.0) -> None:
        if os.name == "nt":
            # taskkill must see the live parent to find its descendants. Stop
            # the tree before separately waiting on the service process.
            for proc in self.procs:
                if proc.poll() is None:
                    subprocess.run(["taskkill", "/PID", str(proc.pid), "/T", "/F"],
                                   stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL, check=False)
                    if proc.poll() is None:
                        proc.kill()
        else:
            # The group may still contain go2rtc / ffmpeg / xiaomi-onvif even
            # after its service or build process has already exited.
            groups = [proc for proc in self.procs if self._signal_group(proc, signal.SIGTERM)]
            deadline = time.monotonic() + timeout
            while groups:
                for proc in groups:
                    proc.poll()  # Reap exited group leaders before probing.
                groups = [proc for proc in groups if self._signal_group(proc, 0)]
                remaining = deadline - time.monotonic()
                if not groups or remaining <= 0:
                    break
                time.sleep(min(0.05, remaining))
            for proc in groups:
                print(f"[dev_up] force-stopping process group {proc.pid}", flush=True)
                self._signal_group(proc, signal.SIGKILL)
        for proc in self.procs:
            proc.wait(timeout=5)
            reader = self.details[proc.pid]["reader"]
            if reader:
                reader.join(timeout=1)


def load_env(paths: list[pathlib.Path], sources: dict[str, str] | None = None) -> dict:
    env = os.environ.copy()
    file_vals: dict[str, str] = {}
    file_sources: dict[str, str] = {}
    for path in paths:
        if path.exists():
            for line in path.read_text(encoding="utf-8").splitlines():
                line = line.strip()
                if not line or line.startswith("#") or "=" not in line:
                    continue
                k, v = line.removeprefix("export ").split("=", 1)
                k, v = k.strip(), v.strip()
                if len(v) >= 2 and v[0] == v[-1] and v[0] in {"'", '"'}:
                    v = v[1:-1]
                file_vals[k] = v
                file_sources[k] = str(path)
    for k, v in file_vals.items():
        env.setdefault(k, v)
    if sources is not None:
        for key in env:
            sources[key] = "process environment" if key in os.environ else file_sources[key]
    return env


def wait_http(url: str, timeout: float = 15.0, stop_requested: Callable[[], bool] = lambda: False,
              check_alive: Callable[[], None] = lambda: None,
              report: Callable[[str], None] = lambda message: None,
              expected_service: str | None = None) -> bool:
    deadline = time.monotonic() + timeout
    last_error = "no response"
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    while not stop_requested() and time.monotonic() < deadline:
        check_alive()
        try:
            with opener.open(url, timeout=1.5) as resp:
                if resp.status == 200:
                    check_alive()
                    details = ""
                    if expected_service:
                        body = json.loads(resp.read(1024 * 1024))
                        if not isinstance(body, dict) or body.get("service") != expected_service or body.get("status") != "ok":
                            last_error = "HTTP 200 with unexpected service/status"
                            time.sleep(0.1)
                            continue
                        if expected_service == "analyzer":
                            if body.get("redis_ok") is not True:
                                last_error = "HTTP 200 but analyzer redis_ok=false; check Redis address/password/DB"
                                time.sleep(0.1)
                                continue
                            details = f"; redis_ok=true degraded={bool(body.get('degraded'))}"
                    report(f"HTTP 200; elapsed={timeout - max(0, deadline - time.monotonic()):.2f}s{details}")
                    return True
                last_error = f"HTTP {resp.status}"
        except (urllib.error.URLError, OSError) as exc:
            last_error = str(exc)
        except (ValueError, UnicodeError):
            last_error = "HTTP 200 with invalid health JSON"
        time.sleep(0.1)
    if not stop_requested():
        report(f"timeout={timeout:.1f}s; last error: {last_error}")
    return False


def address_parts(address: str) -> tuple[str, int]:
    host, port = address.rsplit(":", 1)
    host = host.strip("[]")
    number = int(port)
    if not 1 <= number <= 65535:
        raise ValueError("port must be between 1 and 65535")
    return host, number


def health_url(address: str) -> str:
    host, port = address_parts(address)
    if host in {"", "0.0.0.0", "::"}:
        host = "::1" if host == "::" else "127.0.0.1"
    return f"http://{'[' + host + ']' if ':' in host else host}:{port}/healthz"


def listener_owner(port: int) -> str:
    if not shutil.which("lsof"):
        return "listener PID unavailable (lsof not installed)"
    try:
        result = subprocess.run(["lsof", "-nP", f"-iTCP:{port}", "-sTCP:LISTEN", "-Fpc"],
                                stdout=subprocess.PIPE, stderr=subprocess.DEVNULL, text=True, timeout=3, check=False)
    except (OSError, subprocess.TimeoutExpired):
        return "listener PID unavailable (lsof failed or timed out)"
    return ", ".join(line[1:] if line.startswith("c") else "pid=" + line[1:]
                     for line in result.stdout.splitlines() if line.startswith(("p", "c"))) or "listener PID unavailable"


def check_listen_ports(env: dict) -> list[str]:
    listeners = [("BFF_HTTP_ADDR", "127.0.0.1:8080"), ("MEDIA_HTTP_ADDR", "127.0.0.1:8091"),
                 ("MEDIA_GRPC_ADDR", "127.0.0.1:9091"), ("ANALYZER_HTTP_ADDR", "127.0.0.1:8092"),
                 ("ANALYZER_GRPC_ADDR", "127.0.0.1:9092")]
    if (env.get("BFF_EMBEDDED_REDIS") or "true") in {"1", "true", "TRUE"}:
        listeners.append(("BFF_REDIS_ADDR", "127.0.0.1:6379"))
    errors = []
    reserved: list[socket.socket] = []
    try:
        for key, default in listeners:
            address = env.get(key) or default
            try:
                host, port = address_parts(address)
                endpoints = socket.getaddrinfo(host or None, port, type=socket.SOCK_STREAM, flags=socket.AI_PASSIVE)
                if host == "::":
                    # Go's wildcard IPv6 listener also accepts IPv4 by default.
                    endpoints += socket.getaddrinfo("0.0.0.0", port, type=socket.SOCK_STREAM)
                # Retain bound sockets until all checks finish to catch overlapping configured listeners too.
                for family, kind, protocol, _, endpoint in dict.fromkeys(endpoints):
                    with_socket = socket.socket(family, kind, protocol)
                    reserved.append(with_socket)
                    if os.name == "nt":
                        with_socket.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
                    else:
                        with_socket.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
                    if family == socket.AF_INET6:
                        with_socket.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
                    with_socket.bind(endpoint)
                    with_socket.listen(1)
                print(f"[dev_up] port check OK: {key}={address}", flush=True)
            except (OSError, ValueError) as exc:
                owner = listener_owner(port) if isinstance(exc, OSError) and exc.errno in {48, 98, 10048} else ""
                message = f"port check FAILED: {key}={address}: {exc}" + (f"; {owner}" if owner else "")
                errors.append(message)
                print(f"[dev_up] {message}", flush=True)
    finally:
        for sock in reserved:
            sock.close()
    return errors


def check_stack_config(env: dict) -> list[str]:
    errors = []
    bff_driver = env.get("BFF_DB_DRIVER") or "sqlite"
    media_driver = env.get("MEDIA_DB_DRIVER") or "sqlite"
    def normalize(driver: str) -> str:
        driver = driver.strip().lower()
        return "postgres" if driver in {"postgres", "postgresql", "pgsql"} else driver.removesuffix("3")
    if normalize(bff_driver) != normalize(media_driver):
        errors.append("BFF_DB_DRIVER and MEDIA_DB_DRIVER must select the same database backend")
    elif normalize(bff_driver) == "sqlite":
        bff_path = (ROOT / (env.get("BFF_DB_PATH") or "./data/mibutler.db")).resolve()
        media_path = (ROOT / (env.get("MEDIA_DB_PATH") or "./data/mibutler.db")).resolve()
        if bff_path != media_path:
            errors.append("BFF_DB_PATH and MEDIA_DB_PATH must point to the same SQLite database")
    for suffix, default in (("DB", "0"), ("PASSWORD", "")):
        if env.get("BFF_REDIS_" + suffix, default) != env.get("ANALYZER_REDIS_" + suffix, default):
            errors.append(f"BFF_REDIS_{suffix} and ANALYZER_REDIS_{suffix} must match for event delivery")
    bff_addr = env.get("BFF_REDIS_ADDR") or "127.0.0.1:6379"
    analyzer_addr = env.get("ANALYZER_REDIS_ADDR", "127.0.0.1:6379")
    if bff_addr != analyzer_addr:
        try:
            def endpoints(address: str) -> set:
                host, port = address_parts(address)
                if host in {"", "0.0.0.0", "::"}:
                    host = "localhost"
                return {entry[4] for entry in socket.getaddrinfo(host, port, type=socket.SOCK_STREAM)}
            if not endpoints(bff_addr).intersection(endpoints(analyzer_addr)):
                errors.append("BFF_REDIS_ADDR and ANALYZER_REDIS_ADDR must reach the same Redis instance")
        except (OSError, ValueError):
            errors.append("invalid BFF_REDIS_ADDR or ANALYZER_REDIS_ADDR")
    for error in errors:
        print(f"[dev_up] configuration check FAILED: {error}", flush=True)
    return errors


def main(argv: list[str] | None = None) -> None:
    parser = argparse.ArgumentParser(description="Run the local stack with masked diagnostics and dependency checks")
    parser.add_argument("--check", action="store_true", help="build and check configuration, ports and dependencies, without starting services")
    args = parser.parse_args(argv)
    if not (ROOT / ".env").is_file():
        sys.exit("缺少私有 .env；请先运行 python3 scripts/init_env.py")
    sources: dict[str, str] = {}
    env = load_env([ROOT / "deploy" / ".env.example", ROOT / ".env"], sources)
    env["PYTHONPATH"] = str(ROOT / "analyzer")
    env["PYTHONUNBUFFERED"] = "1"
    sources["PYTHONPATH"] = "dev_up runtime"
    redact = log_redactor(env, [key for key in sources if key not in PUBLIC_ENV and
                               (sources[key] != "process environment" or key.startswith(("BFF_", "MEDIA_", "ANALYZER_")))])

    ext = ".exe" if os.name == "nt" else ""
    media_bin = ROOT / "bin" / f"media{ext}"
    bff_bin = ROOT / "bin" / f"bff{ext}"
    py_bin = ROOT / "analyzer" / ".venv" / ("Scripts" if os.name == "nt" else "bin") / f"python{ext}"
    if not py_bin.exists():
        py_bin = pathlib.Path(sys.executable)

    (ROOT / "bin").mkdir(exist_ok=True)
    supervisor = ProcessSupervisor(redact)
    previous_handlers = {sig: signal.signal(sig, supervisor.request_stop) for sig in (signal.SIGINT, signal.SIGTERM)}
    try:
        port_errors = check_listen_ports(env)
        print("[dev_up] building Go binaries...", flush=True)
        supervisor.run(["go", "build", "-o", str(media_bin), "./cmd/media"], cwd=ROOT / "media", env=env, name="build-media")
        supervisor.run(["go", "build", "-o", str(bff_bin), "./cmd/bff"], cwd=ROOT / "bff", env=env, name="build-bff")

        failures = list(port_errors) + check_stack_config(env)
        if args.check:
            # Each service owns configuration logging and dependency checks.
            # Normal startup performs them in the service itself, once.
            for name, command in [
                ("bff-check", [str(bff_bin), "--check"]),
                ("media-check", [str(media_bin), "--check"]),
                ("analyzer-check", [str(py_bin), "-m", "analyzer.server", "--check"]),
            ]:
                try:
                    supervisor.run(command, cwd=ROOT, env=env, name=name)
                except RuntimeError as exc:
                    failures.append(str(exc))
        if failures:
            raise RuntimeError("startup checks failed; services were not started:\n" + "\n".join(failures))
        if args.check:
            print("[dev_up] startup checks passed", flush=True)
            return

        procs = []
        redis_mode = "embedded" if (env.get("BFF_EMBEDDED_REDIS") or "true") in {"1", "true", "TRUE"} else "external"
        print(f"[dev_up] starting bff (Redis mode={redis_mode})...", flush=True)
        procs.append(supervisor.start([str(bff_bin)], cwd=ROOT, env=env, name="bff", capture_output=True))
        print("[dev_up] starting media...", flush=True)
        procs.append(supervisor.start([str(media_bin)], cwd=ROOT, env=env, name="media", capture_output=True))
        print("[dev_up] starting analyzer...", flush=True)
        procs.append(supervisor.start([str(py_bin), "-m", "analyzer.server"], cwd=ROOT, env=env, name="analyzer", capture_output=True))

        for name, url in [
            ("bff", health_url(env.get("BFF_HTTP_ADDR") or "127.0.0.1:8080")),
            ("media", health_url(env.get("MEDIA_HTTP_ADDR") or "127.0.0.1:8091")),
            ("analyzer", health_url(env.get("ANALYZER_HTTP_ADDR") or "127.0.0.1:8092")),
        ]:
            ok = wait_http(url, timeout=30.0, stop_requested=lambda: supervisor.stopping,
                           check_alive=lambda: supervisor.check_alive(procs),
                           expected_service=name,
                           report=lambda detail, name=name: print(f"[dev_up] {name} readiness: {detail}", flush=True))
            supervisor.check_stopped()
            print(f"[dev_up] {name} healthz ({url}): {'OK' if ok else 'FAILED'}", flush=True)
            if not ok:
                raise RuntimeError(f"{name} health check failed: {url}; see service output above")

        supervisor.check_alive(procs)
        print(f"[dev_up] stack ready at {env.get('BFF_HTTP_ADDR', '127.0.0.1:8080')} (Press Ctrl+C to stop)", flush=True)
        while True:
            supervisor.check_alive(procs)
            time.sleep(0.1)
    except (KeyboardInterrupt, ShutdownRequested):
        reason = signal.Signals(supervisor.stop_signal).name if supervisor.stop_signal else "interrupt requested"
        print(f"\n[dev_up] stopping services: {reason}", flush=True)
    except (OSError, ValueError, RuntimeError) as exc:
        print(f"[dev_up] ERROR: {redact(str(exc))}", file=sys.stderr, flush=True)
        raise SystemExit(1) from None
    finally:
        try:
            supervisor.stop()
        finally:
            for sig, handler in previous_handlers.items():
                signal.signal(sig, handler)


if __name__ == "__main__":
    main()
