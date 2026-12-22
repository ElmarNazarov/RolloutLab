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


if __name__ == "__main__":
    unittest.main()
