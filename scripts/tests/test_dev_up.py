"""Exercise shutdown with real process trees, without starting the application stack."""
import importlib.util
import contextlib
import io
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
from unittest import mock
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


SCRIPT = Path(__file__).resolve().parents[1] / "dev_up.py"
SPEC = importlib.util.spec_from_file_location("dev_up", SCRIPT)
dev_up = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(dev_up)


class StartupDiagnosticsTests(unittest.TestCase):
    def test_environment_precedence_quotes_and_private_values(self):
        with tempfile.TemporaryDirectory() as directory:
            template, private = Path(directory) / "example", Path(directory) / ".env"
            template.write_text("BFF_HTTP_ADDR=127.0.0.1:8080\nBFF_DB_DRIVER=sqlite\n")
            private.write_text("export BFF_HTTP_ADDR='127.0.0.1:8181'\nBFF_DB_DRIVER=postgres\nPRIVATE_CUSTOM=test-hidden-value\nBFF_SESSION_SECRET=test-signing-secret\n")
            with mock.patch.dict(os.environ, {"BFF_HTTP_ADDR": "127.0.0.1:8282"}, clear=True):
                sources = {}
                env = dev_up.load_env([template, private], sources)
            self.assertEqual(env["BFF_HTTP_ADDR"], "127.0.0.1:8282")
            self.assertEqual(env["BFF_DB_DRIVER"], "postgres")
            self.assertEqual(sources["BFF_HTTP_ADDR"], "process environment")
            self.assertEqual(sources["BFF_DB_DRIVER"], str(private))
            redact = dev_up.log_redactor(env, ["PRIVATE_CUSTOM"])
            output = redact("test-hidden-value test-signing-secret")
            for secret in ("test-hidden-value", "test-signing-secret"):
                self.assertNotIn(secret, output)

    def test_redacts_urls_dsns_unknown_keys_and_nested_log_credentials(self):
        dsn = "postgres://test-private-user:test-p%40ssword@db.example:5432/butler?sslmode=require&password=test-another-secret"
        shown = dev_up.safe_value("BFF_DATABASE_URL", dsn)
        self.assertIn("db.example:5432/butler", shown)
        self.assertIn("sslmode=require", shown)
        for secret in ("test-private-user", "test-p%40ssword", "test-another-secret"):
            self.assertNotIn(secret, shown)
        keyword = "host=db.example port=5432 dbname=butler user='test-private user' password='test-secret with spaces' sslmode=require"
        shown = dev_up.safe_value("MEDIA_DATABASE_URL", keyword)
        self.assertIn("db.example", shown)
        self.assertNotIn("test-private user", shown)
        self.assertNotIn("test-secret with spaces", shown)
        self.assertEqual(dev_up.safe_value("BFF_FUTURE_SETTING", "hidden"), "***")
        self.assertEqual(dev_up.safe_value("BFF_DATABASE_URL", "password='test-broken quote"), "<redacted connection string>")
        shown = dev_up.safe_value("MEDIA_ONVIF_BASE", "http://test-camera-user:test-camera-pass@camera.local/token-in-path?access_token=test-query-secret#fragment-secret")
        for secret in ("test-camera-user", "test-camera-pass", "token-in-path", "test-query-secret", "fragment-secret"):
            self.assertNotIn(secret, shown)
        redact = dev_up.log_redactor({"BFF_DATABASE_URL": dsn, "BFF_SESSION_SECRET": "test-known-signing-secret"})
        output = redact(f"failed: {dsn}; user test-private-user password test-p@ssword query test-another-secret secret test-known-signing-secret")
        for secret in ("test-private-user", "test-p%40ssword", "test-p@ssword", "test-another-secret", "test-known-signing-secret"):
            self.assertNotIn(secret, output)

    def test_health_url_uses_configured_address_and_wildcards(self):
        self.assertEqual(dev_up.health_url("127.0.0.1:18181"), "http://127.0.0.1:18181/healthz")
        self.assertEqual(dev_up.health_url(":18181"), "http://127.0.0.1:18181/healthz")
        self.assertEqual(dev_up.health_url("0.0.0.0:18181"), "http://127.0.0.1:18181/healthz")
        self.assertEqual(dev_up.health_url("[::]:18181"), "http://[::1]:18181/healthz")

    def test_mismatched_redis_configuration_fails_without_printing_passwords(self):
        output = io.StringIO()
        with contextlib.redirect_stdout(output):
            failures = dev_up.check_stack_config({"BFF_REDIS_DB": "1", "ANALYZER_REDIS_DB": "2",
                                                  "BFF_REDIS_PASSWORD": "test-private-one", "ANALYZER_REDIS_PASSWORD": "test-private-two"})
        self.assertEqual(len(failures), 2)
        self.assertNotIn("test-private-one", output.getvalue())
        self.assertNotIn("test-private-two", output.getvalue())

    def test_listener_owner_timeout_is_optional_diagnostic(self):
        with mock.patch.object(dev_up.shutil, "which", return_value="lsof"), \
                mock.patch.object(dev_up.subprocess, "run", side_effect=subprocess.TimeoutExpired("lsof", 3)):
            self.assertIn("timed out", dev_up.listener_owner(8080))

    def test_child_exit_diagnostics_capture_and_mask_recent_output(self):
        env = dict(os.environ, BFF_SESSION_SECRET="test-private-signing-secret", PRIVATE_CUSTOM="test-private-custom-value")
        supervisor = dev_up.ProcessSupervisor(dev_up.log_redactor(env, ["PRIVATE_CUSTOM"]))
        output = io.StringIO()
        try:
            with contextlib.redirect_stdout(output):
                with self.assertRaises(RuntimeError) as exc:
                    supervisor.run([sys.executable, "-c", "import os; print(os.environ['BFF_SESSION_SECRET'], os.environ['PRIVATE_CUSTOM']); raise SystemExit(7)"],
                                   cwd=SCRIPT.parent, env=env, name="fixture-service")
            self.assertIn("fixture-service exited", str(exc.exception))
            self.assertIn("exit code=7", str(exc.exception))
            self.assertIn("pid=", str(exc.exception))
            for secret in ("test-private-signing-secret", "test-private-custom-value"):
                self.assertNotIn(secret, output.getvalue() + str(exc.exception))
        finally:
            supervisor.stop(timeout=0.1)

    def test_port_conflicts_report_setting_and_do_not_stop_existing_listener(self):
        sockets = []
        self.addCleanup(lambda: [sock.close() for sock in sockets])
        env = {"BFF_EMBEDDED_REDIS": "false"}
        for key in ("BFF_HTTP_ADDR", "MEDIA_HTTP_ADDR", "MEDIA_GRPC_ADDR", "ANALYZER_HTTP_ADDR", "ANALYZER_GRPC_ADDR"):
            sock = socket.socket()
            sockets.append(sock)
            sock.bind(("127.0.0.1", 0))
            env[key] = f"127.0.0.1:{sock.getsockname()[1]}"
        sockets[0].listen()
        for sock in sockets[1:]:
            sock.close()
        with contextlib.redirect_stdout(io.StringIO()), mock.patch.object(dev_up, "listener_owner", return_value="pid=123 fixture"):
            failures = dev_up.check_listen_ports(env)
        self.assertEqual(len(failures), 1, failures)
        self.assertIn("BFF_HTTP_ADDR", failures[0])
        self.assertIn("pid=123", failures[0])
        with socket.create_connection(sockets[0].getsockname(), timeout=1):
            pass

    def test_health_failure_includes_http_status_and_never_ignores_process_exit(self):
        class Unhealthy(BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(503)
                self.end_headers()

            def log_message(self, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), Unhealthy)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        output = []
        url = f"http://127.0.0.1:{server.server_port}/healthz"
        self.assertFalse(dev_up.wait_http(url, timeout=0.15, report=output.append))
        self.assertIn("503", output[-1])
        with self.assertRaisesRegex(RuntimeError, "analyzer exited"):
            dev_up.wait_http(url, check_alive=mock.Mock(side_effect=RuntimeError("analyzer exited")))

    def test_analyzer_http_200_with_unavailable_redis_is_not_ready(self):
        class RedisUnavailable(BaseHTTPRequestHandler):
            def do_GET(self):
                self.send_response(200)
                self.end_headers()
                self.wfile.write(b'{"status":"ok","service":"analyzer","redis_ok":false}')

            def log_message(self, *args):
                pass

        server = ThreadingHTTPServer(("127.0.0.1", 0), RedisUnavailable)
        threading.Thread(target=server.serve_forever, daemon=True).start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        output = []
        self.assertFalse(dev_up.wait_http(f"http://127.0.0.1:{server.server_port}/healthz", timeout=0.15,
                                         expected_service="analyzer", report=output.append))
        self.assertIn("redis_ok=false", output[-1])

    def test_failed_health_check_cannot_print_stack_ready(self):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            (root / ".env").touch()
            with mock.patch.object(dev_up, "ROOT", root), \
                    mock.patch.object(dev_up, "ProcessSupervisor") as supervisor, \
                    mock.patch.object(dev_up, "check_listen_ports", return_value=[]), \
                    mock.patch.object(dev_up, "wait_http", return_value=False):
                output = io.StringIO()
                with contextlib.redirect_stdout(output), contextlib.redirect_stderr(output):
                    with self.assertRaises(SystemExit) as exc:
                        dev_up.main([])
                self.assertEqual(exc.exception.code, 1)
                self.assertNotIn("stack ready", output.getvalue())
                self.assertIn("bff health check failed", output.getvalue())
                supervisor.return_value.stop.assert_called_once()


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
                        "if '--check' in sys.argv: sys.exit(0)\n"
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
                    "dev_up.check_listen_ports = lambda env: []\n"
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
