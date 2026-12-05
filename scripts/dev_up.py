"""Cross-platform local stack runner (media + analyzer + bff + embedded Redis + web SPA)."""
from __future__ import annotations

import os
import pathlib
import signal
import subprocess
import sys
import time
import urllib.request
from typing import Callable

ROOT = pathlib.Path(__file__).resolve().parent.parent


class ShutdownRequested(Exception):
    """Leave startup or monitoring and clean up all managed processes."""


class ProcessSupervisor:
    def __init__(self) -> None:
        self.procs: list[subprocess.Popen] = []
        self.stopping = False

    def request_stop(self, *_: object) -> None:
        # Do not raise from a signal handler: it could interrupt Popen before
        # registration, or interrupt cleanup when Ctrl+C is pressed again.
        # A plain flag also avoids acquiring a non-reentrant Event lock here.
        self.stopping = True

    def check_stopped(self) -> None:
        if self.stopping:
            raise ShutdownRequested

    def start(self, command: list[str], *, cwd: pathlib.Path, env: dict) -> subprocess.Popen:
        self.check_stopped()
        options = {"creationflags": subprocess.CREATE_NEW_PROCESS_GROUP} if os.name == "nt" else {"start_new_session": True}
        proc = subprocess.Popen(command, cwd=str(cwd), env=env, **options)
        self.procs.append(proc)
        self.check_stopped()
        return proc

    def run(self, command: list[str], *, cwd: pathlib.Path, env: dict) -> None:
        proc = self.start(command, cwd=cwd, env=env)
        while proc.poll() is None:
            self.check_stopped()
            time.sleep(0.1)
        self.check_stopped()
        # Completed builds must not leave stale IDs in a long-running dev
        # session: the OS can reuse them for unrelated process groups.
        if os.name == "nt" or not self._signal_group(proc, 0):
            self.procs.remove(proc)
        if proc.returncode:
            raise subprocess.CalledProcessError(proc.returncode, command)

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


def load_env(paths: list[pathlib.Path]) -> dict:
    env = os.environ.copy()
    file_vals: dict[str, str] = {}
    for path in paths:
        if path.exists():
            for line in path.read_text(encoding="utf-8").splitlines():
                line = line.strip()
                if not line or line.startswith("#") or "=" not in line:
                    continue
                k, v = line.split("=", 1)
                file_vals[k.strip()] = v.strip()
    for k, v in file_vals.items():
        env.setdefault(k, v)
    return env


def wait_http(url: str, timeout: float = 15.0, stop_requested: Callable[[], bool] = lambda: False) -> bool:
    deadline = time.monotonic() + timeout
    while not stop_requested() and time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(url, timeout=1.5) as resp:
                if resp.status == 200:
                    return True
        except Exception:
            time.sleep(0.1)
    return False


def main() -> None:
    if not (ROOT / ".env").is_file():
        sys.exit("缺少私有 .env；请先运行 python3 scripts/init_env.py")
    env = load_env([ROOT / "deploy" / ".env.example", ROOT / ".env"])
    env["PYTHONPATH"] = str(ROOT / "analyzer")

    ext = ".exe" if os.name == "nt" else ""
    media_bin = ROOT / "bin" / f"media{ext}"
    bff_bin = ROOT / "bin" / f"bff{ext}"
    py_bin = ROOT / "analyzer" / ".venv" / ("Scripts" if os.name == "nt" else "bin") / f"python{ext}"
    if not py_bin.exists():
        py_bin = pathlib.Path(sys.executable)

    (ROOT / "bin").mkdir(exist_ok=True)
    supervisor = ProcessSupervisor()
    previous_handlers = {sig: signal.signal(sig, supervisor.request_stop) for sig in (signal.SIGINT, signal.SIGTERM)}
    try:
        print("[dev_up] building Go binaries...", flush=True)
        supervisor.run(["go", "build", "-o", str(media_bin), "./cmd/media"], cwd=ROOT / "media", env=env)
        supervisor.run(["go", "build", "-o", str(bff_bin), "./cmd/bff"], cwd=ROOT / "bff", env=env)

        procs = []
        print("[dev_up] starting bff (with embedded Redis placeholder)...", flush=True)
        procs.append(supervisor.start([str(bff_bin)], cwd=ROOT, env=env))
        print("[dev_up] starting media...", flush=True)
        procs.append(supervisor.start([str(media_bin)], cwd=ROOT, env=env))
        print("[dev_up] starting analyzer...", flush=True)
        procs.append(supervisor.start([str(py_bin), "-m", "analyzer.server"], cwd=ROOT, env=env))

        for name, url in [
            ("bff", "http://127.0.0.1:8080/healthz"),
            ("media", "http://127.0.0.1:8091/healthz"),
            ("analyzer", "http://127.0.0.1:8092/healthz"),
        ]:
            ok = wait_http(url, timeout=20.0, stop_requested=lambda: supervisor.stopping)
            supervisor.check_stopped()
            print(f"[dev_up] {name} healthz ({url}): {'OK' if ok else 'TIMEOUT'}")

        print(f"[dev_up] stack ready at {env.get('BFF_HTTP_ADDR', '127.0.0.1:8080')} (Press Ctrl+C to stop)", flush=True)
        while True:
            supervisor.check_stopped()
            for p in procs:
                if p.poll() is not None:
                    raise RuntimeError(f"process exited with code {p.returncode}")
            time.sleep(0.1)
    except (KeyboardInterrupt, ShutdownRequested):
        print("\n[dev_up] stopping services...", flush=True)
    finally:
        try:
            supervisor.stop()
        finally:
            for sig, handler in previous_handlers.items():
                signal.signal(sig, handler)


if __name__ == "__main__":
    main()
