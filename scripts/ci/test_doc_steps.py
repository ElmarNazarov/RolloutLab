import re
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import doc_steps  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]

DOC = """# Guide

## One

<!-- ci:run -->
```sh
A=1
```

Not run:

```sh
exit 9
```

## Two

<!-- ci:run -->

```bash
test "$A" = 1
echo two
```
"""


class DocStepsTest(unittest.TestCase):
    def test_extract_only_marked_blocks(self):
        steps = doc_steps.extract(DOC)
        self.assertEqual([s.heading for s in steps], ["One", "Two"])
        self.assertEqual(steps[1].code, 'test "$A" = 1\necho two')

    def test_mark_without_block_is_an_error(self):
        with self.assertRaises(ValueError):
            doc_steps.extract("<!-- ci:run -->\ntext\n")
        with self.assertRaises(ValueError):
            doc_steps.extract("<!-- ci:run -->\n```sh\nnever closed\n")

    def test_run_carries_state_and_stops_at_first_failure(self):
        ok = subprocess.run(["bash", "-c", doc_steps.script(doc_steps.extract(DOC))], capture_output=True, text=True)
        self.assertEqual(ok.returncode, 0, ok.stderr)
        self.assertIn("all documented steps passed", ok.stdout)
        bad = DOC.replace('test "$A" = 1', "false")
        r = subprocess.run(["bash", "-c", doc_steps.script(doc_steps.extract(bad))], capture_output=True, text=True)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("doc step failed: 2: Two", r.stderr)
        self.assertNotIn("all documented steps passed", r.stdout)

    def test_workdir_must_be_empty(self):
        with tempfile.TemporaryDirectory() as d:
            Path(d, "x").write_text("x")
            doc = Path(d, "doc.md")
            doc.write_text(DOC)
            self.assertEqual(doc_steps.main(["run", str(doc), "--workdir", d]), 2)

    def test_install_guide_has_the_documented_steps(self):
        steps = doc_steps.extract((ROOT / "docs/guides/install.md").read_text(encoding="utf-8"))
        text = "\n".join(s.code for s in steps)
        for needle in ("cosign verify-blob", "sha256sum --ignore-missing --check", "docker pull",
                       "docker compose up", "doctor --require-lab", "Verdict TESTED_PASS"):
            self.assertIn(needle, text)

    def test_marker_checks_are_parsed(self):
        doc = '# G\n\n<!-- ci:run exit=4 expect="MODEL ONLY" expect=x -->\n```bash\necho hi\n```\n'
        (s,) = doc_steps.extract(doc)
        self.assertEqual((s.exit, s.expect), (4, ["MODEL ONLY", "x"]))
        for bad in ('<!-- ci:run exit=x -->', '<!-- ci:run color=red -->', '<!-- ci:run expect="" -->',
                    '<!-- ci:runx -->', '<!-- ci:run exit=300 -->'):
            with self.assertRaises(ValueError, msg=bad):
                doc_steps.extract(bad + "\n```sh\ntrue\n```\n")

    def _run(self, doc):
        return subprocess.run(["bash", "-c", doc_steps.script(doc_steps.extract(doc))], capture_output=True, text=True)

    def test_expected_exit_code_and_output(self):
        ok = self._run('<!-- ci:run exit=4 expect="four" -->\n```sh\necho four\nexit 4\n```\n'
                       '<!-- ci:run expect="V=1" -->\n```sh\nV=1\necho "V=$V"\n```\n'
                       '<!-- ci:run -->\n```sh\ntest "$V" = 1\n```\n')
        self.assertEqual(ok.returncode, 0, ok.stdout + ok.stderr)
        self.assertIn("all documented steps passed", ok.stdout)
        # Wrong exit code, a failure before the documented exit, missing output: each fails the run.
        for doc, why in (('<!-- ci:run exit=4 -->\n```sh\nexit 3\n```\n', "exit 3, documented 4"),
                         ('<!-- ci:run exit=4 -->\n```sh\nfalse\nexit 4\n```\n', "exit 1, documented 4"),
                         ('<!-- ci:run expect="PASS" -->\n```sh\necho FAIL\n```\n', "the output lacks"),
                         ('<!-- ci:run expect="x" -->\n```sh\necho x\nfalse\n```\n', "doc step failed")):
            r = self._run(doc)
            self.assertNotEqual(r.returncode, 0, doc)
            self.assertIn(why, r.stdout + r.stderr, doc)
            self.assertNotIn("all documented steps passed", r.stdout, doc)

    def test_readme_and_quickstart_scenario(self):
        install = doc_steps.extract((ROOT / "docs/guides/install.md").read_text(encoding="utf-8"))
        version = re.search(r"^VERSION=(\S+)$", install[0].code, re.M).group(1)
        readme = doc_steps.extract((ROOT / "README.md").read_text(encoding="utf-8"))
        quick = doc_steps.extract((ROOT / "docs/guides/quickstart.md").read_text(encoding="utf-8"))
        for name, steps in (("README.md", readme), ("quickstart.md", quick)):
            # The scenario runs against the release the install guide installs.
            self.assertIn(f"VERSION={version}\n", steps[0].code + "\n", name)
        self.assertIn("Verdict TESTED_PASS", readme[0].expect)
        text = "\n".join(s.code for s in quick)
        for needle in ("doctor --require-lab", "release pin", "release inspect", "plan --dir", "rehearse --dir",
                       "--approve", "matrix", "recover-check", "recovery-trials", "export", "inspect plan.zip",
                       "replay plan.zip", "gate \"$CAMPAIGN\" --policy strict"):
            self.assertIn(needle, text)
        plan = next(s for s in quick if "rolloutlab plan" in s.code)
        self.assertEqual((plan.exit, plan.expect), (4, ["MODEL_ONLY"]))
        self.assertTrue(any("Verdict TESTED_PASS" in s.expect for s in quick))
        self.assertTrue(any("gate PASS (strict)" in s.expect for s in quick))
        # No placeholder survives in a block that runs.
        self.assertNotIn("<campaign>", text)


if __name__ == "__main__":
    unittest.main()
