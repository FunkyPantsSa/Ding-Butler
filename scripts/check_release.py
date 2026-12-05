#!/usr/bin/env python3
"""Check publishable files without printing matched secrets. Requires Python 3.9+ and Git.

The default checks the working tree and staged changes; --staged checks staged
changes only. This is a local heuristic check, not a scan of Git history.
"""
from __future__ import annotations

import argparse
import ipaddress
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile


MAX_BYTES = 10 * 1024 * 1024
PRIVATE_NETS = tuple(ipaddress.ip_network(n) for n in (
    (0x0A000000, 8), (0xAC100000, 12), (0xC0A80000, 16), (0xA9FE0000, 16),
))
IPV4 = re.compile(r"(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?![\w.])")
SECRET_PATTERNS = (
    ("private key", re.compile(r"-----BEGIN (?:(?:[A-Z0-9]+ )?PRIVATE KEY|PGP PRIVATE KEY BLOCK)-----")),
    ("cloud access token", re.compile(
        r"\b(?:AKIA|ASIA)[A-Z0-9]{16}\b|\bgh[pousr]_[A-Za-z0-9]{30,}"
        r"|\bgithub_pat_[A-Za-z0-9_]{30,}|\bxox[baprs]-[A-Za-z0-9-]{20,}"
        r"|\bsk-(?:proj-|svcacct-)?[A-Za-z0-9_-]{32,}")),
    ("URL with credentials", re.compile(
        r"\b[a-z][a-z0-9+.-]*://[^\s/<>\"'`]+:[^\s/<>\"'`]+@", re.I)),
    ("JWT token", re.compile(r"\beyJ[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,}\b")),
    ("camera device identifier", re.compile(r"\bmi_\d{6,}\b")),
)
ENV_SECRET = re.compile(
    r"^\s*(?:export\s+)?(?P<name>[A-Z][A-Z0-9_]*)\s*(?P<separator>[=:])\s*"
    r"(?P<value>\"[^\"\r\n]*\"|'[^'\r\n]*'|[^\s#\"'(){}]+)\s*(?:#.*)?$")
FIELD_REFERENCE = re.compile(r"[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)+,")
QUOTED_SECRET = re.compile(
    r"(?:^|[{,;])\s*(?:(?:const|let|var)\s+)?[\"']?"
    r"(?P<name>[A-Za-z_][A-Za-z0-9_-]*)[\"']?\s*(?::=|=|:)\s*"
    r"[\"'](?P<value>[^\"'\r\n]*)[\"']")
SENSITIVE_NAME = re.compile(r"password|passwd|secret|token|api_?key|access_?key", re.I)
# Match password aliases as words, not the "pass" inside bypass or compass.
PASS_ALIAS = re.compile(r"(?:^|[_-])pass(?:$|[_-])", re.I)
CAMEL_PASS_ALIAS = re.compile(r"(?<=[a-z0-9])Pass$")
YAML_SECRET = re.compile(
    r"^\s*(?:-\s+)?[\"']?(?P<name>[A-Za-z_][A-Za-z0-9_-]*)[\"']?\s*:\s*"
    r"(?P<value>\"[^\"\r\n]*\"|'[^'\r\n]*'|[^\s#\"'(){}]+)\s*(?:#.*)?$")
ARTIFACT_SUFFIXES = {
    ".db", ".sqlite", ".sqlite3", ".rdb", ".aof", ".dump", ".pem", ".key",
    ".p12", ".pfx", ".jks", ".onnx", ".pt", ".pth", ".ckpt", ".safetensors",
    ".tflite", ".exe", ".dll", ".so", ".dylib", ".pyc", ".log",
    ".mp4", ".mov", ".mkv", ".avi", ".zip", ".tar", ".gz", ".tgz", ".7z",
}
PRIVATE_DIRS = {"data", "node_modules", ".venv", "venv", "__pycache__", ".pytest_cache"}
BINARY_MAGIC = (b"\x7fELF", b"MZ", b"\xfe\xed\xfa\xce", b"\xce\xfa\xed\xfe",
                b"\xfe\xed\xfa\xcf", b"\xcf\xfa\xed\xfe", b"\xca\xfe\xba\xbe")


def placeholder(value: str) -> bool:
    value = value.strip().strip("\"'").strip()
    low = value.lower()
    return (not value or value.startswith(("${", "<")) or
            low.startswith(("change-me", "replace-me", "your-", "your_", "example-", "test-")) or
            low in {"secret", "password", "session", "live", "media-secret", "live-secret",
                    "service-secret", "wrong-secret", "private-status", "null", "none", "true", "false"})


def sensitive_name(name: str) -> bool:
    return bool(SENSITIVE_NAME.search(name) or PASS_ALIAS.search(name) or
                CAMEL_PASS_ALIAS.search(name))


def forbidden_path(path: str) -> bool:
    p = Path(path)
    name = p.name.lower()
    example = name.endswith(".example")
    return (bool(set(p.parts) & PRIVATE_DIRS) or
            p.parts[0] in {"bin", "dist"} or tuple(p.parts[:2]) == ("web", "dist") or
            (not example and (name == ".env" or name.startswith(".env.") or ".env" in p.suffixes)) or
            name.startswith(("mi_creds", "mi_devices", "id_rsa", "id_ed25519")) or
            "credentials" in name and name.endswith(".json") or
            p.suffix.lower() in ARTIFACT_SUFFIXES or
            bool(re.search(r"\.(?:db|sqlite3?)-(?:wal|shm|journal)$", name)) or
            name in {".ds_store", "thumbs.db", "go2rtc.yaml", "go2rtc.yml"})


