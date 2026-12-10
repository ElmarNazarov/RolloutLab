"""Tests for the spec gate (SD-07, SD-02). Run: python -m unittest scripts/spec/test_check.py"""

from __future__ import annotations

import json
import os
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check  # noqa: E402


class TestDeclared(unittest.TestCase):
    # SD-07: a test is matched by its declaration, not by a substring.
    def test_go_exact_name(self) -> None:
        src = "// TestDDLEffects is mentioned here\nfunc TestDDLEffectsSchemaQualified(t *testing.T) {}\n"
        self.assertFalse(check.test_declared(Path("x.go"), "TestDDLEffects", src))
        self.assertTrue(check.test_declared(Path("x.go"), "TestDDLEffectsSchemaQualified", src))
        self.assertTrue(check.test_declared(Path("x.go"), "TestSuite", "func (s *S) TestSuite() {}\n"))

    def test_rust_python_ts(self) -> None:
        self.assertTrue(check.test_declared(Path("a.rs"), "finds_safe", "#[test]\nfn finds_safe() {}\n"))
        self.assertFalse(check.test_declared(Path("a.rs"), "finds", "#[test]\nfn finds_safe() {}\n"))
        self.assertFalse(check.test_declared(Path("a.rs"), "gone", "// fn gone() {}\n"))
        self.assertTrue(check.test_declared(Path("t.py"), "test_a", "def test_a():\n    pass\n"))
        self.assertFalse(check.test_declared(Path("t.py"), "test_a", "def test_ab():\n    pass\n"))
        ts = 'it("renders a table, with headers", () => {})\n'
        self.assertTrue(check.test_declared(Path("u.test.tsx"), "renders a table, with headers", ts))
        self.assertFalse(check.test_declared(Path("u.test.tsx"), "renders a table", ts))

    def test_flow_list_quotes(self) -> None:
        self.assertEqual(check.split_flow('a::b, "c::d, e"'), ["a::b", " c::d, e"])


class TestMetaCheck(unittest.TestCase):
    base = {"$schema": check.META_2020_12, "$id": "https://x/s.json"}

    def test_valid(self) -> None:
        doc = dict(self.base, type="object", additionalProperties=False, required=["a"],
                   properties={"a": {"$ref": "#/$defs/n"}}, **{"$defs": {"n": {"type": ["string", "null"], "pattern": "^a$"}}})
        self.assertEqual(check.meta_check(doc), [])

    def test_invalid(self) -> None:
        cases = [
            {"type": "strin"},
            {"requird": ["a"]},
            {"pattern": "("},
            {"properties": {"a": {"$ref": "#/$defs/missing"}}},
            {"minLength": -1},
            {"required": ["a", "a"]},
            {"enum": []},
            {"type": "object", "additionalProperties": False, "properties": {}, "required": ["b"]},
        ]
        for c in cases:
            with self.subTest(c=c):
                self.assertNotEqual(check.meta_check(dict(self.base, **c)), [])
        self.assertNotEqual(check.meta_check({"$id": "x", "type": "object"}), [])

    def test_external_ref(self) -> None:
        doc = dict(self.base, properties={"a": {"$ref": "other.json"}})
        self.assertNotEqual(check.meta_check(doc, {"https://x/s.json"}), [])
        self.assertEqual(check.meta_check(doc, {"https://x/s.json", "https://x/other.json"}), [])


class TestStale(unittest.TestCase):
    # SD-07: evidence older than the source that produces it is stale.
    def test_stale_and_version(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "Cargo.toml").write_text('[workspace.package]\nversion = "0.2.0"\n', encoding="utf-8")
            (root / "res.json").write_text(json.dumps({"engine": "0.2.0"}), encoding="utf-8")
            (root / "src.rs").write_text("fn main() {}\n", encoding="utf-8")
            os.utime(root / "src.rs", (1000, 1000))
            os.utime(root / "res.json", (2000, 2000))
            old_root = check.ROOT
            check.ROOT = root
            try:
                errs: list[str] = []
                check.check_stale(errs, {"res.json": ["src.rs"]})
                self.assertEqual(errs, [])
                os.utime(root / "src.rs", (3000, 3000))
                check.check_stale(errs, {"res.json": ["src.rs"]})
                self.assertTrue(any("stale" in e for e in errs), errs)
                errs = []
                (root / "res.json").write_text(json.dumps({"engine": "0.1.0"}), encoding="utf-8")
                check.check_stale(errs, {"res.json": []})
                self.assertTrue(any("engine" in e for e in errs), errs)
            finally:
                check.ROOT = old_root

    # SD-07: a change anywhere in a producer directory (the planner library, not only the bench
    # harness) makes the evidence stale, and a result without an engine version is rejected.
    def test_stale_directory_and_missing_engine(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "Cargo.toml").write_text('[workspace.package]\nversion = "0.2.0"\n', encoding="utf-8")
            (root / "res.json").write_text(json.dumps({"engine": "0.2.0"}), encoding="utf-8")
            lib = root / "lib" / "src" / "deep"
            lib.mkdir(parents=True)
            (lib / "a.rs").write_text("fn a() {}\n", encoding="utf-8")
            os.utime(lib / "a.rs", (1000, 1000))
            os.utime(root / "res.json", (2000, 2000))
            old_root = check.ROOT
            check.ROOT = root
            try:
                errs: list[str] = []
                check.check_stale(errs, {"res.json": ["lib/src"]})
                self.assertEqual(errs, [])
                os.utime(lib / "a.rs", (3000, 3000))
                check.check_stale(errs, {"res.json": ["lib/src"]})
                self.assertTrue(any("stale" in e and "lib/src" in e for e in errs), errs)
                errs = []
                (root / "res.json").write_text(json.dumps({"p95": 1}), encoding="utf-8")
                check.check_stale(errs, {"res.json": []})
                self.assertTrue(any("engine" in e for e in errs), errs)
            finally:
                check.ROOT = old_root

    # SD-07: every recorded evidence file names the command that actually rewrites it, so following
    # the remediation clears the problem (`just bench` does not write the NFR-02 result).
    def test_regeneration_command_per_evidence(self) -> None:
        for result in check.EVIDENCE:
            self.assertIn(result, check.REGENERATE, result)
        self.assertEqual(check.REGENERATE["benchmarks/results/rolloutbench-model-v0.json"], "just bench")
        self.assertEqual(check.REGENERATE["benchmarks/results/nfr02-planner-p95.json"], "just bench-nfr02")
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root / "Cargo.toml").write_text('[workspace.package]\nversion = "0.2.0"\n', encoding="utf-8")
            res = root / "benchmarks" / "results" / "nfr02-planner-p95.json"
            res.parent.mkdir(parents=True)
            res.write_text(json.dumps({"engine": "0.2.0"}), encoding="utf-8")
            (root / "src.rs").write_text("fn main() {}\n", encoding="utf-8")
            os.utime(res, (1000, 1000))
            os.utime(root / "src.rs", (3000, 3000))
            old_root = check.ROOT
            check.ROOT = root
            try:
                errs: list[str] = []
                check.check_stale(errs, {"benchmarks/results/nfr02-planner-p95.json": ["src.rs"]})
                self.assertTrue(any("stale" in e and "just bench-nfr02" in e for e in errs), errs)
            finally:
                check.ROOT = old_root


if __name__ == "__main__":
    unittest.main()
