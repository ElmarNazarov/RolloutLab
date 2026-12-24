#!/usr/bin/env python3
"""Spec gate (SD-02, SD-07, SD-09, SD-12): requirements <-> traceability <-> repository consistency.

The Master specification, the extracted requirement texts (requirements.yaml), the constitution and
the RFCs are internal documents kept in a private repository. The gate reads them from RL_INTERNAL_DIR
(default <repo>/.internal, a local clone of ElmarNazarov/RolloutLab-internal with the same relative
paths). Without them it works from the public record specs/revision-manifest.json (requirement IDs,
document digests, RFC statuses; no specification text) and reports the one check that needs the
private text as SKIPPED - never as a pass; --release fails instead.

Checks
  * internal documents present: requirements.yaml is fresh (master_sha256 matches the Master) and
    specs/revision-manifest.json matches the Master, the constitution, the RFCs and requirements.yaml
    (otherwise SKIPPED; a failure under --release);
  * the revision manifest validates against specs/revision-manifest.schema.json;
  * every requirement ID of the manifest appears exactly once in traceability.yaml, and nothing else does;
  * lifecycle (Master §16.3): status is one of planned, specified, ready, implemented, verified,
    accepted, blocked; verified needs tests; verified and accepted carry no gaps; planned,
    specified, ready and blocked list their gaps; accepted needs an approval record whose revision
    matches the entry (docs/approvals, SD-12);
  * links ID -> feature -> task -> test -> PR -> release: features are existing specs/NNN-* folders,
    tasks (T-NNN-XX) exist in that feature's tasks.md, PRs are positive integers, releases are
    existing git tags;
  * artifact paths exist; tests are path::name and name is *declared* in that file (Go/Rust/
    Python function declarations, it(...)/test(...) titles in TypeScript): a name that only
    appears in a comment or as a prefix of another test does not count;
  * FR/T entries have tests, SD entries have artifacts, review or gaps;
  * requirement IDs referenced anywhere in the repository exist (no orphan IDs);
  * every JSON Schema parses, declares the 2020-12 $schema and a unique $id, is valid against the
    Draft 2020-12 meta-schema (full validation with the pinned jsonschema package, formats
    included), has no unknown keyword or empty enum, and every $ref resolves;
  * approvals (SD-07, SD-12): approval records validate against docs/approvals/approval.schema.json;
    document digests and RFC statuses come from the internal files when present, else from the
    revision manifest; an approved document (constitution, Master, RFCs marked Accepted/Approved, accepted entries)
    whose current digest no longer matches its latest approval is an unapproved change (failure);
    a document with no record is reported as awaiting approval (warning);
  * stale evidence: recorded benchmark results are not older than the source that produces them
    and record the current engine version (failure); any other evidence file named in
    traceability.yaml whose producing harness or script changed after it was recorded is listed
    as a warning.

Modes: default (all checks), --trace (print ID, status, features, tasks, tests, PRs, releases),
--contracts (schema checks only), --release (all checks, and fail while any requirement is not
accepted, the constitution/Master are not approved or the internal documents are missing),
--digest SUBJECT (print the revision an approval record of SUBJECT must carry).
Exit code 0 when clean (warnings allowed), 1 otherwise. Needs the jsonschema package pinned in
scripts/spec/requirements.txt.
"""

from __future__ import annotations

import argparse
import functools
import hashlib
import json
import os
import re
import subprocess
import sys
from pathlib import Path
from urllib.parse import urljoin

try:  # SD-07: full Draft 2020-12 validation; the gate refuses to run without it.
    import jsonschema
    import referencing
    import referencing.exceptions
except ImportError:  # pragma: no cover - exercised by test_missing_jsonschema_is_a_clear_error
    jsonschema = None  # type: ignore[assignment]
    referencing = None  # type: ignore[assignment]

ROOT = Path(__file__).resolve().parents[2]
SPEC = ROOT / "docs" / "specifications"
APPROVALS = "docs/approvals"
# Public record of the internal documents (requirement IDs, digests, RFC statuses; no text).
MANIFEST = "specs/revision-manifest.json"
MANIFEST_SCHEMA = "specs/revision-manifest.schema.json"
# Paths inside the internal directory (the same as they were in this repository).
MASTER_REL = "docs/specifications/technical-specification.md"
REQUIREMENTS_REL = "docs/specifications/requirements.yaml"
RFCS_REL = "docs/rfcs"
INTERNAL_ENV = "RL_INTERNAL_DIR"
INTERNAL_HINT = ("internal specification not available: set RL_INTERNAL_DIR or clone "
                 "ElmarNazarov/RolloutLab-internal into .internal")
FRESHNESS = "requirements freshness against the Master"
ID_RE = re.compile(r"\b(RL-(?:FR|NFR|T)-\d{2}|SD-\d{2})\b")
# Master §16.3 lifecycle.
STATUSES = ("planned", "specified", "ready", "implemented", "verified", "accepted", "blocked")
NEEDS_GAPS = {"planned", "specified", "ready", "blocked"}
NO_GAPS = {"verified", "accepted"}
MISSING_JSONSCHEMA = ("the jsonschema package is required for Draft 2020-12 validation: "
                      "pip install --require-hashes -r scripts/spec/requirements.txt")
FEATURE_RE = re.compile(r"^\d{3}-[a-z0-9][a-z0-9-]*$")
TASK_REF_RE = re.compile(r"^T-(\d{3})-(\d+)([a-z]?)$")
TASK_ROW_RE = re.compile(r"^\s*(?:\|\s*|[-*]\s+\[[ xX]\]\s+)(T[\w.-]*?)(?=\s|\|)", re.M)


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


