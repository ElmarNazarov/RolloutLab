"""Tests for scripts/release/release.py (RL-FR-36). Run: python3 -m unittest -q scripts/release/test_release.py"""

from __future__ import annotations

import gzip
import hashlib
import importlib.util
import json
import tarfile
import tempfile
import unittest
import zipfile
from pathlib import Path

_SPEC = importlib.util.spec_from_file_location("release", Path(__file__).with_name("release.py"))
assert _SPEC and _SPEC.loader
release = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(release)

CHANGELOG = """# Changelog

## [Unreleased]

## [1.2.3] - 2026-12-22

First release.

### Added
- thing

## [1.2.2] - 2026-01-01

- old
"""


def _repo(root: Path, version: str = "1.2.3", changelog: str = CHANGELOG) -> Path:
    files = {
        "internal/boot/boot.go": f'package boot\n\nvar Version = "{version}"\n',
        "deploy/docker/Dockerfile": f"FROM x\nARG VERSION={version}\n",
        "Cargo.toml": f'[workspace.package]\nversion = "{version}"\n',
        "sdk/python/pyproject.toml": f'[project]\nname = "x"\nversion = "{version}"\n',
        "sdk/typescript/package.json": json.dumps({"name": "x", "version": version}),
        "deploy/helm/rolloutlab/Chart.yaml": f"version: {version}\nappVersion: {version}\n",
        "CHANGELOG.md": changelog,
    }
    for rel, text in files.items():
        p = root / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        with open(p, "w", encoding="utf-8", newline="") as f:
            f.write(text)
    return root


