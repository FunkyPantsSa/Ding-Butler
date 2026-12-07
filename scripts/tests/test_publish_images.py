import os
from pathlib import Path
import subprocess
import tempfile
import unittest

ROOT = Path(__file__).resolve().parents[2]
HELPER = ROOT / "deploy/build-intel-images.sh"


class PublishImagesTest(unittest.TestCase):
    def setUp(self):
        temporary_dir = tempfile.TemporaryDirectory()
        self.addCleanup(temporary_dir.cleanup)
        self.temp = Path(temporary_dir.name)
        self.env = {
            **os.environ, "PUBLISH_HELPER": str(HELPER), "PUBLISH_TEST_DIR": str(self.temp),
        }

    def bash(self, body):
        result = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", 'source "$PUBLISH_HELPER";\n'
             'if ! command -v sha256sum >/dev/null; then sha256sum() { shasum -a 256 "$@"; }; fi\n'
             + body],
            env=self.env, text=True, capture_output=True,
        )
        self.assertEqual(result.returncode, 0, result.stderr)
        return result.stdout.splitlines()

    def test_source_changes_only_rebuild_affected_services(self):
        paths = [
            ".dockerignore", "go.work", "go.work.sum", "api/gen/go/go.mod",
            "bff/go.mod", "bff/go.sum", "media/go.mod", "media/go.sum",
            "analyzer/pyproject.toml", "analyzer/analyzer/server.py", "web/index.html",
        ]
        paths.extend(f"deploy/Dockerfile.{service}" for service in ("media", "bff", "analyzer", "web"))
        for root in (self.temp / "current", self.temp / "release"):
            for path in paths:
                target = root / path
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text("original\n")

        shell = '''
current=$PUBLISH_TEST_DIR/current
release=$PUBLISH_TEST_DIR/release
refresh=${FORCE_REFRESH:-0}
running_image_id() { printf 'sha256:%s\n' "$1"; }
local_image_id() { running_image_id "${1#ding-butler-}"; }
plan_release_images
printf 'build=%s\n' "${build_services[*]-}"
'''
        self.assertEqual(self.bash(shell)[-1], "build=")
        (self.temp / "release/web/index.html").write_text("new web\n")
        self.assertEqual(self.bash(shell)[-1], "build=web")
        (self.temp / "release/api/gen/go/go.mod").write_text("new protobuf\n")
        self.assertEqual(self.bash(shell)[-1], "build=media bff web")
        self.env["FORCE_REFRESH"] = "1"
        self.assertEqual(self.bash(shell)[-1], "build=media bff analyzer web")

    def test_cached_base_skips_registry_and_missing_base_uses_fixed_digest(self):
        deploy = self.temp / "deploy"
        deploy.mkdir()
        (deploy / "base-image-digests.txt").write_text(
            "docker.io/library/alpine:3.21 sha256:" + "a" * 64 + "\n"
        )
        lines = self.bash('''
release=$PUBLISH_TEST_DIR
refresh=0
proxy_mode=direct
ref=docker.io/library/alpine:3.21
dockerhub_mirror=mirror.example.test
ghcr_mirror=
cache_hit=1
local_image_id() { [[ $cache_hit == 1 && $1 == localhost/ding-butler-base:sample ]]; }
docker() { printf 'docker %s\n' "$*"; }
timeout() { shift; "$@"; }
ensure_base_image "$ref" localhost/ding-butler-base:sample
printf 'without cache\n'
cache_hit=0
ensure_base_image "$ref" localhost/ding-butler-base:sample
''')
        self.assertEqual(lines, [
            "without cache",
            "docker image tag mirror.example.test/library/alpine@sha256:" + "a" * 64 +
            " localhost/ding-butler-base:sample",
        ])

    def test_mirror_failure_falls_back_to_the_same_official_digest(self):
        deploy = self.temp / "deploy"
        deploy.mkdir()
        digest = "sha256:" + "b" * 64
        (deploy / "base-image-digests.txt").write_text("docker.io/library/node:22-alpine " + digest + "\n")
        self.bash('''
release=$PUBLISH_TEST_DIR
refresh=0
proxy_mode=direct
dockerhub_mirror=mirror.example.test
ghcr_mirror=
local_image_id() { return 1; }
timeout() { shift; "$@"; }
docker() {
    printf '%s\n' "$*" >> "$PUBLISH_TEST_DIR/docker.log"
    [[ $1 != pull || $2 != mirror.example.test/* ]]
}
ensure_base_image docker.io/library/node:22-alpine localhost/ding-butler-base:sample
''')
        self.assertEqual((self.temp / "docker.log").read_text().splitlines(), [
            "pull mirror.example.test/library/node@" + digest,
            "pull docker.io/library/node@" + digest,
            "image tag docker.io/library/node@" + digest + " localhost/ding-butler-base:sample",
        ])

    def test_local_runtime_update_only_needs_go_and_node_builder_bases(self):
        self.env["PROJECT_ROOT"] = str(ROOT)
        lines = self.bash('''
release=$PROJECT_ROOT
build_services=(media bff analyzer web)
compose=/bin/echo
configure_image_build() { build_options=(--builder default); }
runtime_image() { return 0; }
ensure_base_image() { printf 'base=%s\n' "$1"; }
build_release_images
''')
        self.assertEqual([line for line in lines if line.startswith("base=")], [
            "base=docker.io/library/golang:1.26-alpine",
            "base=docker.io/library/golang:1.26-alpine",
            "base=docker.io/library/node:22-alpine",
        ])
        for service in ("MEDIA", "BFF", "ANALYZER", "WEB"):
            self.assertTrue(any(f"{service}_RUNTIME_IMAGE=localhost/" in line for line in lines))


if __name__ == "__main__":
    unittest.main()
