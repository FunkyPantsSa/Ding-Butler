import runpy
from pathlib import Path


ROOT = Path(__file__).resolve().parents[2]
fix_imports = runpy.run_path(str(ROOT / "scripts" / "fix_py_proto_imports.py"))["fix_imports"]


def test_proto_import_repair_is_idempotent():
    for package in ("common", "analyzer", "media"):
        for statement in ("from", "import"):
            for prefixes in range(4):
                original = f"{statement} {'analyzer.pb.' * prefixes}{package}.v1.module"
                expected = f"{statement} analyzer.pb.{package}.v1.module"
                assert fix_imports(original) == expected
                assert fix_imports(fix_imports(original)) == expected
    unrelated = "from analyzer.pb import something\nfrom google.protobuf import descriptor\n"
    assert fix_imports(unrelated) == unrelated


def test_generated_imports_stay_normalized():
    for source in (ROOT / "analyzer" / "analyzer" / "pb").rglob("*.py"):
        text = source.read_text(encoding="utf-8")
        assert fix_imports(text) == text, f"Unnormalized imports in {source}"
