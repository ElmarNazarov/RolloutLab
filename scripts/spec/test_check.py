"""Tests for the spec gate (SD-02, SD-07, SD-09, SD-12). Run: python -m unittest scripts/spec/test_check.py

Needs the pinned jsonschema of scripts/spec/requirements.txt (the rl-spec image and CI install it)."""

from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

sys.path.insert(0, str(Path(__file__).resolve().parent))
import check  # noqa: E402
import extract_requirements  # noqa: E402

# Tests build temporary repositories: a GIT_DIR/GIT_WORK_TREE pointing at the real checkout (as in
# the containerised spec run of a worktree) would make git answer for the wrong repository.
for _var in ("GIT_DIR", "GIT_WORK_TREE"):
    os.environ.pop(_var, None)
# Tests build their own internal documents (fixtures in temporary directories): a real internal
# clone named by RL_INTERNAL_DIR must not leak into them.
os.environ.pop(check.INTERNAL_ENV, None)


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

    # A notes string missing its closing quote parsed silently before; it is now an error.
    def test_unterminated_quote_rejected(self) -> None:
        text = 'entries:\n  RL-FR-01:\n    notes: "open\n    review: "closed"\n    gaps: ["a, b", c]\n'
        errs = check.check_quoting(text)
        self.assertEqual(len(errs), 1, errs)
        self.assertIn("RL-FR-01", errs[0])
        self.assertEqual(check.check_quoting('entries:\n  SD-01:\n    gaps: ["x", "y]\n'), ["SD-01: gaps has an unterminated double quote"])

    def test_flow_list_quotes(self) -> None:
        self.assertEqual(check.split_flow('a::b, "c::d, e"'), ["a::b", " c::d, e"])


class TestMetaCheck(unittest.TestCase):
    # SD-07: full Draft 2020-12 meta validation (jsonschema) plus lints the meta-schema allows.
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

    # Cases the former stdlib approximation accepted: the real meta-schema rejects them.
    def test_full_meta_validation(self) -> None:
        cases = [
            {"properties": {"a": {"minimum": "1"}}},
            {"dependentRequired": {"a": [1]}},
            {"$defs": {"x": {"items": [{"type": "string"}]}}},
            {"format": 5},
            {"if": 3},
        ]
        for c in cases:
            with self.subTest(c=c):
                self.assertNotEqual(check.meta_check(dict(self.base, **c)), [])

    def test_external_ref(self) -> None:
        doc = dict(self.base, properties={"a": {"$ref": "other.json"}})
        reg = check.referencing.Registry().with_resource(
            "https://x/s.json", check.referencing.Resource.from_contents(doc, default_specification=check.referencing.jsonschema.DRAFT202012))
        self.assertNotEqual(check.meta_check(doc, reg), [])
        other = {"$schema": check.META_2020_12, "$id": "https://x/other.json", "type": "string"}
        reg = reg.with_resource("https://x/other.json", check.referencing.Resource.from_contents(other))
        self.assertEqual(check.meta_check(doc, reg), [])

    # SD-07: without the pinned package the gate fails with an instruction, never passes silently.
    def test_missing_jsonschema_is_a_clear_error(self) -> None:
        with mock.patch.object(check, "jsonschema", None):
            errs: list[str] = []
            check.check_schemas(errs)
            self.assertEqual(len(errs), 1)
            self.assertIn("pip install --require-hashes -r scripts/spec/requirements.txt", errs[0])
            self.assertIn("jsonschema", check.meta_check({})[0])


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


class TempRoot:
    """A temporary repository root for check.ROOT (restored on exit)."""

    def __enter__(self) -> Path:
        self._d = tempfile.TemporaryDirectory()
        self.root = Path(self._d.name)
        self._old = check.ROOT
        check.ROOT = self.root
        return self.root

    def __exit__(self, *exc: object) -> None:
        check.ROOT = self._old
        self._d.cleanup()


class TestLifecycle(unittest.TestCase):
    # SD-09, Master §16.3: planned, specified, ready, implemented, verified, accepted, blocked.
    def test_unknown_status_rejected(self) -> None:
        for st in ("partial", "awaiting-owner", "done", ""):
            with self.subTest(st=st):
                errs = check.check_lifecycle("RL-FR-01", {"status": st, "tests": ["a::b"]})
                self.assertTrue(any("invalid status" in e for e in errs), errs)

    def test_verified_needs_tests_and_no_gaps(self) -> None:
        self.assertEqual(check.check_lifecycle("RL-FR-01", {"status": "verified", "tests": ["a::b"]}), [])
        self.assertTrue(check.check_lifecycle("SD-06", {"status": "verified", "artifacts": ["x"]}))
        self.assertTrue(check.check_lifecycle("RL-FR-01", {"status": "verified", "tests": ["a::b"], "gaps": ["g"]}))
        self.assertTrue(check.check_lifecycle("RL-FR-01", {"status": "accepted", "tests": ["a::b"], "gaps": ["g"]}))

    def test_open_statuses_list_gaps(self) -> None:
        for st in ("planned", "specified", "ready", "blocked"):
            with self.subTest(st=st):
                self.assertTrue(check.check_lifecycle("SD-08", {"status": st}))
                self.assertEqual(check.check_lifecycle("SD-08", {"status": st, "gaps": ["why"]}), [])
        self.assertEqual(check.check_lifecycle("SD-03", {"status": "implemented", "gaps": ["g"]}), [])
        self.assertEqual(check.check_lifecycle("SD-03", {"status": "implemented"}), [])


