import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import sbom_check  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


def _doc(*purls: str) -> dict:
    return {"spdxVersion": "SPDX-2.3", "packages": [
        {"name": p, "externalRefs": [{"referenceCategory": "PACKAGE-MANAGER", "referenceType": "purl", "referenceLocator": p}]} for p in purls
    ]}


class SBOMCheckTest(unittest.TestCase):
    def test_counts_package_url_types(self) -> None:
        doc = _doc("pkg:golang/github.com/go-chi/chi/v5@v5.5.0", "pkg:cargo/serde@1.0.0", "pkg:cargo/hex@0.4.3", "pkg:npm/next@15")
        self.assertEqual(dict(sbom_check.type_counts(doc)), {"golang": 1, "cargo": 2, "npm": 1})

    def test_missing_ecosystem_fails(self) -> None:
        doc = _doc("pkg:golang/a@1", "pkg:cargo/b@1", "pkg:npm/c@1")
        problems = sbom_check.check(doc, ["golang", "cargo", "npm", "pypi"], [])
        self.assertEqual(problems, ["0 pkg:pypi packages, want at least 1"])
        self.assertEqual(sbom_check.check(doc, ["cargo=2"], []), ["1 pkg:cargo packages, want at least 2"])

    def test_expected_component(self) -> None:
        doc = _doc("pkg:golang/github.com/go-chi/chi/v5@v5.5.0")
        self.assertEqual(sbom_check.check(doc, [], ["pkg:golang/github.com/go-chi/chi/"]), [])
        self.assertEqual(len(sbom_check.check(doc, [], ["pkg:golang/github.com/jackc/pgx/"])), 1)

    def test_non_spdx_document_fails(self) -> None:
        self.assertEqual(len(sbom_check.check({"bomFormat": "CycloneDX"}, ["golang"], [])), 1)

    def test_cli_exit_codes(self) -> None:
        with tempfile.TemporaryDirectory() as d:
            f = Path(d) / "s.spdx.json"
            f.write_text(json.dumps(_doc("pkg:pypi/pydantic@2")))
            run = lambda *a: subprocess.run([sys.executable, str(ROOT / "scripts/ci/sbom_check.py"), str(f), *a], capture_output=True, text=True)  # noqa: E731
            self.assertEqual(run("--require", "pypi").returncode, 0)
            self.assertEqual(run("--require", "npm").returncode, 1)
            self.assertEqual(run("--require", "npm=x").returncode, 2)


if __name__ == "__main__":
    unittest.main()
