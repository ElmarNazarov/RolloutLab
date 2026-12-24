"""Unit tests for scripts/spec/check_features.py (SD-03, SD-07)."""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))

import check_features as cf  # noqa: E402

TRACE = """version: 1
entries:
  RL-FR-01:
    status: implemented
  SD-03:
    status: partial
"""

HEAD = "| ID | Status | Task | Requirements | Files | Tests | PR |\n|---|---|---|---|---|---|---|\n"


class Repo:
    def __init__(self) -> None:
        self.tmp = tempfile.TemporaryDirectory()
        self.root = Path(self.tmp.name)
        (self.root / "docs" / "specifications").mkdir(parents=True)
        (self.root / "docs" / "specifications" / "traceability.yaml").write_text(TRACE, encoding="utf-8")
        (self.root / "specs").mkdir()
        (self.root / "src").mkdir()
        (self.root / "src" / "a.go").write_text("package a\n", encoding="utf-8")
        (self.root / "src" / "a_test.go").write_text("func TestA(t *testing.T) {}\n", encoding="utf-8")

    def feature(self, name: str, rows: str, skip: tuple[str, ...] = (), extra: str = "") -> Path:
        d = self.root / "specs" / name
        d.mkdir()
        for f in cf.REQUIRED:
            if f in skip:
                continue
            body = HEAD + rows if f == "tasks.md" else f"# {f} (RL-FR-01)\n{extra}"
            (d / f).write_text(body, encoding="utf-8")
        return d

    def readme(self, *names: str) -> None:
        (self.root / "specs" / "README.md").write_text(
            "".join(f"- [{n}]({n}/)\n" for n in names), encoding="utf-8")

    def check(self) -> list[str]:
        return cf.check_all(self.root)[0]


UNKNOWN = "RL-NFR-" + "99"  # built at run time so the repository-wide orphan scan does not see it

GOOD = "| T-001-01 | done | build a | RL-FR-01 | src/a.go | src/a_test.go::TestA | #1 |\n"


