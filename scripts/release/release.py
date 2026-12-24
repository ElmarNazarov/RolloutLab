#!/usr/bin/env python3
"""Release helpers for the tag-triggered release workflow (RL-FR-36, SD-11).

Subcommands
  check TAG             the tag is vMAJOR.MINOR.PATCH and every version string in the repository
                        (control plane, image build default, SDK manifests, crates, Helm chart) and
                        a dated CHANGELOG section agree with it;
  notes VERSION [OUT]   release notes: the CHANGELOG section of VERSION (without its heading);
  pins FILE...          every `uses:` in the workflow files is pinned by a full commit SHA (or a
                        local action / a docker image pinned by digest);
  package VERSION DIST  deterministic archives (tar.gz, zip for Windows) per target from
                        DIST/bin/<os>_<arch> and DIST/planner/<os>_<arch>, plus SHA256SUMS.

Standard library only. Exit code 0 when clean, 1 on a failed check, 2 on usage errors.
"""

from __future__ import annotations

import gzip
import hashlib
import io
import json
import os
import re
import sys
import tarfile
import zipfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
TAG_RE = re.compile(r"v(\d+\.\d+\.\d+)")
SHA_RE = re.compile(r"^[0-9a-f]{40}$")
# Release targets: <os>_<arch>. The lab delay proxy runs inside Linux lab containers, so only the
# Linux archives carry it (it is looked up next to the rolloutlab executable).
TARGETS = ["linux_amd64", "linux_arm64", "darwin_amd64", "darwin_arm64", "windows_amd64"]
# THIRD_PARTY_NOTICES.md lists the Go modules and Rust crates compiled into the binaries with their
# licences (generated and checked by scripts/ci/licenses.sh in the supply-chain workflow).
DOCS = ["LICENSE", "THIRD_PARTY_NOTICES.md", "README.md", "CHANGELOG.md"]


def fail(msg: str) -> None:
    raise SystemExit(f"release: {msg}")


def version_sources(root: Path) -> dict[str, str | None]:
    """Version string found in each versioned file (None when the pattern is missing)."""

    def grab(rel: str, pattern: str) -> str | None:
        p = root / rel
        if not p.exists():
            return None
        m = re.search(pattern, p.read_text(encoding="utf-8"), re.M)
        return m.group(1) if m else None

    out = {
        "internal/boot/boot.go": grab("internal/boot/boot.go", r'^var Version = "([^"]+)"'),
        "deploy/docker/Dockerfile": grab("deploy/docker/Dockerfile", r"^ARG VERSION=(\S+)"),
        "Cargo.toml": grab("Cargo.toml", r'^version = "([^"]+)"'),
        "sdk/python/pyproject.toml": grab("sdk/python/pyproject.toml", r'^version = "([^"]+)"'),
        "deploy/helm/rolloutlab/Chart.yaml": grab("deploy/helm/rolloutlab/Chart.yaml", r"^appVersion: \"?([^\"\s]+)"),
    }
    pkg = root / "sdk/typescript/package.json"
    out["sdk/typescript/package.json"] = json.loads(pkg.read_text(encoding="utf-8")).get("version") if pkg.exists() else None
    return out


def changelog_section(text: str, version: str) -> tuple[str | None, str]:
    """(date, body) of the `## [version] - date` section; date None when the section is missing."""
    lines = text.splitlines()
    head = re.compile(r"^## \[" + re.escape(version) + r"\] - (\d{4}-\d{2}-\d{2})\s*$")
    for i, line in enumerate(lines):
        m = head.match(line)
        if not m:
            continue
        body = []
        for nxt in lines[i + 1 :]:
            if nxt.startswith("## ["):
                break
            body.append(nxt)
        return m.group(1), "\n".join(body).strip() + "\n"
    return None, ""


def check(tag: str, root: Path = ROOT) -> list[str]:
    m = TAG_RE.fullmatch(tag)
    if not m:
        return [f"tag {tag!r} is not vMAJOR.MINOR.PATCH"]
    version = m.group(1)
    problems = [f"{path}: version {found!r}, tag says {version!r}" for path, found in version_sources(root).items() if found != version]
    date, body = changelog_section((root / "CHANGELOG.md").read_text(encoding="utf-8"), version)
    if date is None:
        problems.append(f"CHANGELOG.md: no dated section '## [{version}] - YYYY-MM-DD'")
    elif not body.strip():
        problems.append(f"CHANGELOG.md: section {version} is empty")
    return problems


