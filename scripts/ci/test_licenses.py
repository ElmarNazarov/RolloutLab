import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import licenses  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


class ExpressionTest(unittest.TestCase):
    def test_spdx_expressions(self) -> None:
        ok = ["MIT", "MIT OR Apache-2.0", "(MIT OR Apache-2.0) AND Unicode-3.0", "Apache-2.0 WITH LLVM-exception OR MIT",
              "MIT/Apache-2.0", "Apache-2.0 / MIT", "MIT OR Apache-2.0 OR LGPL-2.1-or-later", "BSD-3-Clause AND MIT"]
        bad = ["GPL-3.0-only", "MIT AND GPL-2.0-or-later", "LGPL-3.0-or-later", "Unknown", "Apache-2.0 WITH Classpath-exception-2.0",
               "AGPL-3.0-only OR SSPL-1.0", "BUSL-1.1"]
        for e in ok:
            self.assertTrue(licenses.allowed(e), e)
        for e in bad:
            self.assertFalse(licenses.allowed(e), e)

    def test_malformed_expressions_raise(self) -> None:
        for e in ["", "(MIT", "MIT OR", "MIT )", "AND MIT", "MIT MIT"]:
            with self.assertRaises(licenses.LicenceError, msg=e):
                licenses.allowed(e)


class CollectorTest(unittest.TestCase):
    def test_go_groups_packages_by_module_and_flags_unknown(self) -> None:
        mods = "example.com/a v1.0.0\nexample.com/a/sub v2.0.0\nexample.com/x v0.1.0\ngithub.com/rolloutlab/rolloutlab \n"
        report = "example.com/a,v1.0.0,MIT\nexample.com/a/pkg,v1.0.0,BSD-3-Clause\nexample.com/a/sub/p,v2.0.0,Apache-2.0\nexample.com/x/y,v0.1.0,Unknown\n"
        got = {c.name: c for c in licenses.read_go(report, mods)}
        self.assertEqual(got["example.com/a"].license, "BSD-3-Clause AND MIT")
        self.assertEqual(got["example.com/a/sub"].version, "v2.0.0")
        _, problems, _ = licenses.judge(list(got.values()))
        self.assertEqual(len(problems), 1)
        self.assertIn("example.com/x@v0.1.0", problems[0])

    def test_go_package_outside_build_list_is_an_error(self) -> None:
        with self.assertRaises(licenses.LicenceError):
            licenses.read_go("other.org/p,v1,MIT\n", "example.com/a v1\n")

    def test_go_override_applies_only_to_the_reviewed_version(self) -> None:
        mods = "github.com/segmentio/asm v1.2.1\n"
        comps = licenses.read_go("github.com/segmentio/asm/cpu,v1.2.1,Unknown\n", mods)
        eff, problems, _ = licenses.judge(comps)
        self.assertEqual(problems, [])
        self.assertEqual(eff[0].license, "MIT-0")
        comps = licenses.read_go("github.com/segmentio/asm/cpu,v1.3.0,Unknown\n", "github.com/segmentio/asm v1.3.0\n")
        _, problems, _ = licenses.judge(comps)
        self.assertEqual(len(problems), 1)

    def test_cargo_excludes_dev_dependencies(self) -> None:
        meta = {
            "workspace_members": ["ws"],
            "packages": [
                {"id": "ws", "name": "ws", "version": "0.1.0", "license": "Apache-2.0"},
                {"id": "a", "name": "a", "version": "1.0.0", "license": "MIT OR Apache-2.0"},
                {"id": "b", "name": "b", "version": "1.0.0", "license": "MIT"},
                {"id": "t", "name": "t", "version": "1.0.0", "license": "GPL-3.0-only"},
            ],
            "resolve": {"nodes": [
                {"id": "ws", "deps": [{"pkg": "a", "dep_kinds": [{"kind": None}]}, {"pkg": "t", "dep_kinds": [{"kind": "dev"}]}]},
                {"id": "a", "deps": [{"pkg": "b", "dep_kinds": [{"kind": "build"}]}]},
                {"id": "b", "deps": []},
                {"id": "t", "deps": []},
            ]},
        }
        names = sorted(c.name for c in licenses.read_cargo(meta))
        self.assertEqual(names, ["a", "b"])

    def test_npm_judges_only_production_packages(self) -> None:
        lock = {"lockfileVersion": 3, "packages": {
            "": {"name": "app"},
            "node_modules/next": {"version": "1.0.0", "license": "MIT"},
            "node_modules/@scope/gpl-dev": {"version": "1.0.0", "license": "GPL-3.0-only", "dev": True},
            "node_modules/opt-dev": {"version": "1.0.0", "license": "GPL-3.0-only", "devOptional": True},
            "node_modules/a/node_modules/b": {"version": "2.0.0", "license": "ISC"},
        }}
        got = sorted((c.name, c.version) for c in licenses.read_npm(lock, "x"))
        self.assertEqual(got, [("b", "2.0.0"), ("next", "1.0.0")])
        with self.assertRaises(licenses.LicenceError):
            licenses.read_npm({"lockfileVersion": 2, "packages": {}}, "old")

    def test_npm_lgpl_waiver_is_limited_to_sharp_platform_packages(self) -> None:
        lock = {"lockfileVersion": 3, "packages": {
            "node_modules/@img/sharp-libvips-linux-x64": {"version": "1", "license": "LGPL-3.0-or-later", "optional": True},
            "node_modules/libfoo": {"version": "1", "license": "LGPL-3.0-or-later"},
        }}
        _, problems, used = licenses.judge(licenses.read_npm(lock, "x"))
        self.assertEqual(len(problems), 1)
        self.assertIn("libfoo", problems[0])
        self.assertEqual(used, {"npm:@img/sharp-*"})

    def test_python_maps_classifiers_and_ignores_own_packages(self) -> None:
        entries = [{"Name": "PyYAML", "Version": "6", "License": "MIT License"}, {"Name": "pip", "Version": "1", "License": "MIT"},
                   {"Name": "rolloutlab_ai", "Version": "0", "License": "Apache-2.0"}, {"Name": "weird", "Version": "1", "License": "UNKNOWN"}]
        comps = licenses.read_python(entries, "p")
        self.assertEqual([(c.name, c.license) for c in comps], [("pyyaml", "MIT"), ("weird", "UNKNOWN")])
        _, problems, _ = licenses.judge(comps)
        self.assertEqual(len(problems), 1)


