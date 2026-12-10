#!/usr/bin/env python3
"""Spec gate (SD-02, SD-07): requirements <-> traceability <-> repository consistency.

Checks
  * requirements.yaml is fresh (master_sha256 matches the Master specification);
  * every requirement ID appears exactly once in traceability.yaml, and nothing else does;
  * artifact paths exist; tests are `path::name` and `name` is *declared* in that file (Go/Rust/
    Python function declarations, `it(...)`/`test(...)` titles in TypeScript): a name that only
    appears in a comment or as a prefix of another test does not count;
  * FR/T entries have tests, SD entries have artifacts, review or gaps;
  * partial / awaiting-owner entries list their gaps (no silent claims);
  * requirement IDs referenced anywhere in the repository exist (no orphan IDs);
  * every JSON Schema parses, declares the 2020-12 $schema and a unique $id, and passes a
    structural check against the 2020-12 meta-schema (keyword value types, known keywords,
    compilable patterns, resolvable $ref) - a stdlib approximation, not a full meta-validator;
  * stale evidence: recorded benchmark results are not older than the source that produces them
    and record the current engine version.

Modes: default (all checks), --trace (print the requirement -> status/tests table),
--contracts (schema checks only), --release (all checks, and fail while any requirement is not
`implemented`). Not covered (documented in SD-07 gaps): approval of spec changes.
Exit code 0 when clean, 1 otherwise. Standard library only.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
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
    """Split a YAML flow list; double-quoted items may contain commas (quotes are removed)."""
    out, depth, buf, quoted = [], 0, "", False
    for ch in s:
        if ch == '"':
            quoted = not quoted
            continue
        if not quoted and ch == "[":
            depth += 1
        elif not quoted and ch == "]":
            depth -= 1
        if ch == "," and depth == 0 and not quoted:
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


# --- test declarations -------------------------------------------------------------------------


def test_declared(path: Path, name: str, text: str) -> bool:
    """True when `name` is declared as a test in `text` (exact name, not a substring)."""
    n = re.escape(name)
    ext = path.suffix
    if ext == ".go":
        pat = rf"^func\s+(?:\([^)]*\)\s*)?{n}\s*\("
    elif ext == ".rs":
        pat = rf"^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?fn\s+{n}\s*[<(]"
    elif ext == ".py":
        pat = rf"^\s*(?:async\s+)?def\s+{n}\s*\("
    elif ext in {".ts", ".tsx", ".js", ".mjs"}:
        pat = rf"^\s*(?:it|test)(?:\.\w+)*\(\s*(['\"`]){n}\1"
    else:
        return False
    return re.search(pat, text, re.M) is not None


# --- JSON Schema 2020-12 structural meta check ---------------------------------------------------

META_2020_12 = "https://json-schema.org/draft/2020-12/schema"
TYPES = {"null", "boolean", "object", "array", "number", "integer", "string"}
SCHEMA_KW = {"items", "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames",
             "unevaluatedItems", "unevaluatedProperties", "contentSchema"}
SCHEMA_MAP_KW = {"properties", "patternProperties", "$defs", "dependentSchemas"}
SCHEMA_LIST_KW = {"allOf", "anyOf", "oneOf", "prefixItems"}
NONNEG_INT_KW = {"maxLength", "minLength", "maxItems", "minItems", "maxContains", "minContains",
                 "maxProperties", "minProperties"}
NUMBER_KW = {"maximum", "exclusiveMaximum", "minimum", "exclusiveMinimum"}
STRING_KW = {"title", "description", "$comment", "format", "contentEncoding", "contentMediaType",
             "$anchor", "$dynamicAnchor", "$dynamicRef", "$id", "$schema"}
BOOL_KW = {"uniqueItems", "deprecated", "readOnly", "writeOnly"}
ANY_KW = {"const", "default"}
KNOWN_KW = (SCHEMA_KW | SCHEMA_MAP_KW | SCHEMA_LIST_KW | NONNEG_INT_KW | NUMBER_KW | STRING_KW | BOOL_KW
            | ANY_KW | {"type", "enum", "required", "dependentRequired", "examples", "multipleOf", "pattern",
                        "$ref", "$vocabulary"})


def _pointer(doc: object, frag: str) -> bool:
    cur = doc
    for part in [p for p in frag.split("/") if p != ""]:
        part = part.replace("~1", "/").replace("~0", "~")
        if isinstance(cur, dict) and part in cur:
            cur = cur[part]
        elif isinstance(cur, list) and part.isdigit() and int(part) < len(cur):
            cur = cur[int(part)]
        else:
            return False
    return True


def meta_check(doc: object, ids: set[str] | None = None) -> list[str]:
    """Structural check of a JSON Schema 2020-12 document. Returns problems as 'path: message'."""
    problems: list[str] = []
    ids = ids or set()
    if not isinstance(doc, dict):
        return ["/: root schema must be an object"]
    if doc.get("$schema") != META_2020_12:
        problems.append(f"/: $schema must be {META_2020_12}")
    if not isinstance(doc.get("$id"), str) or not doc.get("$id"):
        problems.append("/: missing $id")
    base = str(doc.get("$id", ""))

    def is_schema(v: object) -> bool:
        return isinstance(v, (bool, dict))

    def walk(s: object, at: str) -> None:
        if isinstance(s, bool):
            return
        if not isinstance(s, dict):
            problems.append(f"{at}: schema must be an object or boolean")
            return
        for k, v in s.items():
            here = f"{at}/{k}"
            if k not in KNOWN_KW and not k.startswith("x-"):
                problems.append(f"{here}: unknown keyword (typo?)")
                continue
            if k in SCHEMA_KW:
                if not is_schema(v):
                    problems.append(f"{here}: must be a schema")
                else:
                    walk(v, here)
            elif k in SCHEMA_MAP_KW:
                if not isinstance(v, dict):
                    problems.append(f"{here}: must be an object of schemas")
                    continue
                for pk, pv in v.items():
                    if k == "patternProperties":
                        try:
                            re.compile(pk)
                        except re.error as exc:
                            problems.append(f"{here}/{pk}: invalid pattern: {exc}")
                    if not is_schema(pv):
                        problems.append(f"{here}/{pk}: must be a schema")
                    else:
                        walk(pv, f"{here}/{pk}")
            elif k in SCHEMA_LIST_KW:
                if not isinstance(v, list) or not v:
                    problems.append(f"{here}: must be a non-empty array of schemas")
                    continue
                for i, item in enumerate(v):
                    walk(item, f"{here}/{i}")
            elif k in NONNEG_INT_KW:
                if isinstance(v, bool) or not isinstance(v, int) or v < 0:
                    problems.append(f"{here}: must be a non-negative integer")
            elif k in NUMBER_KW:
                if isinstance(v, bool) or not isinstance(v, (int, float)):
                    problems.append(f"{here}: must be a number")
            elif k == "multipleOf":
                if isinstance(v, bool) or not isinstance(v, (int, float)) or v <= 0:
                    problems.append(f"{here}: must be a number > 0")
            elif k in STRING_KW:
                if not isinstance(v, str):
                    problems.append(f"{here}: must be a string")
            elif k in BOOL_KW:
                if not isinstance(v, bool):
                    problems.append(f"{here}: must be a boolean")
            elif k == "type":
                vals = v if isinstance(v, list) else [v]
                if not vals or any(t not in TYPES for t in vals) or len(set(map(str, vals))) != len(vals):
                    problems.append(f"{here}: must be a type name or a non-empty array of unique type names")
            elif k == "enum":
                if not isinstance(v, list) or not v:
                    problems.append(f"{here}: must be a non-empty array")
            elif k == "examples":
                if not isinstance(v, list):
                    problems.append(f"{here}: must be an array")
            elif k == "required":
                if not isinstance(v, list) or any(not isinstance(x, str) for x in v) or len(set(v)) != len(v):
                    problems.append(f"{here}: must be an array of unique strings")
                elif isinstance(s.get("properties"), dict) and s.get("additionalProperties") is False:
                    for r in v:
                        if r not in s["properties"]:
                            problems.append(f"{here}: required {r!r} is not a property and additionalProperties is false")
            elif k == "dependentRequired":
                if not isinstance(v, dict) or any(not isinstance(x, list) for x in v.values()):
                    problems.append(f"{here}: must be an object of string arrays")
            elif k == "pattern":
                if not isinstance(v, str):
                    problems.append(f"{here}: must be a string")
                else:
                    try:
                        re.compile(v)
                    except re.error as exc:
                        problems.append(f"{here}: invalid pattern: {exc}")
            elif k == "$ref":
                if not isinstance(v, str):
                    problems.append(f"{here}: must be a string")
                    continue
                target, _, frag = v.partition("#")
                if target in ("", base):
                    if frag and not _pointer(doc, frag):
                        problems.append(f"{here}: unresolvable local $ref {v!r}")
                elif not frag.startswith("/") and frag:
                    continue  # anchor reference into another document: not resolved here
                else:
                    resolved = target if "://" in target else base.rsplit("/", 1)[0] + "/" + target
                    if ids and resolved not in ids:
                        problems.append(f"{here}: $ref {v!r} does not resolve to a known schema $id")

    walk(doc, "")
    return problems


def check_schemas(errors: list[str]) -> None:
    docs: list[tuple[Path, object]] = []
    for s in sorted((ROOT / "schemas").glob("*/*.json")):
        try:
            docs.append((s, json.loads(s.read_text(encoding="utf-8"))))
        except json.JSONDecodeError as exc:
            errors.append(f"{s.relative_to(ROOT)}: invalid JSON: {exc}")
    seen: dict[str, Path] = {}
    for s, d in docs:
        sid = d.get("$id") if isinstance(d, dict) else None
        if isinstance(sid, str):
            if sid in seen:
                errors.append(f"{s.relative_to(ROOT)}: duplicate $id {sid} (also {seen[sid].relative_to(ROOT)})")
            seen[sid] = s
    for s, d in docs:
        for prob in meta_check(d, set(seen)):
            errors.append(f"{s.relative_to(ROOT)}: {prob}")


# --- stale evidence ------------------------------------------------------------------------------

# Recorded evidence -> the source that produces it. A result older than its producer is stale and
# must be regenerated (`just bench`).
# Producers may be files or directories (any file below a directory counts). The planner results
# depend on the harness and on every workspace crate the planner links.
_PLANNER_SRC = ["crates/planner/src", "crates/ir/src", "crates/solver-protocol/src", "crates/trace-reducer/src"]
EVIDENCE = {
    "benchmarks/results/rolloutbench-model-v0.json": _PLANNER_SRC,
    "benchmarks/results/nfr02-planner-p95.json": ["crates/planner/tests/nfr02_bench.rs", *_PLANNER_SRC],
}

# The command that rewrites each recorded evidence file (see the justfile recipes).
REGENERATE = {
    "benchmarks/results/rolloutbench-model-v0.json": "just bench",
    "benchmarks/results/nfr02-planner-p95.json": "just bench-nfr02",
}


def _dirty() -> set[str] | None:
    try:
        out = subprocess.run(["git", "status", "--porcelain", "--untracked-files=all"], cwd=ROOT,
                             capture_output=True, text=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return None
    return {line[3:].strip().split(" -> ")[-1].strip('"') for line in out.splitlines() if len(line) > 3}


def changed_at(rel: str, dirty: set[str] | None) -> float:
    """Last change time: file mtime when it has uncommitted changes (or git is absent), else the
    commit time of its last commit. For a directory, the latest change of any file below it."""
    p = ROOT / rel
    if p.is_dir():
        files = [f.relative_to(ROOT).as_posix() for f in p.rglob("*") if f.is_file()]
        if dirty is None:
            return max((ROOT / f).stat().st_mtime for f in files) if files else p.stat().st_mtime
        times = [(ROOT / f).stat().st_mtime for f in files if f in dirty]
        try:
            out = subprocess.run(["git", "log", "-1", "--format=%ct", "--", rel], cwd=ROOT,
                                 capture_output=True, text=True, check=True).stdout.strip()
            if out:
                times.append(float(out))
            elif not times:
                times = [(ROOT / f).stat().st_mtime for f in files]
        except (OSError, subprocess.CalledProcessError, ValueError):
            times = [(ROOT / f).stat().st_mtime for f in files]
        return max(times) if times else p.stat().st_mtime
    if dirty is None or rel in dirty:
        return p.stat().st_mtime
    try:
        out = subprocess.run(["git", "log", "-1", "--format=%ct", "--", rel], cwd=ROOT,
                             capture_output=True, text=True, check=True).stdout.strip()
        return float(out) if out else p.stat().st_mtime
    except (OSError, subprocess.CalledProcessError, ValueError):
        return p.stat().st_mtime


def workspace_version() -> str:
    m = re.search(r'^\[workspace\.package\][^\[]*?^version\s*=\s*"([^"]+)"',
                  (ROOT / "Cargo.toml").read_text(encoding="utf-8"), re.M | re.S)
    return m.group(1) if m else ""


def check_stale(errors: list[str], evidence: dict[str, list[str]] | None = None) -> None:
    dirty = _dirty()
    version = workspace_version()
    for result, sources in (evidence or EVIDENCE).items():
        regen = REGENERATE.get(result, "just bench")
        rp = ROOT / result
        if not rp.is_file():
            errors.append(f"{result}: recorded evidence is missing")
            continue
        rt = changed_at(result, dirty)
        for src in sources:
            if not (ROOT / src).exists():
                errors.append(f"{result}: producer {src} is missing")
            elif changed_at(src, dirty) > rt:
                errors.append(f"{result}: stale evidence, older than {src}; regenerate it ({regen})")
        try:
            eng = json.loads(rp.read_text(encoding="utf-8")).get("engine")
        except (json.JSONDecodeError, AttributeError):
            eng = None
        if isinstance(eng, str):
            eng = eng.rsplit("/", 1)[-1]  # "rolloutlab-planner/0.1.0" -> "0.1.0"
        if not isinstance(eng, str) or not eng:
            errors.append(f"{result}: no engine version recorded; regenerate it ({regen})")
        elif version and eng != version:
            errors.append(f"{result}: recorded engine {eng} != workspace version {version}; regenerate it ({regen})")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    mode = ap.add_mutually_exclusive_group()
    mode.add_argument("--trace", action="store_true", help="print the traceability table")
    mode.add_argument("--contracts", action="store_true", help="schema checks only")
    mode.add_argument("--release", action="store_true", help="also fail while any requirement is not implemented")
    args = ap.parse_args(argv)
    errors: list[str] = []
    if args.contracts:
        check_schemas(errors)
        for e in errors:
            print("spec-contract-check:", e, file=sys.stderr)
        n = len(list((ROOT / "schemas").glob("*/*.json")))
        print(f"spec-contract-check: {'FAILED' if errors else 'OK'} - {n} schemas", file=sys.stderr if errors else sys.stdout)
        return 1 if errors else 0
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
            elif not test_declared(p, name, p.read_text(encoding="utf-8")):
                errors.append(f"{rid}: test {name!r} is not declared in {path}")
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

    check_schemas(errors)
    check_stale(errors)

    if args.trace:
        for rid in ids:
            e = tr.get(rid, {})
            tests = e.get("tests", []) or []
            print(f"{rid:<11} {str(e.get('status', '?')):<15} tests={len(tests) if isinstance(tests, list) else 0}"
                  f" gaps={len(e.get('gaps', []) or [])}")
    if args.release:
        for rid in ids:
            st = str(tr.get(rid, {}).get("status", ""))
            if st != "implemented":
                errors.append(f"{rid}: {st} - a release requires every requirement implemented")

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