class CheckTest(unittest.TestCase):
    def test_check_accepts_consistent_versions(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            self.assertEqual(release.check("v1.2.3", _repo(Path(d))), [])

    def test_check_rejects_malformed_tag(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            root = _repo(Path(d))
            for tag in ["1.2.3", "v1.2", "v1.2.3-rc1", "v1.2.3\n"]:
                self.assertTrue(release.check(tag, root), tag)

    def test_check_reports_each_mismatched_version(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            root = _repo(Path(d), version="1.2.3-dev")
            problems = release.check("v1.2.3", root)
            self.assertEqual(len(problems), 6, problems)
            self.assertTrue(any("internal/boot/boot.go" in p for p in problems))

    def test_check_requires_dated_changelog_section(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            root = _repo(Path(d), changelog=CHANGELOG.replace("[1.2.3] - 2026-12-22", "[1.2.3] - unreleased"))
            self.assertEqual(len(release.check("v1.2.3", root)), 1)


class NotesTest(unittest.TestCase):
    def test_notes_extracts_only_the_version_section(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            text = release.notes("1.2.3", _repo(Path(d)))
            self.assertTrue(text.startswith("First release.\n\n### Added\n- thing\n"))
            self.assertNotIn("old", text)
            self.assertNotIn("## [1.2.3]", text)
            self.assertIn("verify-release.md", text)

    def test_notes_fail_without_section(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            with self.assertRaises(SystemExit):
                release.notes("9.9.9", _repo(Path(d)))

    def test_repository_changelog_has_current_release_notes(self) -> None:
        version = release.version_sources(release.ROOT)["internal/boot/boot.go"]
        self.assertIsNotNone(version)
        if "-" not in str(version):
            self.assertEqual(release.check(f"v{version}"), [])
            self.assertTrue(release.notes(str(version)).strip())


class PinsTest(unittest.TestCase):
    def test_pins_flag_tags_and_branches(self) -> None:
        text = """steps:
  - uses: actions/checkout@v5
  - uses: actions/setup-go@0123456789abcdef0123456789abcdef01234567 # v6
  - uses: "docker/build-push-action@main"
  - uses: ./local/action
  - uses: docker://alpine:3
  - uses: docker://alpine@sha256:abc
  - uses: anchore/sbom-action/download-syft@0123456789abcdef0123456789abcdef0123456
"""
        bad = release.unpinned(text)
        self.assertEqual([b.split(":", 1)[0] for b in bad], ["2", "4", "6", "8"])

    def test_release_workflow_is_fully_pinned(self) -> None:
        wf = release.ROOT / ".github" / "workflows" / "release.yml"
        text = wf.read_text(encoding="utf-8")
        self.assertIn("uses:", text)
        self.assertEqual(release.unpinned(text), [])

    def test_supply_chain_workflow_is_fully_pinned(self) -> None:
        text = (release.ROOT / ".github" / "workflows" / "supply-chain.yml").read_text(encoding="utf-8")
        self.assertIn("uses:", text)
        self.assertEqual(release.unpinned(text), [])
        # Images are pinned by digest too, and every tool by an exact version.
        for line in text.splitlines():
            if line.strip().startswith(("GITLEAKS_IMAGE:", "SYFT_IMAGE:", "PY_IMAGE:")):
                self.assertRegex(line, r"@sha256:[0-9a-f]{64}$")

    def test_release_attests_build_provenance_of_the_archives(self) -> None:
        text = (release.ROOT / ".github" / "workflows" / "release.yml").read_text(encoding="utf-8")
        self.assertIn("actions/attest-build-provenance@", text)
        self.assertIn("attestations: write", text)
        self.assertIn("dist/rolloutlab_*.tar.gz", text)


class PackageTest(unittest.TestCase):
    def _dist(self, root: Path) -> Path:
        dist = root / "dist"
        for target in release.TARGETS:
            exe = ".exe" if target.startswith("windows") else ""
            names = ["rolloutlab", "rolloutlab-labproxy"] if target.startswith("linux") else ["rolloutlab"]
            for name in names:
                p = dist / "bin" / target / (name + exe)
                p.parent.mkdir(parents=True, exist_ok=True)
                p.write_bytes(f"{name} {target}".encode())
            p = dist / "planner" / target / ("rolloutlab-planner" + exe)
            p.parent.mkdir(parents=True, exist_ok=True)
            p.write_bytes(f"planner {target}".encode())
        return dist

    def test_package_builds_archives_and_checksums(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            dist = self._dist(Path(d))
            files = release.package("1.2.3", dist, 1700000000)
            self.assertEqual(len(files), len(release.TARGETS) + 1)
            with tarfile.open(dist / "rolloutlab_1.2.3_linux_arm64.tar.gz") as t:
                names = sorted(t.getnames())
                self.assertIn("rolloutlab_1.2.3_linux_arm64/rolloutlab-labproxy", names)
                member = t.getmember("rolloutlab_1.2.3_linux_arm64/rolloutlab")
                self.assertEqual(member.mode, 0o755)
                self.assertEqual(member.mtime, 1700000000)
            with tarfile.open(dist / "rolloutlab_1.2.3_darwin_arm64.tar.gz") as t:
                self.assertNotIn("rolloutlab_1.2.3_darwin_arm64/rolloutlab-labproxy", t.getnames())
            with zipfile.ZipFile(dist / "rolloutlab_1.2.3_windows_amd64.zip") as z:
                self.assertIn("rolloutlab_1.2.3_windows_amd64/rolloutlab-planner.exe", z.namelist())
            sums = (dist / "SHA256SUMS").read_text(encoding="utf-8").splitlines()
            self.assertEqual(len(sums), len(release.TARGETS))
            for line in sums:
                digest, name = line.split("  ")
                self.assertEqual(hashlib.sha256((dist / name).read_bytes()).hexdigest(), digest)

    def test_package_ships_licence_and_third_party_notices(self) -> None:
        self.assertIn("THIRD_PARTY_NOTICES.md", release.DOCS)
        self.assertTrue((release.ROOT / "THIRD_PARTY_NOTICES.md").is_file())
        with tempfile.TemporaryDirectory() as d:
            dist = self._dist(Path(d))
            release.package("1.2.3", dist, 1)
            notices = (release.ROOT / "THIRD_PARTY_NOTICES.md").read_bytes()
            with tarfile.open(dist / "rolloutlab_1.2.3_linux_amd64.tar.gz") as t:
                self.assertIn("rolloutlab_1.2.3_linux_amd64/LICENSE", t.getnames())
                f = t.extractfile("rolloutlab_1.2.3_linux_amd64/THIRD_PARTY_NOTICES.md")
                assert f is not None
                self.assertEqual(f.read(), notices)
            with zipfile.ZipFile(dist / "rolloutlab_1.2.3_windows_amd64.zip") as z:
                self.assertEqual(z.read("rolloutlab_1.2.3_windows_amd64/THIRD_PARTY_NOTICES.md"), notices)

    def test_package_is_deterministic(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            dist = self._dist(Path(d))
            release.package("1.2.3", dist, 1)
            first = (dist / "SHA256SUMS").read_bytes()
            release.package("1.2.3", dist, 1)
            self.assertEqual(first, (dist / "SHA256SUMS").read_bytes())
            gzip.decompress((dist / "rolloutlab_1.2.3_linux_amd64.tar.gz").read_bytes())

    def test_package_fails_on_missing_binary(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            dist = self._dist(Path(d))
            (dist / "planner" / "darwin_amd64" / "rolloutlab-planner").unlink()
            with self.assertRaises(SystemExit):
                release.package("1.2.3", dist, 0)


if __name__ == "__main__":
    unittest.main()