def check_quoting(text: str) -> list[str]:
    """Field values whose double quotes do not pair up (a string missing its closing quote would
    otherwise be read as plain text by the minimal parser)."""
    errs, rid = [], "?"
    for raw in text.splitlines():
        m = re.match(r"^  ([A-Z][A-Z0-9-]+):\s*$", raw)
        if m:
            rid = m.group(1)
            continue
        m = re.match(r"^    ([a-z]+):\s*(.*?)\s*$", raw)
        if not m:
            continue
        val = m.group(2)
        quotes = val.count('"') - val.count('\\"')
        scalar_open = val.startswith('"') and (len(val) < 2 or not val.endswith('"'))
        if quotes % 2 or scalar_open:
            errs.append(f"{rid}: {m.group(1)} has an unterminated double quote")
    return errs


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


def format_flow(items: list[object]) -> str:
    """Inverse of split_flow for the traceability layout."""
    out = []
    for it in items:
        s = str(it)
        out.append(f'"{s}"' if any(c in s for c in ",[]#") or s != s.strip() else s)
    return "[" + ", ".join(out) + "]"


def set_entry_fields(text: str, rid: str, fields: dict[str, list[object]]) -> str:
    """Set (or remove, when the list is empty) flow-list fields of one traceability entry,
    keeping every other line. New fields are appended at the end of the entry."""
    lines = text.split("\n")
    start = next((i for i, l in enumerate(lines) if l.rstrip() == f"  {rid}:"), None)
    if start is None:
        raise KeyError(rid)
    end = start + 1
    while end < len(lines) and (lines[end].startswith("    ") or not lines[end].strip()):
        if not lines[end].strip():
            break
        end += 1
    body = lines[start + 1:end]
    for key, vals in fields.items():
        idx = next((i for i, l in enumerate(body) if l.startswith(f"    {key}:")), None)
        new = f"    {key}: {format_flow(vals)}" if vals else None
        if idx is not None:
            if new is None:
                body.pop(idx)
            else:
                body[idx] = new
        elif new is not None:
            body.append(new)
    return "\n".join(lines[:start + 1] + body + lines[end:])


def tracked_files() -> list[Path]:
    try:
        out = subprocess.run(["git", "ls-files"], cwd=ROOT, capture_output=True, text=True, check=True).stdout
        return [ROOT / p for p in out.splitlines()]
    except (OSError, subprocess.CalledProcessError):
        return [p for p in ROOT.rglob("*") if p.is_file() and ".git" not in p.parts]