class TestLinks(unittest.TestCase):
    # SD-02, Master §16.3: ID -> feature -> task -> test -> PR -> release.
    def setUp(self) -> None:
        self._tmp = TempRoot()
        self.root = self._tmp.__enter__()
        f = self.root / "specs" / "004-cluster-lab"
        f.mkdir(parents=True)
        (f / "tasks.md").write_text("| # | Task | Tests |\n|---|---|---|\n| T1 | a | x |\n| T5b | b | y |\n", encoding="utf-8")
        g = self.root / "specs" / "008-oss"
        g.mkdir()
        (g / "tasks.md").write_text("- [x] T3 model expectations\n- [ ] T7 interviews\n", encoding="utf-8")

    def tearDown(self) -> None:
        self._tmp.__exit__()

    def links(self, e: dict[str, object], tags: set[str] | None = None) -> list[str]:
        return check.check_links("RL-FR-35", e, check.feature_dirs(), {"v0.1.0", "v0.1.1"} if tags is None else tags)

    def test_valid_links(self) -> None:
        e = {"features": ["004-cluster-lab", "008-oss"], "tasks": ["T-004-01", "T-004-05b", "T-008-03"],
             "prs": ["21", "31"], "releases": ["v0.1.1"]}
        self.assertEqual(self.links(e), [])

    def test_invalid_links(self) -> None:
        cases = [
            ({"features": ["009-missing"]}, "not a specs/NNN-name folder"),
            ({"features": ["004-cluster-lab"], "tasks": ["T-004-09"]}, "not in specs/004-cluster-lab/tasks.md"),
            ({"features": ["004-cluster-lab"], "tasks": ["T-008-03"]}, "does not list"),
            ({"features": ["004-cluster-lab"], "tasks": ["T5b"]}, "must be T-NNN-XX"),
            ({"prs": ["#21"]}, "positive integer"),
            ({"prs": ["0"]}, "positive integer"),
            ({"releases": ["v9.9.9"]}, "not a git tag"),
        ]
        for e, msg in cases:
            with self.subTest(e=e):
                errs = self.links(e)
                self.assertTrue(any(msg in x for x in errs), errs)

    # Feature folders written later (another branch) are accepted as soon as they exist.
    def test_feature_added_later(self) -> None:
        e = {"features": ["009-sdd-lifecycle"], "tasks": ["T-009-01"]}
        self.assertTrue(self.links(e))
        f = self.root / "specs" / "009-sdd-lifecycle"
        f.mkdir()
        (f / "tasks.md").write_text("| T-009-01 | lifecycle | t |\n", encoding="utf-8")
        self.assertEqual(self.links(e), [])

    def test_task_ref_and_set_fields(self) -> None:
        self.assertEqual(check.task_ref("004-cluster-lab", "T5b"), "T-004-05b")
        self.assertEqual(check.task_ref("004-cluster-lab", "T12"), "T-004-12")
        text = "entries:\n  RL-FR-01:\n    status: verified\n    tests: [a::b]\n  RL-FR-02:\n    status: implemented\n"
        out = check.set_entry_fields(text, "RL-FR-01", {"prs": [3, 12], "releases": ["v0.1.0"], "tasks": []})
        e = check.parse_traceability(out)
        self.assertEqual(e["RL-FR-01"]["prs"], ["3", "12"])
        self.assertEqual(e["RL-FR-01"]["releases"], ["v0.1.0"])
        self.assertNotIn("tasks", e["RL-FR-01"])
        self.assertEqual(e["RL-FR-02"], {"status": "implemented"})
        again = check.set_entry_fields(out, "RL-FR-01", {"prs": [3]})
        self.assertEqual(check.parse_traceability(again)["RL-FR-01"]["prs"], ["3"])


SCHEMA = Path(__file__).resolve().parents[2] / "docs" / "approvals" / "approval.schema.json"


