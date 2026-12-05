"""Exercise release boundaries, index contents and redacted findings in disposable repos."""
import importlib.util
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parents[1] / "check_release.py"
REPO = SCRIPT.parent.parent
SPEC = importlib.util.spec_from_file_location("check_release", SCRIPT)
CHECK = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(CHECK)


@unittest.skipUnless(shutil.which("git"), "Git is required")
class ReleaseCheckTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        shutil.copy(REPO / ".gitignore", self.root / ".gitignore")

    def write(self, name, body):
        path = self.root / name
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(body)
        return path

    def git(self, *args):
        return subprocess.run(["git", *args], cwd=self.root, check=True,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE)

    def check(self, *args):
        return subprocess.run([sys.executable, str(SCRIPT), "--root", str(self.root), *args],
                              text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)

    def test_no_repository_uses_ignore_rules_without_creating_git(self):
        self.write(".env", "unpublishable private configuration")
        self.write("data/database.db", "private runtime data")
        self.write("analyzer/.venv/local.py", "private dependency")
        self.write("models/model.onnx", "private weight")
        self.write("deploy/.env.example", "BFF_REDIS_PASSWORD=\n")
        result = self.check()
        self.assertEqual(result.returncode, 0, result.stdout)
        self.assertFalse((self.root / ".git").exists())

    def test_ignore_rules_keep_source_and_examples_while_excluding_local_data(self):
        self.git("init", "--quiet")
        excluded = (
            ".env", ".env.production", "deploy/private.env", "deploy/.env.local",
            "data/snapshot.jpg", "media/data/snapshot.jpg", "analyzer/data/session.json",
            "go2rtc.yaml", "go2rtc.yml", "media/go2rtc.yaml", "nested/runtime/go2rtc.yml",
            "nested/cache.rdb", "nested/cache.aof", "nested/store.sqlite3-wal",
            "nested/key.pem", "nested/private.key", "nested/mi_creds.json",
            "nested/service-credentials.json", "nested/recording.mp4", "nested/archive.zip",
            "bin/server", "dist/app.js", "web/dist/app.js", "models/model.onnx",
            "nested/node_modules/package/index.js", "analyzer/.venv/bin/python", ".DS_Store",
        )
        retained = (
            "deploy/.env.example", ".env.production.example", "web/package-lock.json",
            "go.work.sum", "media/go.sum", "api/gen/go/example.pb.go",
            "bff/migrations/001_init.sql", "models/README.md",
            "media/go2rtc.yaml.tmpl", "deploy/go2rtc.yml.example",
        )
        for name in excluded + retained:
            self.write(name, "")
            result = subprocess.run(["git", "check-ignore", "--quiet", "--", name], cwd=self.root)
            self.assertEqual(result.returncode, 0 if name in excluded else 1, name)

    def test_findings_do_not_echo_secret_or_network_address(self):
        value = "do-not-" + "publish-this-value"
        address = ".".join(("192", "168", "42", "18"))
        self.write("configuration.py", f'api_key = "{value}"\nhost = "{address}"\n')
        result = self.check()
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("literal credential assignment", result.stdout)
        self.assertIn("private network address", result.stdout)
        self.assertNotIn(value, result.stdout)
        self.assertNotIn(address, result.stdout)

    def test_staged_check_reads_index_even_after_worktree_is_sanitized(self):
        self.git("init", "--quiet")
        value = "do-not-" + "publish-index-value"
        self.write("configuration.py", f'api_key = "{value}"\n')
        self.git("add", "configuration.py")
        self.write("configuration.py", 'api_key = ""\n')
        result = self.check("--staged")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("[index]", result.stdout)
        self.assertNotIn(value, result.stdout)
        self.assertEqual(self.check().returncode, 1)

    def test_force_added_ignored_file_is_rejected(self):
        self.git("init", "--quiet")
        self.write(".env", "BFF_REDIS_PASSWORD=\n")
        self.git("add", "-f", ".env")
        result = self.check("--staged")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("must not be published", result.stdout)

    def test_runtime_go2rtc_paths_are_forbidden_but_templates_remain_publishable(self):
        for name in ("go2rtc.yaml", "go2rtc.yml", "media/go2rtc.yaml", "nested/runtime/go2rtc.yml"):
            with self.subTest(name=name):
                self.assertTrue(CHECK.forbidden_path(name))
        for name in ("media/go2rtc.yaml.tmpl", "deploy/go2rtc.yml.example"):
            with self.subTest(name=name):
                self.assertFalse(CHECK.forbidden_path(name))

    def test_force_added_go2rtc_with_dynamic_credential_keys_is_rejected(self):
        self.git("init", "--quiet")
        value = "do-not-" + "publish-dynamic-account-value"
        account = "synthetic-" + "account"
        body = f"xiaomi:\n  {account}: {value}\n"
        for name in ("go2rtc.yaml", "nested/runtime/go2rtc.yml"):
            with self.subTest(name=name):
                # The path guard must work even without a named secret field or stream URL.
                self.assertEqual(CHECK.scan_content(name, body.encode()), set())
                self.write(name, body)
                self.git("add", "-f", "--", name)
                result = self.check("--staged")
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn("must not be published", result.stdout)
                self.assertIn("[index]", result.stdout)
                self.assertNotIn(value, result.stdout)

    def test_staged_mode_requires_repository(self):
        self.assertEqual(self.check("--staged").returncode, 2)

    def test_symlink_is_not_followed(self):
        with tempfile.TemporaryDirectory() as external:
            target = Path(external) / "private.txt"
            target.write_text("private target")
            (self.root / "link.txt").symlink_to(target)
            result = self.check()
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("symbolic link", result.stdout)
        self.assertNotIn("private target", result.stdout)

    def test_large_files_fail_before_content_scan(self):
        with (self.root / "large.txt").open("wb") as handle:
            handle.truncate(CHECK.MAX_BYTES + 1)
        result = self.check()
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("10 MiB", result.stdout)

    def test_known_cloud_token_and_compiled_binary(self):
        sample = "ghp_" + "a" * 36
        findings = CHECK.scan_content("source.txt", sample.encode())
        self.assertIn((1, "cloud access token"), findings)
        self.assertIn((0, "compiled executable or library"),
                      CHECK.scan_content("server", b"\x7fELF\x00"))

    def test_configuration_expressions_and_examples_remain_valid(self):
        body = '\n'.join((
            'secret = os.getenv("APP_SECRET", "")',
            'Token: request.Token,',
            'BFF_ADMIN_PASS=change-me-before-use',
            'const url = `xiaomi://${uid}:cn@${host}`',
            'const source = "rtsp://test-user:test-password@192.0.2.1/live"',
        ))
        self.assertEqual(CHECK.scan_content("example.txt", body.encode()), set())

    def test_pass_password_fields_are_detected_in_supported_assignment_forms(self):
        value = "do-not-" + "publish-password-value"
        names = ("pass", "PASS", "admin_pass", "adminPass", "AdminPass", "BFF_ADMIN_PASS", "MI_PASS")
        formats = (
            lambda name: f'{name} = "{value}"',
            lambda name: f'  "{name}": "{value}",',
            lambda name: f'{name}: "{value}"',
            lambda name: f'const {name} = "{value}";',
            lambda name: f'let {name} = \'{value}\';',
            lambda name: f'{{ {name}: "{value}" }}',
        )
        for name in names:
            for format_body in formats:
                body = format_body(name)
                with self.subTest(name=name, body=body):
                    self.assertIn((1, "literal credential assignment"),
                                  CHECK.scan_content("configuration.txt", body.encode()))
        for name in ("PASS", "ADMIN_PASS", "BFF_ADMIN_PASS", "MI_PASS"):
            for separator in ("=", ": "):
                with self.subTest(name=name, separator=separator):
                    body = f"{name}{separator}{value}\n"
                    self.assertIn((1, "literal credential assignment"),
                                  CHECK.scan_content("configuration.txt", body.encode()))

    def test_words_containing_pass_are_not_password_fields(self):
        value = "ordinary-" + "configuration-value"
        for name in ("bypass", "passenger", "compass", "BYPASS", "APP_BYPASS", "compassMode", "PassengerCount"):
            body = "\n".join((
                f'{name} = "{value}"',
                f'"{name}": "{value}"',
                f'const {name} = "{value}";',
                f"{name.upper()}={value}",
            ))
            with self.subTest(name=name):
                self.assertEqual(CHECK.scan_content("configuration.txt", body.encode()), set())

    def test_pass_fields_allow_empty_values_placeholders_and_environment_expressions(self):
        names = ("pass", "admin_pass", "adminPass", "AdminPass", "BFF_ADMIN_PASS", "MI_PASS")
        for name in names:
            body = "\n".join((
                f'{name} = ""',
                f"{name} = ''",
                f'{name}: "change-me-before-use"',
                f'"{name}": "your-password"',
                f'const {name} = "test-only-fixture";',
                f'{name} = os.getenv("APP_PASSWORD", "")',
                f'const {name} = process.env.APP_PASSWORD;',
                f'const {name} = import.meta.env.APP_PASSWORD;',
                f'{name}: request.AdminPass,',
                f'{name.upper()}=',
                f'{name.upper()}=${{APP_PASSWORD}}',
                f'{name.upper()}="${{APP_PASSWORD}}"',
            ))
            with self.subTest(name=name):
                self.assertEqual(CHECK.scan_content("example.txt", body.encode()), set())

    def test_public_env_example_with_password_is_rejected_without_echo(self):
        value = "do-not-" + "publish-template-password"
        for name in ("BFF_ADMIN_PASS", "MI_PASS"):
            with self.subTest(name=name):
                self.write("deploy/.env.example", f"{name}={value}\n")
                result = self.check()
                self.assertEqual(result.returncode, 1, result.stdout)
                self.assertIn("literal credential assignment", result.stdout)
                self.assertNotIn(value, result.stdout)

    def test_unquoted_yaml_password_aliases_are_detected(self):
        value = "do-not-" + "publish-yaml-password"
        for name in ("pass", "admin_pass", "adminPass", "AdminPass", "BFF_ADMIN_PASS", "MI_PASS"):
            with self.subTest(name=name):
                body = f"{name}: {value}\n"
                self.assertIn((1, "literal credential assignment"),
                              CHECK.scan_content("configuration.yaml", body.encode()))

    def test_password_literals_resembling_field_references_are_not_skipped(self):
        value = "request." + "AdminPass,"
        cases = (
            ("deploy/.env.example", f"BFF_ADMIN_PASS={value}"),
            ("configuration.txt", f'MI_PASS: "{value}"'),
            ("configuration.yaml", f"MI_PASS: {value}"),
        )
        for path, body in cases:
            with self.subTest(path=path):
                self.assertIn((1, "literal credential assignment"),
                              CHECK.scan_content(path, body.encode()))

    def test_staged_password_is_rejected_after_worktree_is_sanitized(self):
        self.git("init", "--quiet")
        value = "do-not-" + "publish-index-password"
        names = ("BFF_ADMIN_PASS", "MI_PASS")
        self.write("deploy/.env.example", "\n".join(f"{name}={value}" for name in names) + "\n")
        self.git("add", "--", "deploy/.env.example")
        self.write("deploy/.env.example", "\n".join(f"{name}=" for name in names) + "\n")
        result = self.check("--staged")
        self.assertEqual(result.returncode, 1, result.stdout)
        self.assertIn("literal credential assignment", result.stdout)
        self.assertIn("[index]", result.stdout)
        self.assertNotIn(value, result.stdout)


if __name__ == "__main__":
    unittest.main()