class CheckFeaturesTest(unittest.TestCase):
    def setUp(self) -> None:
        self.repo = Repo()
        self.addCleanup(self.repo.tmp.cleanup)

    def test_valid_folder_passes(self) -> None:
        self.repo.feature("001-alpha", GOOD + "| T-001-02 | open | later | SD-03 | — | — | — |\n")
        self.repo.readme("001-alpha")
        errors, folders, tasks = cf.check_all(self.repo.root)
        self.assertEqual(errors, [])
        self.assertEqual((folders, tasks), (1, 2))

    def test_missing_file_reported(self) -> None:
        self.repo.feature("001-alpha", GOOD, skip=("analyze.md",))
        self.repo.readme("001-alpha")
        self.assertEqual(self.repo.check(), ["specs/001-alpha: missing analyze.md"])

    def test_bad_folder_name(self) -> None:
        (self.repo.root / "specs" / "1-Alpha").mkdir()
        self.repo.readme("1-Alpha")
        self.assertIn("folder name must be NNN-short-name", self.repo.check()[0])

    def test_duplicate_folder_number(self) -> None:
        self.repo.feature("001-alpha", GOOD)
        self.repo.feature("001-beta", GOOD.replace("T-001-01", "T-001-02"))
        self.repo.readme("001-alpha", "001-beta")
        self.assertTrue(any("number 001 already used" in e for e in self.repo.check()))

    def test_task_id_format_folder_number_and_uniqueness(self) -> None:
        rows = (GOOD + GOOD
                + "| T1 | done | x | RL-FR-01 | src/a.go | — | — |\n"
                + "| T-002-01 | done | x | RL-FR-01 | src/a.go | — | — |\n"
                + "| T-001-00 | done | x | RL-FR-01 | src/a.go | — | — |\n")
        self.repo.feature("001-alpha", rows)
        self.repo.readme("001-alpha")
        errors = "\n".join(self.repo.check())
        self.assertIn("duplicate task id T-001-01", errors)
        self.assertIn("task id 'T1' must be T-NNN-MM", errors)
        self.assertIn("does not match folder number 001", errors)
        self.assertIn("must start at 01", errors)

    def test_unknown_requirement_anywhere_in_folder(self) -> None:
        self.repo.feature("001-alpha", GOOD, extra=f"See {UNKNOWN}.\n")
        self.repo.readme("001-alpha")
        errors = self.repo.check()
        self.assertTrue(errors)
        self.assertTrue(all(f"{UNKNOWN} is not in traceability.yaml" in e for e in errors))

    def test_task_without_requirement_and_bad_status(self) -> None:
        self.repo.feature("001-alpha", "| T-001-01 | wip | x | none | src/a.go | — | — |\n")
        self.repo.readme("001-alpha")
        errors = "\n".join(self.repo.check())
        self.assertIn("must be done or open", errors)
        self.assertIn("names no requirement ID", errors)

    def test_done_task_files_and_tests_must_exist(self) -> None:
        rows = ("| T-001-01 | done | x | RL-FR-01 | — | — | — |\n"
                "| T-001-02 | done | x | RL-FR-01 | src/missing.go | src/a_test.go::TestMissing | — |\n"
                "| T-001-03 | done | x | RL-FR-01 | src/a.go | gone_test.go::TestA; src::TestA | — |\n"
                "| T-001-04 | open | x | RL-FR-01 | src/missing.go | gone_test.go::TestB | — |\n")
        self.repo.feature("001-alpha", rows)
        self.repo.readme("001-alpha")
        errors = "\n".join(self.repo.check())
        self.assertIn("tasks.md:3 T-001-01: done task names no file", errors)
        self.assertIn("file src/missing.go does not exist", errors)
        self.assertIn("'TestMissing' not found in src/a_test.go", errors)
        self.assertIn("test file gone_test.go does not exist", errors)
        self.assertIn("names a directory", errors)
        self.assertNotIn("gone_test.go::TestB", errors)
        self.assertFalse(any("T-001-04" in e for e in self.repo.check()))

    def test_table_shape(self) -> None:
        d = self.repo.feature("001-alpha", GOOD)
        (d / "tasks.md").write_text("| ID | Task |\n|---|---|\n", encoding="utf-8")
        self.repo.readme("001-alpha")
        errors = "\n".join(self.repo.check())
        self.assertIn("table header must be", errors)
        (d / "tasks.md").write_text("# Tasks\n", encoding="utf-8")
        self.assertIn("no task table", "\n".join(self.repo.check()))
        (d / "tasks.md").write_text(HEAD + "| T-001-01 | done | x |\n", encoding="utf-8")
        self.assertIn("expected 7 cells, found 3", "\n".join(self.repo.check()))
        (d / "tasks.md").write_text(HEAD, encoding="utf-8")
        self.assertIn("task table has no rows", "\n".join(self.repo.check()))

    def test_readme_must_link_every_folder(self) -> None:
        self.repo.feature("001-alpha", GOOD)
        self.repo.readme()
        self.assertEqual(self.repo.check(), ["specs/README.md: index does not link 001-alpha/"])

    def test_split_items_strips_backticks_and_dashes(self) -> None:
        self.assertEqual(cf.split_items("`a.go`; `b_test.go::T x`"), ["a.go", "b_test.go::T x"])
        self.assertEqual(cf.split_items("—"), [])

    def test_traceability_ids(self) -> None:
        self.assertEqual(cf.traceability_ids(TRACE), {"RL-FR-01", "SD-03"})

    def test_main_exit_codes(self) -> None:
        self.repo.feature("001-alpha", GOOD)
        self.repo.readme("001-alpha")
        self.assertEqual(cf.main(["--root", str(self.repo.root)]), 0)
        self.repo.readme()
        self.assertEqual(cf.main(["--root", str(self.repo.root)]), 1)


if __name__ == "__main__":
    unittest.main()