class TestApprovals(unittest.TestCase):
    # SD-07, SD-12: approval records, unapproved changes, accepted entries need a matching record.
    def setUp(self) -> None:
        self._tmp = TempRoot()
        self.root = self._tmp.__enter__()
        # The internal documents live in <root>/.internal (the default RL_INTERNAL_DIR).
        self.internal = self.root / ".internal"
        (self.internal / ".specify" / "memory").mkdir(parents=True)
        (self.internal / ".specify" / "memory" / "constitution.md").write_text("# Constitution\n", encoding="utf-8")
        (self.internal / "docs" / "specifications").mkdir(parents=True)
        (self.internal / "docs" / "specifications" / "technical-specification.md").write_text("# Master\n", encoding="utf-8")
        (self.internal / "docs" / "rfcs").mkdir(parents=True)
        (self.internal / "docs" / "rfcs" / "0001-x.md").write_text("# RFC\n\n- Status: Proposed\n", encoding="utf-8")
        (self.root / "docs" / "approvals").mkdir(parents=True)
        shutil.copy(SCHEMA, self.root / "docs" / "approvals" / "approval.schema.json")
        self.tr = {"RL-FR-01": {"status": "verified", "tests": ["a::b"]}}

    def tearDown(self) -> None:
        self._tmp.__exit__()

    def record(self, rid: str, subject: str, revision: str, **kw: str) -> None:
        fields = {"id": rid, "subject": f"[{subject}]", "revision": revision, "approver": "owner-login",
                  "role": "owner", "decision": "approved", "date": "2026-12-24", **kw}
        text = "".join(f"{k}: {v}\n" for k, v in fields.items())
        (self.root / "docs" / "approvals" / f"{rid}.yaml").write_text(text, encoding="utf-8")

    def run_check(self) -> tuple[list[str], list[str]]:
        recs, errs = check.load_approvals()
        a_errs, warns = check.check_approvals(recs, self.tr)
        return errs + a_errs, warns

    def test_no_records_warns_only(self) -> None:
        errs, warns = self.run_check()
        self.assertEqual(errs, [])
        self.assertEqual(len(warns), 3)
        self.assertEqual(sum("awaiting approval" in w for w in warns), 2, warns)
        self.assertTrue(any("rfc-0001" in w and "proposed" in w for w in warns), warns)

    def test_approved_document_then_changed(self) -> None:
        digest = check.current_digest("constitution", self.tr)
        self.record("APR-0001", "constitution", digest)
        errs, warns = self.run_check()
        self.assertEqual(errs, [])
        self.assertEqual(len(warns), 2)  # master still awaiting, RFC proposed
        (self.internal / ".specify" / "memory" / "constitution.md").write_text("# Constitution\nchanged\n", encoding="utf-8")
        errs, _ = self.run_check()
        self.assertTrue(any("unapproved change" in e and "constitution" in e for e in errs), errs)

    def test_line_endings_do_not_change_the_digest(self) -> None:
        digest = check.current_digest("master", self.tr)
        (self.internal / "docs" / "specifications" / "technical-specification.md").write_bytes(b"# Master\r\n")
        self.assertEqual(check.current_digest("master", self.tr), digest)

    def test_rejected_and_owner_only(self) -> None:
        self.record("APR-0001", "master", check.current_digest("master", self.tr), decision="rejected")
        self.record("APR-0002", "constitution", check.current_digest("constitution", self.tr), role="maintainer")
        errs, warns = self.run_check()
        self.assertTrue(any("only be approved by the owner" in e for e in errs), errs)
        self.assertTrue(any("rejected" in w for w in warns), warns)

    def test_accepted_entry_needs_matching_record(self) -> None:
        self.tr["RL-FR-01"]["status"] = "accepted"
        errs, _ = self.run_check()
        self.assertTrue(any("RL-FR-01" in e and "awaiting approval" in e for e in errs), errs)
        self.record("APR-0001", "RL-FR-01", check.entry_digest(self.tr["RL-FR-01"]), role="maintainer")
        errs, _ = self.run_check()
        self.assertEqual(errs, [])
        self.tr["RL-FR-01"]["tests"] = ["a::b", "c::d"]
        errs, _ = self.run_check()
        self.assertTrue(any("RL-FR-01" in e and "unapproved change" in e for e in errs), errs)

    def test_status_change_keeps_entry_digest(self) -> None:
        d = check.entry_digest({"status": "verified", "tests": ["a::b"]})
        self.assertEqual(d, check.entry_digest({"status": "accepted", "tests": ["a::b"]}))
        self.assertNotEqual(d, check.entry_digest({"status": "accepted", "tests": ["a::c"]}))

    def test_rfc_marked_accepted_needs_record(self) -> None:
        (self.internal / "docs" / "rfcs" / "0001-x.md").write_text("# RFC\n\n- Status: Accepted\n", encoding="utf-8")
        errs, _ = self.run_check()
        self.assertTrue(any("rfc-0001" in e for e in errs), errs)
        self.record("APR-0001", "rfc-0001", check.current_digest("rfc-0001", self.tr))
        errs, _ = self.run_check()
        self.assertEqual(errs, [])

    def test_invalid_records(self) -> None:
        good = check.current_digest("master", self.tr)
        cases = [
            ("APR-0001", {"decision": "maybe"}),
            ("APR-0001", {"approver": "-bad-"}),
            ("APR-0001", {"revision": "sha256:abc"}),
            ("APR-0001", {"date": "24.12.2026"}),
            ("APR-0001", {"extra": "x"}),
            ("APR-0009", {"id": "APR-0001"}),
            ("APR-0001", {"signature": "docs/approvals/missing.sig"}),
        ]
        for name, kw in cases:
            with self.subTest(kw=kw):
                for f in (self.root / "docs" / "approvals").glob("*.yaml"):
                    f.unlink()
                fields = {"id": name, **{k: v for k, v in kw.items() if k == "id"}}
                self.record(name, "master", kw.get("revision", good), **{k: v for k, v in kw.items() if k not in ("id", "revision")})
                if "id" in kw:
                    p = self.root / "docs" / "approvals" / f"{name}.yaml"
                    p.write_text(p.read_text(encoding="utf-8").replace(f"id: {name}", f"id: {fields['id']}"), encoding="utf-8")
                _, errs = check.load_approvals()
                self.assertTrue(errs, kw)
        for f in (self.root / "docs" / "approvals").glob("*.yaml"):
            f.unlink()
        self.record("APR-0001", "master, constitution", good)
        _, errs = check.load_approvals()
        self.assertTrue(any("exactly one subject" in e for e in errs), errs)

    # A commit revision approves the subject's content at that commit; a document's commit is found
    # in the internal clone's history.
    def test_commit_revision(self) -> None:
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        with mock.patch.dict(os.environ, env, clear=True):
            def git(*a: str) -> str:
                return subprocess.run(["git", "-c", "user.name=t", "-c", "user.email=t@t", *a], cwd=self.internal,
                                      capture_output=True, text=True, check=True).stdout
            try:
                git("init", "-q")
                git("add", "-A")
                git("commit", "-q", "-m", "x")
            except (OSError, subprocess.CalledProcessError):
                self.skipTest("git unavailable")
            sha = git("rev-parse", "HEAD").strip()
            self.record("APR-0001", "master, constitution", f"commit:{sha}")
            errs, warns = self.run_check()
            self.assertEqual(errs, [])
            self.assertFalse([w for w in warns if "awaiting approval" in w], warns)
            (self.internal / "docs" / "specifications" / "technical-specification.md").write_text("# Master v2\n", encoding="utf-8")
            errs, _ = self.run_check()
            self.assertTrue(any("master" in e and "unapproved change" in e for e in errs), errs)
            self.record("APR-0001", "master", "commit:" + "0" * 40)
            errs, _ = self.run_check()
            self.assertTrue(any("cannot verify" in e for e in errs), errs)