def git(*args: str) -> str | None:
    """Output of a git command in ROOT, or None when git or the repository is unavailable."""
    try:
        return subprocess.run(["git", *args], cwd=ROOT, capture_output=True, text=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return None


def as_list(v: object) -> list[str]:
    return [str(x) for x in v] if isinstance(v, list) else []


# --- test declarations -------------------------------------------------------------------------


def test_declared(path: Path, name: str, text: str) -> bool:
    """True when name is declared as a test in text (exact name, not a substring)."""
    n = re.escape(name)
    ext = path.suffix
    if ext == ".go":
        pat = rf"^func\s+(?:\([^)]*\)\s*)?{n}\s*\("
    elif ext == ".rs":
        pat = rf"^\s*(?:pub(?:\([^)]*\))?\s+)?(?:async\s+)?fn\s+{n}\s*[<(]"
    elif ext == ".py":
        pat = rf"^\s*(?:async\s+)?def\s+{n}\s*\("
    elif ext in {".ts", ".tsx", ".js", ".mjs"}:
        pat = rf"^\s*(?:it|test)(?:\.\w+)*\(\s*(['\"\x60]){n}\1"
    else:
        return False
    return re.search(pat, text, re.M) is not None


# --- lifecycle and links -------------------------------------------------------------------------


def check_lifecycle(rid: str, e: dict[str, object]) -> list[str]:
    """Status rules of the Master §16.3 lifecycle (approval of accepted entries: check_approvals)."""
    st = str(e.get("status", ""))
    tests, gaps = as_list(e.get("tests")), as_list(e.get("gaps"))
    if st not in STATUSES:
        return [f"{rid}: invalid status {st!r} (allowed: {', '.join(STATUSES)})"]
    errs = []
    if st in ("verified", "accepted") and not tests:
        errs.append(f"{rid}: {st} entry lists no tests; mark it implemented")
    if st in NO_GAPS and gaps:
        errs.append(f"{rid}: {st} entry lists gaps; mark it implemented")
    if st in NEEDS_GAPS and not gaps:
        errs.append(f"{rid}: {st} entry must list its gaps")
    return errs


def feature_dirs(root: Path | None = None) -> dict[str, Path]:
    """Feature folders specs/NNN-name present now (features added later are picked up as they come)."""
    base = (root or ROOT) / "specs"
    return {p.name: p for p in sorted(base.iterdir()) if p.is_dir() and FEATURE_RE.match(p.name)} if base.is_dir() else {}


def task_ids(tasks_md: str) -> set[str]:
    return set(TASK_ROW_RE.findall(tasks_md))


def task_ref(feature: str, task: str) -> str:
    """specs/004-x tasks.md row T5b -> T-004-05b."""
    m = re.match(r"^T-?(\d+)([a-z]?)$", task)
    if not m:
        return ""
    return f"T-{feature[:3]}-{int(m.group(1)):02d}{m.group(2)}"


def check_links(rid: str, e: dict[str, object], features: dict[str, Path], tags: set[str] | None) -> list[str]:
    errs: list[str] = []
    listed = as_list(e.get("features"))
    for f in listed:
        if f not in features:
            errs.append(f"{rid}: feature {f!r} is not a specs/NNN-name folder")
    for t in as_list(e.get("tasks")):
        m = TASK_REF_RE.match(t)
        if not m:
            errs.append(f"{rid}: task {t!r} must be T-NNN-XX (feature number, task number)")
            continue
        feat = next((f for f in listed if f.startswith(m.group(1) + "-")), None)
        if feat is None or feat not in features:
            errs.append(f"{rid}: task {t} refers to feature {m.group(1)}, which the entry does not list")
            continue
        tf = features[feat] / "tasks.md"
        rows = task_ids(tf.read_text(encoding="utf-8")) if tf.is_file() else set()
        if t not in rows and t not in {task_ref(feat, r) for r in rows}:
            errs.append(f"{rid}: task {t} is not in specs/{feat}/tasks.md")
    for p in as_list(e.get("prs")):
        if not re.fullmatch(r"[1-9]\d*", p):
            errs.append(f"{rid}: PR {p!r} must be a positive integer")
    for r in as_list(e.get("releases")):
        if tags is not None and r not in tags:
            errs.append(f"{rid}: release {r!r} is not a git tag")
    return errs


def git_tags() -> set[str] | None:
    out = git("tag", "--list")
    return None if out is None else {t.strip() for t in out.splitlines() if t.strip()}


# --- approvals (SD-07, SD-12) --------------------------------------------------------------------

DOCUMENTS = {"constitution": ".specify/memory/constitution.md", "master": MASTER_REL}
RFC_STATUS = re.compile(r"^- Status:\s*([A-Za-z]+)", re.M)


# --- internal documents and the public revision manifest -----------------------------------------


def internal_dir(root: Path | None = None) -> Path:
    """Directory holding the internal documents: RL_INTERNAL_DIR, else <repo>/.internal."""
    env = os.environ.get(INTERNAL_ENV, "").strip()
    return Path(env).expanduser().resolve() if env else (root or ROOT) / ".internal"


def internal_available(root: Path | None = None) -> bool:
    return (internal_dir(root) / MASTER_REL).is_file()


def raw_sha256(data: bytes) -> str:
    """master_sha256 of requirements.yaml: hex sha256 with line endings normalised to LF."""
    return hashlib.sha256(data.replace(b"\r\n", b"\n")).hexdigest()


def rfc_files(root: Path | None = None) -> dict[str, Path]:
    """RFC files of the internal directory (rfc-NNNN -> path); 0000 is the template."""
    base = internal_dir(root) / RFCS_REL
    out = {}
    for p in sorted(base.glob("[0-9][0-9][0-9][0-9]-*.md")) if base.is_dir() else []:
        if p.name[:4] != "0000":
            out[f"rfc-{p.name[:4]}"] = p
    return out


def subject_path(subject: str, root: Path | None = None) -> Path | None:
    if subject in DOCUMENTS:
        return internal_dir(root) / DOCUMENTS[subject]
    return rfc_files(root).get(subject)


def text_digest(data: bytes) -> str:
    """sha256 of a text document with line endings normalised (checkouts with CRLF stay equal)."""
    return "sha256:" + hashlib.sha256(data.replace(b"\r\n", b"\n")).hexdigest()


def internal_documents(internal: Path) -> dict[str, dict[str, str]]:
    """Subject -> {path, digest[, sha256 | status]} computed from the internal files."""
    docs: dict[str, dict[str, str]] = {}
    for s, rel in DOCUMENTS.items():
        p = internal / rel
        if p.is_file():
            data = p.read_bytes()
            docs[s] = {"path": rel, "digest": text_digest(data)}
            if s == "master":
                docs[s]["sha256"] = raw_sha256(data)
    base = internal / RFCS_REL
    for p in sorted(base.glob("[0-9][0-9][0-9][0-9]-*.md")) if base.is_dir() else []:
        if p.name[:4] == "0000":
            continue
        data = p.read_bytes()
        m = RFC_STATUS.search(data.decode("utf-8"))
        docs[f"rfc-{p.name[:4]}"] = {"path": f"{RFCS_REL}/{p.name}", "status": m.group(1) if m else "",
                                     "digest": text_digest(data)}
    return docs


def build_manifest(internal: Path, ids: list[str]) -> dict[str, object]:
    """The public revision manifest for the internal documents and the requirement IDs."""
    return {
        "$schema": "./revision-manifest.schema.json",
        "about": ("Public record of the internal specification documents (kept in a private repository): "
                  "requirement IDs, document digests and RFC statuses, no specification text. Generated by "
                  "scripts/spec/extract_requirements.py; checked by scripts/spec/check.py."),
        "version": 1,
        "documents": internal_documents(internal),
        "requirements": list(ids),
    }


def render_manifest(manifest: dict[str, object]) -> str:
    return json.dumps(manifest, indent=2, ensure_ascii=False) + "\n"


def load_manifest(root: Path | None = None) -> tuple[dict[str, object] | None, list[str]]:
    """The revision manifest, validated against its schema (None and errors when unusable)."""
    root = root or ROOT
    p = root / MANIFEST
    if not p.is_file():
        return None, [f"{MANIFEST} is missing: generate it with scripts/spec/extract_requirements.py"]
    try:
        doc = json.loads(p.read_text(encoding="utf-8"))
    except json.JSONDecodeError as exc:
        return None, [f"{MANIFEST}: invalid JSON: {exc}"]
    if jsonschema is None:
        return None, [f"{MANIFEST}: {MISSING_JSONSCHEMA}"]
    schema = json.loads((root / MANIFEST_SCHEMA).read_text(encoding="utf-8"))
    validator = jsonschema.Draft202012Validator(schema, format_checker=jsonschema.Draft202012Validator.FORMAT_CHECKER)
    errs = [f"{MANIFEST}: /{'/'.join(map(str, e.absolute_path))}: {e.message}"
            for e in sorted(validator.iter_errors(doc), key=lambda x: list(x.absolute_path))]
    if errs:
        return None, errs
    ids = doc["requirements"]
    if len(ids) != len(set(ids)):
        return None, [f"{MANIFEST}: duplicate requirement IDs"]
    return doc, []


def check_freshness(internal: Path, manifest: dict[str, object] | None) -> list[str]:
    """requirements.yaml and the revision manifest against the internal documents."""
    errs: list[str] = []
    req = internal / REQUIREMENTS_REL
    if not req.is_file():
        return [f"{REQUIREMENTS_REL} is missing in {internal}: run scripts/spec/extract_requirements.py"]
    sha, ids = parse_requirements(req.read_text(encoding="utf-8"))
    if raw_sha256((internal / MASTER_REL).read_bytes()) != sha:
        errs.append("requirements.yaml is stale: re-run scripts/spec/extract_requirements.py")
    if len(ids) != len(set(ids)):
        errs.append("duplicate IDs in requirements.yaml")
    if manifest is None:
        return errs
    want = build_manifest(internal, ids)
    stale = f"{MANIFEST} is stale"
    fix = "re-run scripts/spec/extract_requirements.py"
    if manifest["requirements"] != want["requirements"]:
        errs.append(f"{stale}: requirement IDs differ from requirements.yaml; {fix}")
    have_docs = manifest["documents"]
    want_docs = want["documents"]
    assert isinstance(have_docs, dict) and isinstance(want_docs, dict)
    for s in sorted(set(have_docs) | set(want_docs)):
        if s not in want_docs:
            errs.append(f"{stale}: {s} is not an internal document; {fix}")
        elif s not in have_docs:
            errs.append(f"{stale}: {s} ({want_docs[s]['path']}) is not recorded; {fix}")
        elif have_docs[s] != want_docs[s]:
            fields = sorted(k for k in set(have_docs[s]) | set(want_docs[s]) if have_docs[s].get(k) != want_docs[s].get(k))
            errs.append(f"{stale}: {s} {', '.join(fields)} changed; {fix}")
    return errs


def documents(root: Path | None = None) -> dict[str, dict[str, str]]:
    """Subject -> record of the internal documents: from the files when they are present, else from
    the public revision manifest (empty when neither is usable)."""
    if internal_available(root):
        return internal_documents(internal_dir(root))
    manifest, _ = load_manifest(root)
    docs = manifest["documents"] if manifest else {}
    return docs if isinstance(docs, dict) else {}


def entry_digest(e: dict[str, object]) -> str:
    """Digest of a traceability entry: every field except status, so moving an approved entry to
    accepted keeps its digest and any other change invalidates the approval."""
    body = {k: e[k] for k in sorted(e) if k != "status"}
    return "sha256:" + hashlib.sha256(json.dumps(body, sort_keys=True, ensure_ascii=False).encode()).hexdigest()


def current_digest(subject: str, tr: dict[str, dict[str, object]], root: Path | None = None) -> str | None:
    if ID_RE.fullmatch(subject):
        return entry_digest(tr[subject]) if subject in tr else None
    d = documents(root).get(subject)
    return d["digest"] if d else None


def digest_at_commit(subject: str, commit: str, root: Path | None = None) -> str | None:
    """Digest of subject as it was at commit (None when git cannot show it). Documents are looked up
    in this repository's history (before they moved out) and then in the internal clone's history."""
    root = root or ROOT
    if ID_RE.fullmatch(subject):
        out = git("show", f"{commit}:docs/specifications/traceability.yaml")
        if out is None:
            return None
        old = parse_traceability(out)
        return entry_digest(old[subject]) if subject in old else None
    d = documents(root).get(subject)
    if d is None:
        return None
    out = git("show", f"{commit}:{d['path']}")
    internal = internal_dir(root)
    if out is None and (internal / ".git").exists():
        env = {k: v for k, v in os.environ.items() if k not in ("GIT_DIR", "GIT_WORK_TREE")}
        try:
            out = subprocess.run(["git", "show", f"{commit}:{d['path']}"], cwd=internal, env=env,
                                 capture_output=True, text=True, check=True).stdout
        except (OSError, subprocess.CalledProcessError):
            out = None
    return None if out is None else text_digest(out.encode())


def parse_record(text: str) -> dict[str, object]:
    """Flat YAML mapping of an approval record: key: value, flow lists, optional quotes, comments."""
    rec: dict[str, object] = {}
    for raw in text.splitlines():
        line = raw.split(" #", 1)[0].rstrip() if not raw.lstrip().startswith("#") else ""
        if not line.strip():
            continue
        m = re.match(r"^([a-z_]+):\s*(.*)$", line)
        if not m:
            rec.setdefault("__invalid__", []).append(raw)  # type: ignore[union-attr]
            continue
        val = m.group(2).strip()
        if val.startswith("[") and val.endswith("]"):
            rec[m.group(1)] = [x.strip().strip("'\"") for x in split_flow(val[1:-1]) if x.strip()]
        else:
            rec[m.group(1)] = val.strip("'\"")
    return rec


def load_approvals(root: Path | None = None) -> tuple[list[dict[str, object]], list[str]]:
    """Approval records in docs/approvals/*.yaml, validated against approval.schema.json."""
    root = root or ROOT
    base = root / APPROVALS
    errs: list[str] = []
    recs: list[dict[str, object]] = []
    files = sorted(base.glob("*.yaml")) if base.is_dir() else []
    if not files:
        return recs, errs
    if jsonschema is None:
        return recs, [f"{APPROVALS}: {MISSING_JSONSCHEMA}"]
    schema = json.loads((base / "approval.schema.json").read_text(encoding="utf-8"))
    validator = jsonschema.Draft202012Validator(schema, format_checker=jsonschema.Draft202012Validator.FORMAT_CHECKER)
    seen: set[str] = set()
    for f in files:
        rel = f.relative_to(root).as_posix()
        rec = parse_record(f.read_text(encoding="utf-8"))
        if "__invalid__" in rec:
            errs.append(f"{rel}: unparsable lines {rec['__invalid__']}")
            continue
        probs = sorted(validator.iter_errors(rec), key=lambda x: list(x.absolute_path))
        for p in probs:
            errs.append(f"{rel}: /{'/'.join(map(str, p.absolute_path))}: {p.message}")
        if probs:
            continue
        if rec["id"] != f.stem:
            errs.append(f"{rel}: id {rec['id']} must match the file name")
            continue
        if rec["id"] in seen:
            errs.append(f"{rel}: duplicate approval id {rec['id']}")
            continue
        seen.add(str(rec["id"]))
        subjects = as_list(rec["subject"])
        if str(rec["revision"]).startswith("sha256:") and len(subjects) != 1:
            errs.append(f"{rel}: a sha256 revision approves exactly one subject; use a commit revision for several")
            continue
        sig = rec.get("signature")
        if isinstance(sig, str) and "://" not in sig and not (root / sig).is_file():
            errs.append(f"{rel}: signature {sig} does not exist")
        rec["__file__"] = rel
        recs.append(rec)
    return recs, errs


def check_approvals(recs: list[dict[str, object]], tr: dict[str, dict[str, object]],
                    root: Path | None = None, skips: list[str] | None = None) -> tuple[list[str], list[str]]:
    """Unapproved changes are errors; documents never approved are warnings (awaiting approval).
    Document digests and RFC statuses come from documents(): the internal files, else the revision
    manifest. A commit revision of a document that only the internal history could verify is added
    to skips (when given) instead of failing while the internal documents are absent."""
    root = root or ROOT
    errs: list[str] = []
    warns: list[str] = []
    docs = documents(root)
    rfcs = {s: d for s, d in docs.items() if s.startswith("rfc-")}
    have_internal = internal_available(root)
    by_subject: dict[str, list[dict[str, object]]] = {}
    for r in recs:
        for s in as_list(r["subject"]):
            if ID_RE.fullmatch(s):
                if s not in tr:
                    errs.append(f"{r['__file__']}: subject {s} is not a known requirement")
                    continue
            elif s not in DOCUMENTS and s not in rfcs:
                errs.append(f"{r['__file__']}: subject {s} is not a known document")
                continue
            if s in DOCUMENTS or s.startswith("rfc-"):
                if r["role"] != "owner":
                    errs.append(f"{r['__file__']}: {s} can only be approved by the owner (role {r['role']})")
                    continue
            by_subject.setdefault(s, []).append(r)

    def latest(s: str) -> dict[str, object] | None:
        rs = by_subject.get(s, [])
        return max(rs, key=lambda r: (str(r["date"]), str(r["id"]))) if rs else None

    def matches(s: str, r: dict[str, object]) -> bool | None:
        rev = str(r["revision"])
        cur = current_digest(s, tr, root)
        if rev.startswith("sha256:"):
            return cur == rev
        old = digest_at_commit(s, rev.split(":", 1)[1], root)
        return None if old is None else old == cur

    def verdict(s: str, must: bool, label: str) -> None:
        r = latest(s)
        if r is None:
            (errs if must else warns).append(f"{label}: awaiting approval (no record in {APPROVALS})")
            return
        if r["decision"] != "approved":
            (errs if must else warns).append(f"{label}: latest decision {r['__file__']} is {r['decision']}")
            return
        ok = matches(s, r)
        if ok is None and skips is not None and not have_internal and not ID_RE.fullmatch(s):
            skips.append(f"{label}: approval {r['__file__']} at {r['revision']}")
        elif ok is None:
            errs.append(f"{label}: cannot verify {r['__file__']}: revision {r['revision']} is not in the git history")
        elif not ok:
            errs.append(f"{label}: unapproved change - the current content no longer matches {r['__file__']} "
                        f"(revision {r['revision']}); the owner must record a new approval")

    for s in DOCUMENTS:
        if s not in docs:
            errs.append(f"{s} ({DOCUMENTS[s]}): no digest in the internal documents or in {MANIFEST}")
            continue
        verdict(s, False, f"{s} ({DOCUMENTS[s]})")
    for s, d in rfcs.items():
        status = d.get("status", "")
        label = f"{s} ({d['path']})"
        approved = status in ("Accepted", "Approved")
        if approved or s in by_subject:
            verdict(s, approved, label)
        elif status == "Proposed":
            warns.append(f"{label}: proposed, awaiting the owner's decision")
    for rid, e in tr.items():
        if e.get("status") == "accepted" or rid in by_subject:
            verdict(rid, e.get("status") == "accepted", f"{rid} (traceability entry)")
    return errs, warns


# --- JSON Schema 2020-12 meta validation (jsonschema) ---------------------------------------------

META_2020_12 = "https://json-schema.org/draft/2020-12/schema"
_KNOWN_EXTRA = {"examples", "$vocabulary", "$comment"}


@functools.lru_cache(maxsize=1)
def _known_keywords() -> frozenset[str]:
    """Every keyword of the 2020-12 vocabularies, read from the meta-schemas jsonschema ships."""
    import jsonschema_specifications

    kws = set(_KNOWN_EXTRA)
    for uri, res in jsonschema_specifications.REGISTRY.items():
        if uri.startswith("https://json-schema.org/draft/2020-12/"):
            kws |= set(res.contents.get("properties", {}))
    return frozenset(kws)


def meta_check(doc: object, registry: object | None = None) -> list[str]:
    """Draft 2020-12 meta validation of one schema document, plus lints the meta-schema allows:
    unknown keywords (typos), empty enum, required names absent from closed properties, and $ref
    targets that do not resolve. Returns problems as 'path: message'."""
    if jsonschema is None:
        return [f"/: {MISSING_JSONSCHEMA}"]
    problems: list[str] = []
    if not isinstance(doc, dict):
        return ["/: root schema must be an object"]
    if doc.get("$schema") != META_2020_12:
        problems.append(f"/: $schema must be {META_2020_12}")
    if not isinstance(doc.get("$id"), str) or not doc.get("$id"):
        problems.append("/: missing $id")
    cls = jsonschema.Draft202012Validator
    meta = cls(cls.META_SCHEMA, format_checker=cls.FORMAT_CHECKER)
    for err in sorted(meta.iter_errors(doc), key=lambda x: list(x.absolute_path)):
        problems.append(f"/{'/'.join(map(str, err.absolute_path))}: {err.message}")
    if problems:
        return problems
    known = _known_keywords()
    base = str(doc["$id"])
    reg = registry if registry is not None else referencing.Registry().with_resource(
        base, referencing.Resource.from_contents(doc, default_specification=referencing.jsonschema.DRAFT202012))
    schema_kw = {"items", "additionalProperties", "not", "if", "then", "else", "contains", "propertyNames",
                 "unevaluatedItems", "unevaluatedProperties", "contentSchema"}
    map_kw = {"properties", "patternProperties", "$defs", "dependentSchemas"}
    list_kw = {"allOf", "anyOf", "oneOf", "prefixItems"}

    def walk(s: object, at: str, uri: str) -> None:
        if not isinstance(s, dict):
            return
        if isinstance(s.get("$id"), str) and at:
            uri = urljoin(uri, s["$id"])
        for k, v in s.items():
            here = f"{at}/{k}"
            if k not in known and not k.startswith("x-"):
                problems.append(f"{here}: unknown keyword (typo?)")
            elif k == "enum" and isinstance(v, list) and not v:
                problems.append(f"{here}: enum must not be empty")
            elif k == "required" and isinstance(s.get("properties"), dict) and s.get("additionalProperties") is False:
                for r in v:
                    if r not in s["properties"]:
                        problems.append(f"{here}: required {r!r} is not a property and additionalProperties is false")
            elif k == "$ref":
                try:
                    reg.resolver(base_uri=uri).lookup(v)  # type: ignore[attr-defined]
                except referencing.exceptions.Unresolvable:
                    problems.append(f"{here}: $ref {v!r} does not resolve")
            if k in schema_kw:
                walk(v, here, uri)
            elif k in map_kw and isinstance(v, dict):
                for pk, pv in v.items():
                    walk(pv, f"{here}/{pk}", uri)
            elif k in list_kw and isinstance(v, list):
                for i, item in enumerate(v):
                    walk(item, f"{here}/{i}", uri)

    walk(doc, "", base)
    return problems


def schema_files(root: Path | None = None) -> list[Path]:
    root = root or ROOT
    extra = [root / APPROVALS / "approval.schema.json", root / MANIFEST_SCHEMA]
    return sorted((root / "schemas").glob("*/*.json")) + [p for p in extra if p.is_file()]


def check_schemas(errors: list[str]) -> None:
    if jsonschema is None:
        errors.append(MISSING_JSONSCHEMA)
        return
    docs: list[tuple[Path, object]] = []
    for s in schema_files():
        try:
            docs.append((s, json.loads(s.read_text(encoding="utf-8"))))
        except json.JSONDecodeError as exc:
            errors.append(f"{s.relative_to(ROOT)}: invalid JSON: {exc}")
    seen: dict[str, Path] = {}
    registry = referencing.Registry()
    for s, d in docs:
        sid = d.get("$id") if isinstance(d, dict) else None
        if isinstance(sid, str):
            if sid in seen:
                errors.append(f"{s.relative_to(ROOT)}: duplicate $id {sid} (also {seen[sid].relative_to(ROOT)})")
            seen[sid] = s
            registry = registry.with_resource(sid, referencing.Resource.from_contents(
                d, default_specification=referencing.jsonschema.DRAFT202012))
    for s, d in docs:
        for prob in meta_check(d, registry):
            errors.append(f"{s.relative_to(ROOT)}: {prob}")


# --- stale evidence ------------------------------------------------------------------------------

# Recorded evidence -> the source that produces it. A result older than its producer is stale and
# must be regenerated (just bench). These are failures; every other evidence file is a warning.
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

# Evidence named in traceability.yaml (results, drill and benchmark reports). Producers are found
# automatically (tracked scripts and harness code that name the file) plus the known ones below.
EVIDENCE_PATH_RE = re.compile(r"((?:benchmarks/results|docs/benchmarks)/[A-Za-z0-9_./-]*[A-Za-z0-9_-])")
EVIDENCE_PRODUCERS = {
    "docs/benchmarks/api-load.md": ["internal/api/load_test.go"],
    "benchmarks/results/lab/rolloutbench-lab-v1.json": ["cmd/rolloutbench-lab", "internal/benchlab", "scripts/bench/lab.sh"],
}
PRODUCER_SUFFIXES = {".py", ".sh", ".go", ".rs", ".js", ".ts", ".mjs"}
# Files that name evidence without producing it (the gate itself, its tests).
NOT_PRODUCERS = {"scripts/spec/check.py", "scripts/spec/test_check.py", "scripts/spec/backfill_prs.py"}
# Test files never produce recorded evidence: a new test below a harness directory does not make
# the evidence that harness recorded stale.
TEST_FILE_RE = re.compile(r"(?:^|/)(?:[^/]+_test\.go|test_[^/]+\.py|[^/]+_test\.py|[^/]+\.(?:test|spec)\.[cm]?[jt]sx?)$")


def is_test_file(rel: str) -> bool:
    return bool(TEST_FILE_RE.search(rel))


def _dirty() -> set[str] | None:
    try:
        out = subprocess.run(["git", "status", "--porcelain", "--untracked-files=all"], cwd=ROOT,
                             capture_output=True, text=True, check=True).stdout
    except (OSError, subprocess.CalledProcessError):
        return None
    return {line[3:].strip().split(" -> ")[-1].strip('"') for line in out.splitlines() if len(line) > 3}


def changed_at(rel: str, dirty: set[str] | None, skip_tests: bool = False) -> float:
    """Last change time: file mtime when it has uncommitted changes (or git is absent), else the
    commit time of its last commit. For a directory, the latest change of any file below it
    (test files left out when skip_tests is set)."""
    p = ROOT / rel
    if p.is_dir():
        files = [f.relative_to(ROOT).as_posix() for f in p.rglob("*") if f.is_file()]
        if skip_tests:
            files = [f for f in files if not is_test_file(f)]
            if not files:
                return 0.0
            if dirty is None:
                return max((ROOT / f).stat().st_mtime for f in files)
            times = [(ROOT / f).stat().st_mtime for f in files if f in dirty]
            try:
                out = subprocess.run(["git", "log", "-1", "--format=%ct", "--", *files], cwd=ROOT,
                                     capture_output=True, text=True, check=True).stdout.strip()
                times.append(float(out) if out else max((ROOT / f).stat().st_mtime for f in files))
            except (OSError, subprocess.CalledProcessError, ValueError):
                times = [(ROOT / f).stat().st_mtime for f in files]
            return max(times)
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


def traced_evidence(tr: dict[str, dict[str, object]]) -> dict[str, list[str]]:
    """Evidence files named anywhere in traceability entries -> the requirement IDs naming them."""
    out: dict[str, list[str]] = {}
    for rid, e in tr.items():
        text = json.dumps(e)
        for m in EVIDENCE_PATH_RE.finditer(text):
            p = m.group(1).rstrip(".")
            if (ROOT / p).is_file() and rid not in out.setdefault(p, []):
                out[p].append(rid)
    return out


def evidence_producers(evidence: str, files: list[str]) -> list[str]:
    """Tracked scripts and harness code that name the evidence file, plus the known producers."""
    name = evidence.rsplit("/", 1)[-1]
    found = list(EVIDENCE_PRODUCERS.get(evidence, []))
    for f in files:
        if f in NOT_PRODUCERS or is_test_file(f) or f == evidence or Path(f).suffix not in PRODUCER_SUFFIXES or f.startswith(("benchmarks/results/", "docs/")):
            continue
        try:
            if name in (ROOT / f).read_text(encoding="utf-8") and f not in found:
                found.append(f)
        except (OSError, UnicodeDecodeError):
            continue
    return found


def stale_evidence_warnings(tr: dict[str, dict[str, object]], files: list[str] | None = None) -> list[str]:
    """Evidence (outside the EVIDENCE failures) recorded before its producing harness last changed."""
    dirty = _dirty()
    if files is None:
        files = [p.relative_to(ROOT).as_posix() for p in tracked_files()]
    warns = []
    for ev, rids in sorted(traced_evidence(tr).items()):
        if ev in EVIDENCE:
            continue
        producers = [p for p in evidence_producers(ev, files) if (ROOT / p).exists()]
        if not producers:
            warns.append(f"{ev} ({', '.join(rids)}): no producing harness or script found; staleness unknown")
            continue
        rt = changed_at(ev, dirty)
        newer = [p for p in producers if changed_at(p, dirty, skip_tests=True) > rt]
        if newer:
            warns.append(f"{ev} ({', '.join(rids)}): possibly stale, recorded before {', '.join(newer)} changed; re-run and record it")
    return warns


# --- main ------------------------------------------------------------------------------------------


def print_trace(ids: list[str], tr: dict[str, dict[str, object]]) -> None:
    def col(v: list[str]) -> str:
        return ",".join(v) if v else "-"

    print(f"{'ID':<11} {'STATUS':<12} {'TESTS':>5} {'GAPS':>4}  FEATURES / TASKS / PRS / RELEASES")
    for rid in ids:
        e = tr.get(rid, {})
        print(f"{rid:<11} {str(e.get('status', '?')):<12} {len(as_list(e.get('tests'))):>5} {len(as_list(e.get('gaps'))):>4}"
              f"  features={col(as_list(e.get('features')))} tasks={col(as_list(e.get('tasks')))}"
              f" prs={col(['#' + p for p in as_list(e.get('prs'))])} releases={col(as_list(e.get('releases')))}")


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    mode = ap.add_mutually_exclusive_group()
    mode.add_argument("--trace", action="store_true", help="print the traceability table")
    mode.add_argument("--contracts", action="store_true", help="schema checks only")
    mode.add_argument("--release", action="store_true", help="also fail while any requirement is not accepted")
    mode.add_argument("--digest", metavar="SUBJECT", help="print the revision an approval of SUBJECT must carry")
    args = ap.parse_args(argv)
    errors: list[str] = []
    warnings: list[str] = []
    if args.contracts:
        check_schemas(errors)
        for e in errors:
            print("spec-contract-check:", e, file=sys.stderr)
        n = len(schema_files())
        print(f"spec-contract-check: {'FAILED' if errors else 'OK'} - {n} schemas (Draft 2020-12 meta validation)",
              file=sys.stderr if errors else sys.stdout)
        return 1 if errors else 0
    manifest, m_errs = load_manifest()
    errors.extend(m_errs)
    ids = [str(i) for i in manifest["requirements"]] if manifest else []  # type: ignore[union-attr]
    spec = ROOT / "docs" / "specifications"
    tr_text = (spec / "traceability.yaml").read_text(encoding="utf-8")
    tr = parse_traceability(tr_text)
    errors.extend(check_quoting(tr_text))
    if args.digest:
        d = current_digest(args.digest, tr)
        if d is None:
            print(f"spec-check: unknown subject {args.digest!r} (constitution, master, rfc-NNNN or a requirement ID)",
                  file=sys.stderr)
            return 1
        if not ID_RE.fullmatch(args.digest) and not internal_available():
            print(f"spec-check: note: digest read from {MANIFEST} ({INTERNAL_HINT})", file=sys.stderr)
        print(d)
        return 0
    skipped: list[str] = []
    internal = internal_dir()
    if internal_available():
        errors.extend(check_freshness(internal, manifest))
    elif os.environ.get(INTERNAL_ENV, "").strip():
        errors.append(f"{INTERNAL_ENV}={internal} does not contain {MASTER_REL}")
    else:
        skipped.append(FRESHNESS)
    known = set(ids)

    if "__duplicates__" in tr:
        errors.append(f"duplicate traceability entries: {tr.pop('__duplicates__')['ids']}")
    for rid in ids:
        if rid not in tr:
            errors.append(f"{rid}: missing from traceability.yaml")
    for rid in tr:
        if rid not in known:
            errors.append(f"{rid}: traceability entry for an unknown requirement")

    features = feature_dirs()
    tags = git_tags()
    if tags is None:
        warnings.append("git is unavailable: release tags were not checked")
    counts: dict[str, int] = {}
    for rid, e in tr.items():
        st = str(e.get("status", ""))
        counts[st] = counts.get(st, 0) + 1
        errors.extend(check_lifecycle(rid, e))
        errors.extend(check_links(rid, e, features, tags))
        artifacts = as_list(e.get("artifacts"))
        tests = as_list(e.get("tests"))
        gaps = as_list(e.get("gaps"))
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

    recs, rec_errs = load_approvals()
    errors.extend(rec_errs)
    approval_skips: list[str] = []
    a_errs, a_warns = check_approvals(recs, tr, skips=approval_skips)
    skipped.extend(f"approval digest check of {s}" for s in approval_skips)
    errors.extend(a_errs)
    warnings.extend(a_warns)

    skip = {spec / "requirements.yaml", spec / "technical-specification.md", spec / "traceability.yaml", ROOT / MANIFEST}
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
    warnings.extend(stale_evidence_warnings(tr))

    if args.trace:
        print_trace(ids, tr)
    if args.release:
        for rid in ids:
            st = str(tr.get(rid, {}).get("status", ""))
            if st != "accepted":
                errors.append(f"{rid}: {st} - a release requires every requirement accepted (SD-09)")
        errors.extend(f"release: {w}" for w in a_warns)
        errors.extend(f"release: {s} needs the internal specification ({INTERNAL_HINT})" for s in skipped)
        skipped = []

    total = len(ids)
    summary = ", ".join(f"{k}={counts[k]}" for k in sorted(counts, key=lambda s: STATUSES.index(s) if s in STATUSES else 99))
    for w in warnings:
        print("spec-check: warning:", w, file=sys.stderr)
    for s in skipped:
        print(f"spec-check: SKIPPED: {s} ({INTERNAL_HINT})")
    skip_note = f", {len(skipped)} check(s) SKIPPED" if skipped else ""
    if errors:
        for e in errors:
            print("spec-check:", e, file=sys.stderr)
        print(f"spec-check: FAILED with {len(errors)} problem(s), {len(warnings)} warning(s){skip_note}; {total} requirements ({summary})",
              file=sys.stderr)
        return 1
    print(f"spec-check: OK - {total} requirements traced ({summary}); {len(warnings)} warning(s){skip_note}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
