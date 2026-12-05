#!/usr/bin/env python3
"""Check publishable files without printing matched secrets. Requires Python 3.9+ and Git.

The default checks publishable working files and the complete index; --staged
checks the complete index snapshot. --history REVISION scans every file version
reachable in that revision range, including files removed by a later commit.
Matched values are never printed. Ignored local files are left untouched.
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
GO_CONCAT_REFERENCE = re.compile(r"`\s*\+\s*[A-Za-z_]\w*(?:\.[A-Za-z_]\w*)*\s*\+\s*`")
QUOTED_SECRET = re.compile(
    r"(?:^|[{,;])\s*(?:(?:const|let|var)\s+)?(?P<name_quote>[\"']?)"
    r"(?P<name>[A-Za-z_][A-Za-z0-9_-]*)(?P=name_quote)\s*(?::=|=|:)\s*"
    r"(?P<value_quote>[\"'])(?P<value>[^\"'\r\n]*)(?P=value_quote)")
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
PRIVATE_DIRS = {
    "data", "logs", "node_modules", ".venv", "venv", "__pycache__",
    ".pytest_cache", ".mypy_cache", ".ruff_cache", ".gocache", "appendonlydir",
}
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
            name.startswith("cookies") and name.endswith(".txt") or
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
                    parts = userinfo.split(":", 1)
                    if ("${" in userinfo or all(placeholder(part) for part in parts) or
                            all(part and set(part) == {"*"} for part in parts)):
                        continue
                    # xiaomi URL userinfo is account:region, not account:password.
                    # Only permit a placeholder account; real account IDs stay blocked.
                    if (match.group().lower().startswith("xiaomi://") and
                            placeholder(parts[0]) and parts[1] in {"cn", "de", "i2", "ru", "sg", "us"}):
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
            # A Go raw JSON string can interpolate a variable between backticks.
            # That complete reference expression is not a hard-coded credential.
            reference = (Path(path).suffix.lower() == ".go" and
                         GO_CONCAT_REFERENCE.fullmatch(match["value"]))
            if sensitive_name(match["name"]) and not reference and not placeholder(match["value"]):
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
        # Check every indexed file, not only the delta against HEAD: force-added
        # private files must stay blocked even after an earlier local commit.
        staged_paths = paths(git(["ls-files", "--cached", "-z"], root).stdout) if repository else []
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
        print(f"Checked {scanned} file versions ({'complete index' if staged else 'publishable worktree and complete index'}).")
        print("Scope: heuristic checks; ignored local files are excluded. Use --history for committed history.")
        if findings:
            print(f"Release check failed: {len(findings)} finding(s). Matched values are never printed.")
            return 1
        print("Release check passed.")
        return 0


def scan_history(root: Path, revision: str) -> int:
    """Scan distinct path/blob versions in all selected commit trees, not just HEAD."""
    probe = git(["rev-parse", "--show-toplevel"], root, check=False)
    if probe.returncode != 0 or Path(os.fsdecode(probe.stdout).strip()).resolve() != root:
        raise ValueError("--history requires a Git repository at --root")
    commits = git(["rev-list", "--end-of-options", revision, "--"], root).stdout.splitlines()
    entries: set[tuple[bytes, bytes, bytes, str]] = set()
    for commit in commits:
        tree = git(["ls-tree", "-r", "-z", commit.decode("ascii")], root).stdout
        for record in tree.split(b"\x00"):
            if record:
                metadata, name = record.split(b"\t", 1)
                mode, kind, oid = metadata.split()
                entries.add((mode, kind, oid, os.fsdecode(name)))
    findings: set[tuple[str, int, str]] = set()
    blobs: dict[bytes, bytes | None] = {}
    for mode, kind, oid, name in sorted(entries):
        if forbidden_path(name):
            findings.add((name, 0, "private data or generated artifact must not be published"))
        if kind != b"blob" or mode == b"120000":
            findings.add((name, 0, "symbolic link or submodule; review before publishing"))
            continue
        if oid not in blobs:
            object_id = oid.decode("ascii")
            size = int(git(["cat-file", "-s", object_id], root).stdout)
            blobs[oid] = None if size > MAX_BYTES else git(["cat-file", "blob", object_id], root).stdout
        data = blobs[oid]
        if data is None:
            findings.add((name, 0, "file exceeds 10 MiB; review before publishing"))
        else:
            for line, category in scan_content(name, data):
                findings.add((name, line, category))
    for name, line, category in sorted(findings):
        location = repr(name) + (":" + str(line) if line else "")
        print(f"FAIL {location} [history]: {category}")
    print(f"Checked {len(entries)} file versions across {len(commits)} commit(s).")
    print("Scope: selected committed history; working files and ignored local files are untouched.")
    if findings:
        print(f"Release check failed: {len(findings)} finding(s). Matched values are never printed.")
        return 1
    print("Release check passed.")
    return 0


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--root", type=Path, default=Path(__file__).resolve().parent.parent)
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--staged", action="store_true", help="check the complete index snapshot")
    mode.add_argument("--history", metavar="REVISION", help="check all file versions in a commit or revision range")
    args = parser.parse_args()
    try:
        if args.history:
            return scan_history(args.root.resolve(), args.history)
        return run(args.root.resolve(), args.staged)
    except (OSError, ValueError, subprocess.CalledProcessError) as exc:
        # Do not echo subprocess stderr or file contents, which may contain secrets.
        print(f"Release check could not complete ({type(exc).__name__}). Check the root, Git installation and readable files.", file=sys.stderr)
        return 2


if __name__ == "__main__":
    raise SystemExit(main())