SCHEMAS_DIR = Path(__file__).resolve().parents[2]


class InternalRepo:
    """A temporary repository with internal documents in <root>/.internal and the public files the
    gate reads (traceability, revision manifest, schemas); check.ROOT points at it."""

    MASTER = ("# Master\n\n## 4. Functions\n\n| RL-FR-01 | Login | deny across projects |\n\n"
              "- SD-07: gate\n- SD-09: release\n- SD-12: audit\n")

    def __enter__(self) -> "InternalRepo":
        self._tmp = TempRoot()
        self.root = self._tmp.__enter__()
        self.internal = self.root / ".internal"
        self.write(self.internal / check.MASTER_REL, self.MASTER)
        self.write(self.internal / ".specify" / "memory" / "constitution.md", "# Constitution\n")
        self.write(self.internal / "docs" / "rfcs" / "0000-template.md", "# RFC 0000\n\n- Status: draft\n")
        self.write(self.internal / "docs" / "rfcs" / "0001-x.md", "# RFC 1\n\n- Status: Proposed\n")
        self.write(self.root / "Cargo.toml", '[workspace.package]\nversion = "0.1.0"\n')
        self.write(self.root / "t_test.go", "package t\n\nfunc TestLogin(t *testing.T) {}\n")
        self.write(self.root / "docs" / "specifications" / "traceability.yaml",
                   "version: 1\nentries:\n  RL-FR-01:\n    status: verified\n    tests: [t_test.go::TestLogin]\n"
                   + "".join(f"  {s}:\n    status: verified\n    tests: [t_test.go::TestLogin]\n    review: x\n" for s in ("SD-07", "SD-09", "SD-12")))
        for rel in ("docs/approvals/approval.schema.json", check.MANIFEST_SCHEMA):
            (self.root / rel).parent.mkdir(parents=True, exist_ok=True)
            shutil.copy(SCHEMAS_DIR / rel, self.root / rel)
        self.extract()
        self._evidence = mock.patch.object(check, "EVIDENCE", {})
        self._evidence.start()
        return self

    def __exit__(self, *exc: object) -> None:
        self._evidence.stop()
        self._tmp.__exit__()

    @staticmethod
    def write(p: Path, text: str) -> None:
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def extract(self) -> dict[str, int]:
        return extract_requirements.write_all(self.root, self.internal)

    def record(self, rid: str, subject: str, revision: str, role: str = "owner") -> None:
        self.write(self.root / "docs" / "approvals" / f"{rid}.yaml",
                   f"id: {rid}\nsubject: [{subject}]\nrevision: {revision}\napprover: owner-login\n"
                   f"role: {role}\ndecision: approved\ndate: 2026-12-24\n")

    def main(self, *argv: str) -> tuple[int, str, str]:
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = check.main(list(argv))
        return rc, out.getvalue(), err.getvalue()