class NoticesTest(unittest.TestCase):
    def _run(self, *args: str) -> subprocess.CompletedProcess[str]:
        return subprocess.run([sys.executable, str(ROOT / "scripts/ci/licenses.py"), *args], capture_output=True, text=True)

    def test_write_then_check_and_detect_stale(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            lock = Path(d) / "package-lock.json"
            lock.write_text(json.dumps({"lockfileVersion": 3, "packages": {"node_modules/a": {"version": "1.0.0", "license": "MIT"}}}))
            out = Path(d) / "NOTICES.md"
            self.assertEqual(self._run("--npm", str(lock), "--write", str(out)).returncode, 0)
            self.assertIn("| a | 1.0.0 | MIT |", out.read_text(encoding="utf-8"))
            self.assertEqual(self._run("--npm", str(lock), "--check", str(out)).returncode, 0)
            lock.write_text(json.dumps({"lockfileVersion": 3, "packages": {"node_modules/a": {"version": "1.1.0", "license": "MIT"}}}))
            r = self._run("--npm", str(lock), "--check", str(out))
            self.assertEqual(r.returncode, 1)
            self.assertIn("out of date", r.stderr)

    def test_disallowed_licence_fails(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            lock = Path(d) / "package-lock.json"
            lock.write_text(json.dumps({"lockfileVersion": 3, "packages": {"node_modules/g": {"version": "1", "license": "AGPL-3.0-only"}}}))
            r = self._run("--npm", str(lock), "--write", str(Path(d) / "N.md"))
            self.assertEqual(r.returncode, 1)
            self.assertIn("DISALLOWED npm g@1", r.stderr)

    def test_repository_notices_cover_every_ecosystem(self) -> None:
        text = (ROOT / "THIRD_PARTY_NOTICES.md").read_text(encoding="utf-8")
        for section in ["## Go modules", "## Rust crates", "## npm packages", "## Python packages"]:
            self.assertIn(section, text)
        self.assertIn("| github.com/go-chi/chi/v5 |", text)
        self.assertIn("| serde |", text)


if __name__ == "__main__":
    unittest.main()