def scan_content(path: str, data: bytes) -> set[tuple[int, str]]:
    findings: set[tuple[int, str]] = set()
    if len(data) > MAX_BYTES:
        findings.add((0, "file exceeds 10 MiB; review before publishing"))
    if data.startswith(BINARY_MAGIC):
        findings.add((0, "compiled executable or library"))
    if b"\x00" in data:
        if Path(path).suffix.lower() not in {".png", ".jpg", ".jpeg", ".gif", ".webp", ".ico", ".woff", ".woff2"} and not data.startswith(BINARY_MAGIC):
            findings.add((0, "unrecognized binary; review before publishing"))
        return findings
    try:
        body = data.decode("utf-8-sig")
    except UnicodeDecodeError:
        findings.add((0, "unrecognized binary; review before publishing"))
        return findings
    yaml_file = Path(path).suffix.lower() in {".yaml", ".yml"}
    for number, line in enumerate(body.splitlines(), 1):
        for category, pattern in SECRET_PATTERNS:
            for match in pattern.finditer(line):
                if category == "URL with credentials":
                    userinfo = match.group().split("://", 1)[1][:-1]
                    if "${" in userinfo or all(placeholder(part) for part in userinfo.split(":", 1)):
                        continue
                findings.add((number, category))
        for match in IPV4.finditer(line):
            try:
                address = ipaddress.ip_address(match.group())
            except ValueError:
                continue
            if any(address in network for network in PRIVATE_NETS):
                findings.add((number, "private network address"))
        match = ENV_SECRET.match(line)
        if match and sensitive_name(match["name"]):
            # Field: request.Value, is a code expression; ENV and YAML values remain literal.
            reference = (not yaml_file and match["separator"] == ":" and
                         FIELD_REFERENCE.fullmatch(match["value"]))
            if not reference and not placeholder(match["value"]):
                findings.add((number, "literal credential assignment"))
        for match in QUOTED_SECRET.finditer(line):
            if sensitive_name(match["name"]) and not placeholder(match["value"]):
                findings.add((number, "literal credential assignment"))
        if yaml_file:
            match = YAML_SECRET.match(line)
            if match and sensitive_name(match["name"]) and not placeholder(match["value"]):
                findings.add((number, "literal credential assignment"))
    return findings


def git(args: list[str], root: Path, git_dir: str | None = None, check: bool = True) -> subprocess.CompletedProcess:
    command = ["git", "-c", "core.excludesFile=" + os.devnull]
    if git_dir:
        command += ["--git-dir=" + git_dir, "--work-tree=" + str(root)]
    return subprocess.run(command + args, cwd=root, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE, check=check)


def paths(output: bytes) -> list[str]:
    return [os.fsdecode(p) for p in output.split(b"\x00") if p]


def run(root: Path, staged: bool) -> int:
    if not root.is_dir():
        raise ValueError("root directory does not exist")
    probe = git(["rev-parse", "--show-toplevel"], root, check=False)
    repository = probe.returncode == 0 and Path(os.fsdecode(probe.stdout).strip()).resolve() == root
    if staged and not repository:
        raise ValueError("--staged requires a Git repository at --root")
    with tempfile.TemporaryDirectory(prefix="ding-butler-release-") as temp:
        git_dir = None
        if not repository:
            git_dir = temp
            git(["init", "--bare", "--quiet", temp], root)
        candidates = [] if staged else paths(git(
            ["ls-files", "--cached", "--others", "--exclude-standard", "-z"], root, git_dir).stdout)
        staged_paths = paths(git(["diff", "--cached", "--name-only", "--diff-filter=ACMRT", "-z"], root).stdout) if repository else []
        findings: set[tuple[str, int, str, str]] = set()
        scanned = 0
        for source, entries in (("worktree", sorted(set(candidates))), ("index", staged_paths)):
            for name in entries:
                if forbidden_path(name):
                    findings.add((name, 0, source, "private data or generated artifact must not be published"))
                path = root / name
                if source == "worktree":
                    if path.is_symlink():
                        findings.add((name, 0, source, "symbolic link; review its target before publishing"))
                        continue
                    if not path.exists():
                        continue
                    if not path.is_file():
                        findings.add((name, 0, source, "nested repository or non-file entry"))
                        continue
                    if path.stat().st_size > MAX_BYTES:
                        findings.add((name, 0, source, "file exceeds 10 MiB; review before publishing"))
                        continue
                    data = path.read_bytes()
                else:
                    entry = git(["ls-files", "--stage", "--", name], root).stdout
                    if entry.startswith((b"120000 ", b"160000 ")):
                        findings.add((name, 0, source, "symbolic link or submodule; review before publishing"))
                        continue
                    if int(git(["cat-file", "-s", ":" + name], root).stdout) > MAX_BYTES:
                        findings.add((name, 0, source, "file exceeds 10 MiB; review before publishing"))
                        continue
                    data = git(["show", ":" + name], root).stdout
                scanned += 1
                for line, category in scan_content(name, data):
                    findings.add((name, line, source, category))
        for name, line, source, category in sorted(findings):
            # repr prevents filenames with control characters from altering output.
            location = repr(name) + (":" + str(line) if line else "")
            print(f"FAIL {location} [{source}]: {category}")
        print(f"Checked {scanned} file versions ({'staged changes' if staged else 'publishable worktree and staged changes'}).")
        print("Scope: heuristic checks; ignored local files and Git history are not scanned.")
        if findings:
            print(f"Release check failed: {len(findings)} finding(s). Matched values are never printed.")
            return 1
        print("Release check passed.")
        return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parent.parent)
    parser.add_argument("--staged", action="store_true", help="check the actual staged changes only")
    args = parser.parse_args()
    try:
        return run(args.root.resolve(), args.staged)
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        # Do not echo subprocess stderr or file contents, which may contain secrets.
        print(f"Release check could not complete ({type(exc).__name__}). Check the root, Git installation and readable files.", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