SKIP_LINE = ("SKIPPED: requirements freshness against the Master (internal specification not available: "
             "set RL_INTERNAL_DIR or clone ElmarNazarov/RolloutLab-internal into .internal)")


class TestInternalDocuments(unittest.TestCase):
    # SD-07, SD-09, SD-12: the internal documents come from RL_INTERNAL_DIR (default .internal); the
    # public revision manifest stands in for them; the check that needs their text is SKIPPED, never a
    # pass, and the release gate fails without them.
    def test_internal_dir_default_and_env(self) -> None:
        with TempRoot() as root:
            self.assertEqual(check.internal_dir(), root / ".internal")
            self.assertFalse(check.internal_available())
            with tempfile.TemporaryDirectory() as other:
                InternalRepo.write(Path(other) / check.MASTER_REL, "# Master\n")
                with mock.patch.dict(os.environ, {check.INTERNAL_ENV: other}):
                    self.assertEqual(check.internal_dir(), Path(other).resolve())
                    self.assertTrue(check.internal_available())

    def test_manifest_records_ids_digests_and_statuses_without_text(self) -> None:
        with InternalRepo() as repo:
            self.assertEqual(repo.extract(), {"RL-FR": 1, "RL-NFR": 0, "RL-T": 0, "SD": 3})
            manifest, errs = check.load_manifest()
            self.assertEqual(errs, [])
            assert manifest is not None
            self.assertEqual(manifest["requirements"], ["RL-FR-01", "SD-07", "SD-09", "SD-12"])
            docs = manifest["documents"]
            self.assertEqual(sorted(docs), ["constitution", "master", "rfc-0001"])
            self.assertEqual(docs["rfc-0001"]["status"], "Proposed")
            self.assertEqual(docs["master"]["digest"], check.text_digest(InternalRepo.MASTER.encode()))
            text = (repo.root / check.MANIFEST).read_text(encoding="utf-8")
            self.assertNotIn("Login", text)
            self.assertNotIn("deny across projects", text)
            self.assertEqual(check.check_freshness(repo.internal, manifest), [])

    def test_line_endings_do_not_make_the_manifest_stale(self) -> None:
        with InternalRepo() as repo:
            p = repo.internal / check.MASTER_REL
            p.write_bytes(p.read_bytes().replace(b"\n", b"\r\n"))
            manifest, _ = check.load_manifest()
            self.assertEqual(check.check_freshness(repo.internal, manifest), [])

    def test_stale_requirements_and_manifest(self) -> None:
        with InternalRepo() as repo:
            InternalRepo.write(repo.internal / check.MASTER_REL, InternalRepo.MASTER + "| RL-FR-02 | Next | x |\n")
            manifest, _ = check.load_manifest()
            errs = check.check_freshness(repo.internal, manifest)
            self.assertTrue(any("requirements.yaml is stale" in e for e in errs), errs)
            self.assertTrue(any("master" in e and "digest" in e for e in errs), errs)
            repo.extract()
            manifest, _ = check.load_manifest()
            self.assertEqual(check.check_freshness(repo.internal, manifest), [])
            InternalRepo.write(repo.internal / "docs" / "rfcs" / "0001-x.md", "# RFC 1\n\n- Status: Rejected\n")
            InternalRepo.write(repo.internal / "docs" / "rfcs" / "0002-y.md", "# RFC 2\n\n- Status: Proposed\n")
            errs = check.check_freshness(repo.internal, manifest)
            self.assertTrue(any("rfc-0001 digest, status changed" in e for e in errs), errs)
            self.assertTrue(any("rfc-0002" in e and "not recorded" in e for e in errs), errs)

    def test_invalid_manifest_is_an_error(self) -> None:
        with InternalRepo() as repo:
            p = repo.root / check.MANIFEST
            doc = json.loads(p.read_text(encoding="utf-8"))
            doc["documents"]["master"]["digest"] = "sha256:abc"
            doc["requirements"].append("RL-XX-01")
            p.write_text(json.dumps(doc), encoding="utf-8")
            manifest, errs = check.load_manifest()
            self.assertIsNone(manifest)
            self.assertEqual(len(errs), 2, errs)
            p.unlink()
            _, errs = check.load_manifest()
            self.assertTrue(errs and "missing" in errs[0], errs)

    def test_approvals_verified_from_the_manifest_without_internal(self) -> None:
        with InternalRepo() as repo:
            tr = check.parse_traceability((repo.root / "docs/specifications/traceability.yaml").read_text(encoding="utf-8"))
            repo.record("APR-0001", "constitution", check.current_digest("constitution", tr) or "")
            repo.record("APR-0002", "rfc-0001", check.current_digest("rfc-0001", tr) or "")
            shutil.rmtree(repo.internal)
            self.assertFalse(check.internal_available())
            recs, errs = check.load_approvals()
            a_errs, warns = check.check_approvals(recs, tr)
            self.assertEqual(errs + a_errs, [])
            self.assertEqual([w for w in warns if "awaiting approval" in w and "master" in w].__len__(), 1, warns)
            # A changed public record is an unapproved change too.
            p = repo.root / check.MANIFEST
            doc = json.loads(p.read_text(encoding="utf-8"))
            doc["documents"]["rfc-0001"]["digest"] = "sha256:" + "0" * 64
            p.write_text(json.dumps(doc), encoding="utf-8")
            a_errs, _ = check.check_approvals(recs, tr)
            self.assertTrue(any("rfc-0001" in e and "unapproved change" in e for e in a_errs), a_errs)

    def test_document_commit_revision_is_skipped_without_internal(self) -> None:
        with InternalRepo() as repo:
            repo.record("APR-0001", "master", "commit:" + "1" * 40)
            shutil.rmtree(repo.internal)
            tr = check.parse_traceability((repo.root / "docs/specifications/traceability.yaml").read_text(encoding="utf-8"))
            recs, _ = check.load_approvals()
            skips: list[str] = []
            a_errs, _ = check.check_approvals(recs, tr, skips=skips)
            self.assertEqual(a_errs, [])
            self.assertTrue(skips and "master" in skips[0], skips)

    def test_main_with_and_without_internal(self) -> None:
        with InternalRepo() as repo:
            rc, out, err = repo.main()
            self.assertEqual(rc, 0, err)
            self.assertNotIn("SKIPPED", out + err)
            shutil.rmtree(repo.internal)
            rc, out, err = repo.main()
            self.assertEqual(rc, 0, err)
            self.assertIn("spec-check: " + SKIP_LINE, out)
            self.assertIn("1 check(s) SKIPPED", out)
            self.assertNotIn("FRESH", out)

    def test_named_internal_dir_must_exist(self) -> None:
        with InternalRepo() as repo:
            with mock.patch.dict(os.environ, {check.INTERNAL_ENV: str(repo.root / "missing")}):
                rc, _, err = repo.main()
            self.assertEqual(rc, 1)
            self.assertIn("RL_INTERNAL_DIR=", err)

    def test_stale_manifest_fails_with_internal(self) -> None:
        with InternalRepo() as repo:
            InternalRepo.write(repo.internal / ".specify" / "memory" / "constitution.md", "# Constitution v2\n")
            rc, _, err = repo.main()
            self.assertEqual(rc, 1)
            self.assertIn("revision-manifest.json is stale: constitution digest changed", err)

    def test_release_gate_fails_without_internal(self) -> None:
        with InternalRepo() as repo:
            tr_path = repo.root / "docs" / "specifications" / "traceability.yaml"
            tr_path.write_text(tr_path.read_text(encoding="utf-8").replace("verified", "accepted"), encoding="utf-8")
            InternalRepo.write(repo.internal / "docs" / "rfcs" / "0001-x.md", "# RFC 1\n\n- Status: Accepted\n")
            repo.extract()
            tr = check.parse_traceability(tr_path.read_text(encoding="utf-8"))
            subjects = ["constitution", "master", "rfc-0001", *tr]
            for n, s in enumerate(subjects, 1):
                rev = check.entry_digest(tr[s]) if s in tr else check.current_digest(s, tr) or ""
                repo.record(f"APR-{n:04d}", s, rev, role="maintainer" if s in tr else "owner")
            rc, out, err = repo.main("--release")
            self.assertEqual(rc, 0, err)
            shutil.rmtree(repo.internal)
            rc, out, err = repo.main("--release")
            self.assertEqual(rc, 1)
            self.assertIn("release: requirements freshness against the Master needs the internal specification", err)
            self.assertNotIn("SKIPPED", out)
            rc, out, _ = repo.main()
            self.assertEqual(rc, 0)
            self.assertIn(SKIP_LINE, out)

    def test_digest_reads_the_manifest_without_internal(self) -> None:
        with InternalRepo() as repo:
            rc, with_internal, _ = repo.main("--digest", "master")
            self.assertEqual(rc, 0)
            shutil.rmtree(repo.internal)
            rc, without, err = repo.main("--digest", "master")
            self.assertEqual(rc, 0)
            self.assertEqual(with_internal, without)
            self.assertIn("read from specs/revision-manifest.json", err)

    def test_extract_needs_internal(self) -> None:
        with TempRoot():
            err = io.StringIO()
            with contextlib.redirect_stderr(err):
                self.assertEqual(extract_requirements.main([]), 1)
            self.assertIn("internal specification not available", err.getvalue())


