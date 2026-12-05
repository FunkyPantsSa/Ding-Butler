import importlib.util
import os
from pathlib import Path
import tempfile
import unittest

SPEC = importlib.util.spec_from_file_location("init_env", Path(__file__).resolve().parents[1] / "init_env.py")
init_env = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(init_env)


class InitEnvTests(unittest.TestCase):
    def test_private_random_signing_credentials_match_across_services(self):
        with tempfile.TemporaryDirectory() as tmp:
            first, second = Path(tmp) / "first.env", Path(tmp) / "second.env"
            init_env.create_env(first)
            init_env.create_env(second)
            def read(path):
                return dict(line.split("=", 1) for line in path.read_text().splitlines()
                            if line and not line.startswith("#") and "=" in line)
            a, b = read(first), read(second)
            self.assertEqual(a["BFF_MEDIA_SIGN_SECRET"], a["MEDIA_SIGN_SECRET"])
            self.assertEqual(a["BFF_LIVE_TOKEN_SECRET"], a["MEDIA_LIVE_TOKEN_SECRET"])
            keys = ("BFF_MEDIA_SIGN_SECRET", "BFF_LIVE_TOKEN_SECRET", "BFF_SESSION_SECRET")
            self.assertEqual(len({a[key] for key in keys}), len(keys))
            for key in keys:
                self.assertGreaterEqual(len(a[key]), 48)
                self.assertNotEqual(a[key], b[key])
            self.assertEqual(a["BFF_AUTH_OPTIONAL"], "false")
            self.assertNotIn("BFF_ADMIN_PASS", a)
            self.assertEqual(a["MEDIA_STORAGE"], "local")
            self.assertFalse(a["BFF_REDIS_PASSWORD"])
            for key, value in a.items():
                if key.startswith("MEDIA_S3_") and key not in ("MEDIA_S3_REGION", "MEDIA_S3_SECURE"):
                    self.assertFalse(value)
            if os.name != "nt":
                self.assertEqual(first.stat().st_mode & 0o777, 0o600)

    def test_existing_config_is_never_overwritten(self):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / ".env"
            path.write_text("private existing config\n")
            with self.assertRaises(FileExistsError):
                init_env.create_env(path)
            self.assertEqual(path.read_text(), "private existing config\n")


if __name__ == "__main__":
    unittest.main()
