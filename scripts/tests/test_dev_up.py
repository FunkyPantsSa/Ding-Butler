"""Exercise shutdown with real process trees, without starting the application stack."""
import importlib.util
import json
import os
from pathlib import Path
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "dev_up.py"
SPEC = importlib.util.spec_from_file_location("dev_up", SCRIPT)
dev_up = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(dev_up)


@unittest.skipUnless(os.name == "posix", "Process-group shutdown requires POSIX")
class ShutdownTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.supervisor = dev_up.ProcessSupervisor()
        self.addCleanup(self.emergency_cleanup)

    def emergency_cleanup(self):
        # A failed assertion must never leave the deliberately stubborn fixtures running.
        for proc in self.supervisor.procs:
            try:
                os.killpg(proc.pid, signal.SIGKILL)
            except ProcessLookupError:
                pass
            proc.wait(timeout=5)

    def wait_for(self, predicate, timeout=5):
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            if predicate():
                return
            time.sleep(0.01)
        self.fail("Timed out waiting for fixture state")

    def listener_code(self, marker):
        return (
            "import json, os, signal, socket, time\n"
            "from pathlib import Path\n"
            "signal.signal(signal.SIGINT, signal.SIG_IGN)\n"
            "signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
            "sock = socket.socket()\n"
            "sock.bind(('127.0.0.1', 0))\n"
            "sock.listen()\n"
            f"Path({str(marker)!r}).write_text(json.dumps({{'pid': os.getpid(), 'pgid': os.getpgrp(), 'port': sock.getsockname()[1]}}))\n"
            "while True: time.sleep(1)\n"
        )

    def start_tree(self, exit_parent=False):
        marker = self.root / "listener.json"
        parent_ready = self.root / "parent.ready"
        code = (
            "import signal, subprocess, sys, time\n"
            "from pathlib import Path\n"
            "signal.signal(signal.SIGINT, signal.SIG_IGN)\n"
            "signal.signal(signal.SIGTERM, signal.SIG_IGN)\n"
            f"subprocess.Popen([sys.executable, '-c', {self.listener_code(marker)!r}])\n"
            f"while not Path({str(marker)!r}).exists(): time.sleep(0.01)\n"
            f"Path({str(parent_ready)!r}).touch()\n"
            + ("" if exit_parent else "while True: time.sleep(1)\n")
        )
        proc = self.supervisor.start([sys.executable, "-c", code], cwd=self.root, env=os.environ.copy())
        self.wait_for(parent_ready.exists)
        info = json.loads(marker.read_text())
        if exit_parent:
            self.assertEqual(proc.wait(timeout=5), 0)
        return proc, info

    @staticmethod
    def port_is_open(port):
        with socket.socket() as sock:
            sock.settimeout(0.1)
            return sock.connect_ex(("127.0.0.1", port)) == 0

    def assert_port_released(self, port):
        self.wait_for(lambda: not self.port_is_open(port))
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", port))

    def test_shutdown_cleans_descendant_after_its_parent_has_exited(self):
        proc, info = self.start_tree(exit_parent=True)
        self.assertTrue(self.port_is_open(info["port"]))
        self.supervisor.stop(timeout=0.1)
        self.assertEqual(proc.returncode, 0)
        self.assert_port_released(info["port"])

    def test_shutdown_force_kills_stubborn_parent_and_child_and_reaps_parent(self):
        proc, info = self.start_tree()
        self.supervisor.stop(timeout=0.1)
        self.assertEqual(proc.returncode, -signal.SIGKILL)
        self.assert_port_released(info["port"])
        with self.assertRaises(ChildProcessError):
            os.waitpid(proc.pid, os.WNOHANG)

    def test_stop_during_build_cleans_tree_and_prevents_next_start(self):
        marker = self.root / "compiler.json"

        def stop_when_ready():
            deadline = time.monotonic() + 5
            while not marker.exists() and time.monotonic() < deadline:
                time.sleep(0.01)
            self.supervisor.request_stop()

        stopper = threading.Thread(target=stop_when_ready)
        stopper.start()
        self.addCleanup(stopper.join)
        code = (
            "import subprocess, sys, time\n"
            f"subprocess.Popen([sys.executable, '-c', {self.listener_code(marker)!r}])\n"
            "while True: time.sleep(1)\n"
        )
        with self.assertRaises(dev_up.ShutdownRequested):
            self.supervisor.run([sys.executable, "-c", code], cwd=self.root, env=os.environ.copy())
        self.assertTrue(marker.exists())
        count = len(self.supervisor.procs)
        with self.assertRaises(dev_up.ShutdownRequested):
            self.supervisor.start([sys.executable, "-c", "raise SystemExit(99)"], cwd=self.root, env=os.environ.copy())
        self.assertEqual(len(self.supervisor.procs), count)
        self.supervisor.stop(timeout=0.1)
        self.assertIsNotNone(self.supervisor.procs[0].returncode)
        self.assert_port_released(json.loads(marker.read_text())["port"])

    def test_health_wait_returns_immediately_when_shutdown_is_requested(self):
        self.supervisor.request_stop()
        started = time.monotonic()
        self.assertFalse(dev_up.wait_http("http://127.0.0.1:1/healthz", timeout=20,
                                         stop_requested=lambda: self.supervisor.stopping))
        self.assertLess(time.monotonic() - started, 0.5)

    def test_signal_handler_returns_when_interrupting_a_held_event_lock(self):
        code = (
            "import importlib.util, os, signal, threading\n"
            f"spec = importlib.util.spec_from_file_location('dev_up', {str(SCRIPT)!r})\n"
            "dev_up = importlib.util.module_from_spec(spec)\n"
            "spec.loader.exec_module(dev_up)\n"
            "supervisor = dev_up.ProcessSupervisor()\n"
            "signal.signal(signal.SIGINT, supervisor.request_stop)\n"
            # The former Event.set() handler deadlocked when Ctrl+C arrived
            # while Event.wait() held this same non-reentrant condition lock.
            "event = getattr(supervisor, 'stop_event', threading.Event())\n"
            "with event._cond:\n"
            "    os.kill(os.getpid(), signal.SIGINT)\n"
            "try:\n"
            "    supervisor.check_stopped()\n"
            "except dev_up.ShutdownRequested:\n"
            "    pass\n"
            "else:\n"
            "    raise AssertionError('signal did not request shutdown')\n"
        )
        result = subprocess.run([sys.executable, "-c", code], timeout=3,
                                stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
        self.assertEqual(result.returncode, 0, result.stdout)

    def test_main_handles_sigint_sigterm_and_repeated_interrupts(self):
        cases = [(signal.SIGINT, False), (signal.SIGTERM, False)]
        if shutil.which("make"):
            cases.append((signal.SIGINT, True))
        for first_signal, use_make in cases:
            with self.subTest(first_signal=first_signal, use_make=use_make):
                root = self.root / f"{first_signal}-{int(use_make)}"
                for directory in ("bin", "media", "bff", "tools", "scripts", "analyzer/analyzer"):
                    (root / directory).mkdir(parents=True, exist_ok=True)
                (root / ".env").touch()
                go = root / "tools" / "go"
                go.write_text("#!/bin/sh\nexit 0\n")
                go.chmod(0o755)
                markers = []
                for name, path in (("bff", root / "bin/bff"), ("media", root / "bin/media"),
                                   ("analyzer", root / "analyzer/analyzer/server.py")):
                    marker = root / (name + ".json")
                    markers.append(marker)
                    path.write_text(
                        f"#!{sys.executable}\n"
                        "import subprocess, sys, time\n"
                        f"subprocess.Popen([sys.executable, '-c', {self.listener_code(marker)!r}])\n"
                        "while True: time.sleep(1)\n"
                    )
                    path.chmod(0o755)
                stopping = root / "stopping"
                wrapper = (
                    "import importlib.util\n"
                    "from pathlib import Path\n"
                    f"spec = importlib.util.spec_from_file_location('dev_up', {str(SCRIPT)!r})\n"
                    "dev_up = importlib.util.module_from_spec(spec)\n"
                    "spec.loader.exec_module(dev_up)\n"
                    f"dev_up.ROOT = Path({str(root)!r})\n"
                    "dev_up.wait_http = lambda *args, **kwargs: True\n"
                    "original_stop = dev_up.ProcessSupervisor.stop\n"
                    "def stop(self, timeout=5):\n"
                    f"    Path({str(stopping)!r}).touch()\n"
                    "    return original_stop(self, timeout=0.3)\n"
                    "dev_up.ProcessSupervisor.stop = stop\n"
                    "dev_up.main()\n"
                )
                env = os.environ.copy()
                env["PATH"] = str(root / "tools") + os.pathsep + env["PATH"]
                command = [sys.executable, "-c", wrapper]
                if use_make:
                    (root / "scripts/dev_up.py").write_text(wrapper)
                    command = ["make", "-f", str(SCRIPT.parent.parent / "Makefile"),
                               "dev", f"PYTHON={sys.executable}"]
                proc = subprocess.Popen(command, cwd=root, env=env,
                                        stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                        text=True, start_new_session=True)
                try:
                    self.wait_for(lambda: all(marker.exists() for marker in markers))
                    os.killpg(proc.pid, first_signal)
                    self.wait_for(stopping.exists)
                    os.killpg(proc.pid, signal.SIGINT)
                    output, _ = proc.communicate(timeout=5)
                    if use_make:
                        self.assertNotEqual(proc.returncode, 0, output)
                    else:
                        self.assertEqual(proc.returncode, 0, output)
                    self.assertNotIn("Traceback", output)
                    for marker in markers:
                        self.assert_port_released(json.loads(marker.read_text())["port"])
                finally:
                    if proc.poll() is None:
                        os.killpg(proc.pid, signal.SIGTERM)
                        try:
                            proc.wait(timeout=3)
                        except subprocess.TimeoutExpired:
                            os.killpg(proc.pid, signal.SIGKILL)
                            proc.wait(timeout=3)
                    for marker in markers:
                        if marker.exists():
                            info = json.loads(marker.read_text())
                            try:
                                os.killpg(info["pgid"], signal.SIGKILL)
                            except ProcessLookupError:
                                pass
                    if proc.stdout is not None:
                        proc.stdout.close()


if __name__ == "__main__":
    unittest.main()