class TestEvidenceWarnings(unittest.TestCase):
    # SD-07: every evidence file named in traceability is compared with its producing harness.
    def test_stale_evidence_listed_as_warning(self) -> None:
        with TempRoot() as root:
            (root / "docs" / "benchmarks").mkdir(parents=True)
            ev = root / "docs" / "benchmarks" / "drill.md"
            ev.write_text("RTO 3 min\n", encoding="utf-8")
            (root / "scripts").mkdir()
            prod = root / "scripts" / "drill.sh"
            prod.write_text("echo > docs/benchmarks/drill.md\n", encoding="utf-8")
            os.utime(prod, (1000, 1000))
            os.utime(ev, (2000, 2000))
            tr = {"RL-NFR-11": {"status": "implemented", "notes": "Drill in docs/benchmarks/drill.md."},
                  "RL-NFR-07": {"status": "implemented", "artifacts": ["docs/benchmarks/orphan.md"]}}
            (root / "docs" / "benchmarks" / "orphan.md").write_text("x\n", encoding="utf-8")
            files = ["scripts/drill.sh", "docs/benchmarks/drill.md", "docs/benchmarks/orphan.md"]
            with mock.patch.object(check, "_dirty", return_value=None):
                warns = check.stale_evidence_warnings(tr, files)
                self.assertEqual(len(warns), 1, warns)
                self.assertIn("no producing harness", warns[0])
                os.utime(prod, (3000, 3000))
                warns = check.stale_evidence_warnings(tr, files)
                self.assertTrue(any("drill.md" in w and "possibly stale" in w and "scripts/drill.sh" in w for w in warns), warns)

    def test_new_test_file_in_harness_dir_is_not_staleness(self) -> None:
        with TempRoot() as root:
            (root / "benchmarks" / "results").mkdir(parents=True)
            ev = root / "benchmarks" / "results" / "lab.json"
            ev.write_text("{}\n", encoding="utf-8")
            (root / "internal" / "benchlab").mkdir(parents=True)
            src = root / "internal" / "benchlab" / "harness.go"
            src.write_text("package benchlab\n", encoding="utf-8")
            tst = root / "internal" / "benchlab" / "harness_test.go"
            tst.write_text('package benchlab // names lab.json\n', encoding="utf-8")
            os.utime(src, (1000, 1000))
            os.utime(ev, (2000, 2000))
            os.utime(tst, (3000, 3000))
            tr = {"RL-NFR-06": {"status": "verified", "artifacts": ["benchmarks/results/lab.json"]}}
            files = ["internal/benchlab/harness.go", "internal/benchlab/harness_test.go", "benchmarks/results/lab.json"]
            producers = {"benchmarks/results/lab.json": ["internal/benchlab"]}
            with mock.patch.object(check, "_dirty", return_value=None), \
                    mock.patch.dict(check.EVIDENCE_PRODUCERS, producers, clear=True):
                self.assertEqual(check.stale_evidence_warnings(tr, files), [])
                os.utime(src, (4000, 4000))
                warns = check.stale_evidence_warnings(tr, files)
                self.assertTrue(any("possibly stale" in w and "internal/benchlab" in w for w in warns), warns)
                self.assertFalse(any("harness_test.go" in w for w in warns), warns)


