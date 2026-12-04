#!/usr/bin/env python3
"""Spec gate (SD-02, SD-07): requirements <-> traceability <-> repository consistency.

Checks
  * requirements.yaml is fresh (master_sha256 matches the Master specification);
  * every requirement ID appears exactly once in traceability.yaml, and nothing else does;
  * artifact paths exist; tests are `path::name` and the name occurs in that file;
  * FR/T entries have tests, SD entries have artifacts, review or gaps;
  * partial / awaiting-owner entries list their gaps (no silent claims);
  * requirement IDs referenced anywhere in the repository exist (no orphan IDs);
  * every JSON Schema parses and declares $schema/$id.
Exit code 0 when clean, 1 otherwise. Standard library only.
"""

from __future__ import annotations

import hashlib
import json
import re
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SPEC = ROOT / "docs" / "specifications"
ID_RE = re.compile(r"\b(RL-(?:FR|NFR|T)-\d{2}|SD-\d{2})\b")
STATUSES = {"implemented", "partial", "awaiting-owner"}


def parse_requirements(text: str) -> tuple[str, list[str]]:
    sha = re.search(r"^master_sha256:\s*(\S+)", text, re.M)
    ids = re.findall(r"^\s*-\s*id:\s*(\S+)", text, re.M)
    return (sha.group(1) if sha else ""), ids


def parse_traceability(text: str) -> dict[str, dict[str, object]]:
    """Minimal parser for the fixed traceability layout (two-level mapping, flow lists)."""
    entries: dict[str, dict[str, object]] = {}
    cur: dict[str, object] | None = None
    dup: list[str] = []
    for raw in text.splitlines():
        line = raw.rstrip()
        if not line or line.lstrip().startswith("#"):
            continue
        m = re.match(r"^  ([A-Z][A-Z0-9-]+):\s*$", line)
        if m:
            if m.group(1) in entries:
                dup.append(m.group(1))
            cur = entries.setdefault(m.group(1), {})
            continue
        m = re.match(r"^    ([a-z]+):\s*(.*)$", line)
        if m and cur is not None:
            key, val = m.group(1), m.group(2).strip()
            if val.startswith("[") and val.endswith("]"):
                inner = val[1:-1].strip()
                cur[key] = [x.strip() for x in split_flow(inner)] if inner else []
            else:
                cur[key] = val
    if dup:
        entries["__duplicates__"] = {"ids": dup}
    return entries


def split_flow(s: str) -> list[str]:
    out, depth, buf = [], 0, ""
    for ch in s:
        if ch == "[":
            depth += 1
        elif ch == "]":
            depth -= 1
        if ch == "," and depth == 0:
            out.append(buf)
            buf = ""
        else:
            buf += ch
    if buf.strip():
        out.append(buf)
    return out


def tracked_files() -> list[Path]:
    try:
        out = subprocess.run(["git", "ls-files"], cwd=ROOT, capture_output=True, text=True, check=True).stdout
        return [ROOT / p for p in out.splitlines()]
    except (OSError, subprocess.CalledProcessError):
        return [p for p in ROOT.rglob("*") if p.is_file() and ".git" not in p.parts]


def main() -> int:
    errors: list[str] = []
    req_text = (SPEC / "requirements.yaml").read_text(encoding="utf-8")
    sha, ids = parse_requirements(req_text)
    master = SPEC / "technical-specification.md"
    if hashlib.sha256(master.read_bytes()).hexdigest() != sha:
        errors.append("requirements.yaml is stale: re-run scripts/spec/extract_requirements.py")
    if len(ids) != len(set(ids)):
        errors.append("duplicate IDs in requirements.yaml")
    known = set(ids)

    tr = parse_traceability((SPEC / "traceability.yaml").read_text(encoding="utf-8"))
    if "__duplicates__" in tr:
        errors.append(f"duplicate traceability entries: {tr.pop('__duplicates__')['ids']}")
    for rid in ids:
        if rid not in tr:
            errors.append(f"{rid}: missing from traceability.yaml")
    for rid in tr:
        if rid not in known:
            errors.append(f"{rid}: traceability entry for an unknown requirement")

    counts: dict[str, int] = {}
    for rid, e in tr.items():
        st = str(e.get("status", ""))
        counts[st] = counts.get(st, 0) + 1
        if st not in STATUSES:
            errors.append(f"{rid}: invalid status {st!r}")
        artifacts = e.get("artifacts", []) or []
        tests = e.get("tests", []) or []
        gaps = e.get("gaps", []) or []
        assert isinstance(artifacts, list) and isinstance(tests, list) and isinstance(gaps, list)
        for a in artifacts:
            if not (ROOT / a).exists():
                errors.append(f"{rid}: artifact {a} does not exist")
        for t in tests:
            if "::" not in t:
                errors.append(f"{rid}: test {t!r} must be path::name")
                continue
            path, name = t.split("::", 1)
            p = ROOT / path
            if not p.is_file():
                errors.append(f"{rid}: test file {path} does not exist")
            elif name not in p.read_text(encoding="utf-8"):
                errors.append(f"{rid}: test {name!r} not found in {path}")
        if rid.startswith(("RL-FR", "RL-T")) and not tests:
            errors.append(f"{rid}: no acceptance test")
        if rid.startswith("RL-NFR") and not tests and "review" not in e:
            errors.append(f"{rid}: neither test nor review criterion")
        if rid.startswith("SD") and not (artifacts or "review" in e or gaps):
            errors.append(f"{rid}: no artifact, review or gap")
        if st in {"partial", "awaiting-owner"} and not gaps:
            errors.append(f"{rid}: {st} entry must list its gaps")
        if st == "implemented" and gaps:
            errors.append(f"{rid}: implemented entry lists gaps; mark it partial")

    skip = {SPEC / "requirements.yaml", SPEC / "technical-specification.md", SPEC / "traceability.yaml"}
    for f in tracked_files():
        if f in skip or not f.is_file() or f.suffix in {".png", ".zip", ".ico", ".lock"} or f.name == "package-lock.json":
            continue
        try:
            text = f.read_text(encoding="utf-8")
        except (UnicodeDecodeError, OSError):
            continue
        for m in ID_RE.finditer(text):
            if m.group(1) not in known:
                errors.append(f"{f.relative_to(ROOT)}: orphan requirement reference {m.group(1)}")

    for s in sorted((ROOT / "schemas").glob("*/*.json")):
        try:
            doc = json.loads(s.read_text(encoding="utf-8"))
        except json.JSONDecodeError as exc:
            errors.append(f"{s.relative_to(ROOT)}: invalid JSON: {exc}")
            continue
        if "$schema" not in doc or "$id" not in doc:
            errors.append(f"{s.relative_to(ROOT)}: missing $schema/$id")

    total = len(ids)
    summary = ", ".join(f"{k}={v}" for k, v in sorted(counts.items()))
    if errors:
        for e in errors:
            print("spec-check:", e, file=sys.stderr)
        print(f"spec-check: FAILED with {len(errors)} problem(s); {total} requirements ({summary})", file=sys.stderr)
        return 1
    print(f"spec-check: OK - {total} requirements traced ({summary})")
    return 0


if __name__ == "__main__":
    sys.exit(main())