def notes(version: str, root: Path = ROOT) -> str:
    date, body = changelog_section((root / "CHANGELOG.md").read_text(encoding="utf-8"), version)
    if date is None or not body.strip():
        fail(f"CHANGELOG.md has no dated, non-empty section for {version}")
    return body + "\n---\n\nArtifacts are signed keyless with Sigstore cosign and ship with SPDX SBOMs; see docs/guides/verify-release.md.\n"


def unpinned(text: str) -> list[str]:
    """`uses:` references that are not pinned by a full commit SHA (or an image digest)."""
    bad = []
    for n, line in enumerate(text.splitlines(), 1):
        m = re.match(r"^\s*(?:-\s+)?uses:\s*['\"]?([^'\"\s#]+)", line)
        if not m:
            continue
        ref = m.group(1)
        if ref.startswith("./"):
            continue
        if ref.startswith("docker://"):
            if "@sha256:" not in ref:
                bad.append(f"{n}: {ref}")
            continue
        _, _, pin = ref.partition("@")
        if not SHA_RE.match(pin):
            bad.append(f"{n}: {ref}")
    return bad


def _entries(version: str, dist: Path, target: str) -> list[tuple[str, bytes, int]]:
    exe = ".exe" if target.startswith("windows") else ""
    names = ["rolloutlab", "rolloutlab-planner"] + (["rolloutlab-labproxy"] if target.startswith("linux") else [])
    out = []
    for name in names:
        sub = "planner" if name == "rolloutlab-planner" else "bin"
        p = dist / sub / target / (name + exe)
        if not p.is_file():
            fail(f"missing {p}")
        out.append((name + exe, p.read_bytes(), 0o755))
    for doc in DOCS:
        out.append((doc, (ROOT / doc).read_bytes(), 0o644))
    return out


def package(version: str, dist: Path, epoch: int) -> list[Path]:
    """Build one archive per target and SHA256SUMS; returns the written files."""
    written = []
    for target in TARGETS:
        base = f"rolloutlab_{version}_{target}"
        files = _entries(version, dist, target)
        if target.startswith("windows"):
            out = dist / f"{base}.zip"
            buf = io.BytesIO()
            with zipfile.ZipFile(buf, "w", zipfile.ZIP_DEFLATED) as z:
                for name, data, mode in sorted(files):
                    info = zipfile.ZipInfo(f"{base}/{name}", date_time=(1980, 1, 1, 0, 0, 0))
                    info.external_attr = (0o100000 | mode) << 16
                    info.compress_type = zipfile.ZIP_DEFLATED
                    z.writestr(info, data)
            out.write_bytes(buf.getvalue())
        else:
            out = dist / f"{base}.tar.gz"
            raw = io.BytesIO()
            with tarfile.open(fileobj=raw, mode="w", format=tarfile.PAX_FORMAT) as t:
                for name, data, mode in sorted(files):
                    info = tarfile.TarInfo(f"{base}/{name}")
                    info.size, info.mode, info.mtime = len(data), mode, epoch
                    info.uid = info.gid = 0
                    info.uname = info.gname = ""
                    t.addfile(info, io.BytesIO(data))
            out.write_bytes(gzip.compress(raw.getvalue(), mtime=epoch))
        written.append(out)
    sums = "".join(f"{hashlib.sha256(p.read_bytes()).hexdigest()}  {p.name}\n" for p in written)
    sums_path = dist / "SHA256SUMS"
    with open(sums_path, "w", encoding="utf-8", newline="") as f:
        f.write(sums)
    return written + [sums_path]


def main(argv: list[str]) -> int:
    if not argv:
        print(__doc__, file=sys.stderr)
        return 2
    cmd, args = argv[0], argv[1:]
    if cmd == "check" and len(args) == 1:
        problems = check(args[0])
        for p in problems:
            print(p, file=sys.stderr)
        return 1 if problems else 0
    if cmd == "notes" and len(args) in (1, 2):
        text = notes(args[0])
        if len(args) == 2:
            with open(args[1], "w", encoding="utf-8", newline="") as f:
                f.write(text)
        else:
            sys.stdout.write(text)
        return 0
    if cmd == "pins" and args:
        bad = [f"{a}:{b}" for a in args for b in unpinned(Path(a).read_text(encoding="utf-8"))]
        for b in bad:
            print(f"not pinned by commit SHA: {b}", file=sys.stderr)
        return 1 if bad else 0
    if cmd == "package" and len(args) == 2:
        epoch = int(os.environ.get("SOURCE_DATE_EPOCH", "0"))
        for p in package(args[0], Path(args[1]), epoch):
            print(p.name)
        return 0
    print(__doc__, file=sys.stderr)
    return 2


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