class TestBackfill(unittest.TestCase):
    # SD-02: PR and release links come from the squash commits on main; feature and task links from
    # the feature folders.
    def test_pr_commits_and_links(self) -> None:
        import backfill_prs

        log = ("a1\tdocs: thing (RL-FR-35, SD-09) (#11)\n"
               "b2\tfeat(lab): runner (RL-FR-35) (#6)\n"
               "c3\tdocs(specs): no PR number (RL-FR-27)\n"
               "d4\tci: unrelated (#4)\n")
        tags = {"a1": "", "b2": "v0.1.0\nv0.1.1\n", "d4": "v0.1.0\n"}

        def fake_git(*a: str) -> str:
            return log if a[0] == "log" else tags[a[-1]]

        with mock.patch.object(check, "git", fake_git):
            commits = backfill_prs.pr_commits("HEAD")
            self.assertEqual(commits, [("a1", 11, ["RL-FR-35", "SD-09"]), ("b2", 6, ["RL-FR-35"]), ("d4", 4, [])])
            found = backfill_prs.links("HEAD")
        self.assertEqual(found["RL-FR-35"], ({6, 11}, {"v0.1.0", "v0.1.1"}))
        self.assertEqual(found["SD-09"], ({11}, set()))
        self.assertNotIn("RL-FR-27", found)
        text = "entries:\n  RL-FR-35:\n    status: implemented\n    prs: [99]\n  SD-09:\n    status: implemented\n"
        out = check.parse_traceability(backfill_prs.backfill(text, found))
        self.assertEqual(out["RL-FR-35"]["prs"], ["6", "11", "99"])
        self.assertEqual(out["RL-FR-35"]["releases"], ["v0.1.0", "v0.1.1"])
        self.assertEqual(out["SD-09"]["prs"], ["11"])
        self.assertNotIn("releases", out["SD-09"])

    def test_feature_and_task_links(self) -> None:
        import backfill_features

        with TempRoot() as root:
            f = root / "specs" / "004-cluster-lab"
            f.mkdir(parents=True)
            (f / "spec.md").write_text("# 004 Cluster lab (RL-FR-35)\n\nAlso mentions RL-NFR-12.\n", encoding="utf-8")
            (f / "tasks.md").write_text("| # | Task | Tests |\n|---|---|---|\n"
                                        "| T5b | pods | internal/lab/k_test.go::TestKubePods |\n"
                                        "| T6 | docs | none |\n", encoding="utf-8")
            g = root / "specs" / "008-oss"
            g.mkdir()
            (g / "tasks.md").write_text("- [x] T3 expectations — TestOSSModel (RL-NFR-06)\n", encoding="utf-8")
            text = ("entries:\n  RL-FR-35:\n    status: implemented\n    tests: [internal/lab/k_test.go::TestKubePods]\n"
                    "  RL-NFR-06:\n    status: implemented\n  RL-NFR-12:\n    status: implemented\n    tests: [x/y_test.go::TestOSSModel]\n")
            out = check.parse_traceability(backfill_features.backfill(text))
        self.assertEqual(out["RL-FR-35"]["features"], ["004-cluster-lab"])
        self.assertEqual(out["RL-FR-35"]["tasks"], ["T-004-05b"])
        self.assertEqual(out["RL-NFR-06"]["tasks"], ["T-008-03"])
        self.assertEqual(out["RL-NFR-12"]["features"], ["008-oss"])  # by test name; the title names only RL-FR-35
        self.assertEqual(out["RL-NFR-12"]["tasks"], ["T-008-03"])

    # Spec Kit task tables: ID, Status, Task, Requirements, Files, Tests (";"-separated), PR.
    def test_task_table_columns(self) -> None:
        import backfill_features

        with TempRoot() as root:
            f = root / "specs" / "012-observability"
            f.mkdir(parents=True)
            (f / "spec.md").write_text("# 012 Metrics (RL-NFR-08)\n", encoding="utf-8")
            (f / "tasks.md").write_text(
                "| ID | Status | Task | Requirements | Files | Tests | PR |\n|---|---|---|---|---|---|---|\n"
                "| T-012-04 | done | Metrics, not RL-FR-01 | RL-FR-34; RL-NFR-08 | a.go | m_test.go::TestA; x_test.go::TestB | #23 |\n",
                encoding="utf-8")
            text = ("entries:\n  RL-FR-01:\n    status: verified\n  RL-FR-34:\n    status: verified\n"
                    "  RL-NFR-08:\n    status: implemented\n  RL-NFR-17:\n    status: verified\n    tests: [x_test.go::TestB]\n")
            out = check.parse_traceability(backfill_features.backfill(text))
            links = check.check_links("RL-FR-34", out["RL-FR-34"], check.feature_dirs(), set())
        self.assertEqual(links, [])
        self.assertEqual(out["RL-FR-34"]["tasks"], ["T-012-04"])
        self.assertEqual(out["RL-NFR-08"]["features"], ["012-observability"])
        self.assertEqual(out["RL-NFR-17"]["tasks"], ["T-012-04"])  # by the second test of the cell
        self.assertNotIn("tasks", out["RL-FR-01"])  # named in the task text only, not in Requirements


if __name__ == "__main__":
    unittest.main()
