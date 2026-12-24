#!/usr/bin/env python3
"""Check the SDD feature folders specs/NNN-*/ (SD-03, SD-07).

Every folder has spec.md, decisions.md, plan.md, checklist.md, tasks.md and analyze.md; task IDs
are T-NNN-MM with NNN the folder number, unique and well formed; every requirement ID mentioned in
a folder exists in docs/specifications/traceability.yaml; every task names at least one
requirement ID; a done task names files, and every file and test path it names exists (a test
written path::name must contain the name); specs/README.md links every folder.
Standard library only.
"""

from __future__ import annotations

import argparse
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
REQUIRED = ("spec.md", "decisions.md", "plan.md", "checklist.md", "tasks.md", "analyze.md")
FOLDER_RE = re.compile(r"^(\d{3})-[a-z0-9]+(?:-[a-z0-9]+)*$")
ID_RE = re.compile(r"\b(RL-(?:FR|NFR|T)-\d{2}|SD-\d{2})\b")
TASK_RE = re.compile(r"^T-(\d{3})-(\d{2})$")
STATUSES = {"done", "open"}
NONE = {"", "—", "-"}
HEADER = ["ID", "Status", "Task", "Requirements", "Files", "Tests", "PR"]


def traceability_ids(text: str) -> set[str]:
    """IDs of the two-level traceability mapping (`  ID:` lines under `entries:`)."""
    return set(re.findall(r"^  ((?:RL-(?:FR|NFR|T)|SD)-\d{2}):\s*$", text, re.M))


def split_items(cell: str) -> list[str]:
    cell = cell.strip()
    if cell in NONE:
        return []
    return [i.strip().strip("`").strip() for i in cell.split(";") if i.strip().strip("`").strip()]


def parse_tasks(text: str) -> tuple[list[dict[str, str]], list[str]]:
    """Rows of the tasks table; errors for a missing or malformed table."""
    rows: list[dict[str, str]] = []
    errors: list[str] = []
    header_seen = False
    for n, raw in enumerate(text.splitlines(), 1):
        line = raw.strip()
        if not line.startswith("|"):
            continue
        cells = [c.strip() for c in line.strip("|").split("|")]
        if cells and cells[0] == "ID":
            if cells != HEADER:
                errors.append(f"line {n}: table header must be {' | '.join(HEADER)}")
            header_seen = True
            continue
        if all(set(c) <= set("-: ") for c in cells):
            continue
        if not header_seen:
            continue
        if len(cells) != len(HEADER):
            errors.append(f"line {n}: expected {len(HEADER)} cells, found {len(cells)}")
            continue
        row = dict(zip(HEADER, cells))
        row["line"] = str(n)
        rows.append(row)
    if not header_seen:
        errors.append("no task table (header | " + " | ".join(HEADER) + " |)")
    elif not rows:
        errors.append("task table has no rows")
    return rows, errors


def check_folder(folder: Path, known: set[str], root: Path = ROOT, seen: dict[str, str] | None = None) -> list[str]:
    seen = {} if seen is None else seen
    rel = folder.relative_to(root).as_posix()
    errors: list[str] = []
    m = FOLDER_RE.match(folder.name)
    if not m:
        return [f"{rel}: folder name must be NNN-short-name (lowercase, digits, hyphens)"]
    number = m.group(1)
    for name in REQUIRED:
        p = folder / name
        if not p.is_file():
            errors.append(f"{rel}: missing {name}")
            continue
        text = p.read_text(encoding="utf-8")
        if not text.strip():
            errors.append(f"{rel}/{name}: empty")
        for rid in sorted(set(ID_RE.findall(text))):
            if rid not in known:
                errors.append(f"{rel}/{name}: requirement {rid} is not in traceability.yaml")
    tasks = folder / "tasks.md"
    if not tasks.is_file():
        return errors
    rows, errs = parse_tasks(tasks.read_text(encoding="utf-8"))
    errors += [f"{rel}/tasks.md: {e}" for e in errs]
    for row in rows:
        tid = row["ID"]
        at = f"{rel}/tasks.md:{row['line']} {tid}"
        tm = TASK_RE.match(tid)
        if not tm:
            errors.append(f"{at}: task id {tid!r} must be T-NNN-MM")
        elif tm.group(1) != number:
            errors.append(f"{at}: task id {tid} does not match folder number {number}")
        elif tm.group(2) == "00":
            errors.append(f"{at}: task id {tid} must start at 01")
        if tid in seen:
            errors.append(f"{at}: duplicate task id {tid} (first in {seen[tid]})")
        else:
            seen[tid] = at
        status = row["Status"]
        if status not in STATUSES:
            errors.append(f"{at}: status {status!r} must be done or open")
        if not row["Task"]:
            errors.append(f"{at}: task description is empty")
        ids = ID_RE.findall(row["Requirements"])
        if not ids:
            errors.append(f"{at}: task names no requirement ID")
        if status != "done":
            continue
        files = split_items(row["Files"])
        if not files:
            errors.append(f"{at}: done task names no file")
        for f in files:
            if not (root / f).exists():
                errors.append(f"{at}: file {f} does not exist")
        for t in split_items(row["Tests"]):
            path, _, name = t.partition("::")
            p = root / path.strip()
            if not p.exists():
                errors.append(f"{at}: test file {path.strip()} does not exist")
            elif name.strip():
                if not p.is_file():
                    errors.append(f"{at}: test {t!r} names a directory")
                elif name.strip() not in p.read_text(encoding="utf-8", errors="replace"):
                    errors.append(f"{at}: test {name.strip()!r} not found in {path.strip()}")
    return errors


def check_all(root: Path = ROOT) -> tuple[list[str], int, int]:
    trace = root / "docs" / "specifications" / "traceability.yaml"
    known = traceability_ids(trace.read_text(encoding="utf-8"))
    specs = root / "specs"
    folders = sorted(p for p in specs.iterdir() if p.is_dir())
    errors: list[str] = []
    seen: dict[str, str] = {}
    tasks = 0
    numbers: dict[str, str] = {}
    for folder in folders:
        errors += check_folder(folder, known, root, seen)
        m = FOLDER_RE.match(folder.name)
        if m:
            if m.group(1) in numbers:
                errors.append(f"specs/{folder.name}: number {m.group(1)} already used by specs/{numbers[m.group(1)]}")
            numbers[m.group(1)] = folder.name
    tasks = len(seen)
    readme = specs / "README.md"
    index = readme.read_text(encoding="utf-8") if readme.is_file() else ""
    for folder in folders:
        if f"({folder.name}/)" not in index:
            errors.append(f"specs/README.md: index does not link {folder.name}/")
    return errors, len(folders), tasks


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--root", type=Path, default=ROOT, help="repository root (tests)")
    args = ap.parse_args(argv)
    errors, folders, tasks = check_all(args.root)
    for e in errors:
        print("spec-features:", e, file=sys.stderr)
    status = "FAILED" if errors else "OK"
    print(f"spec-features: {status} - {folders} feature folders, {tasks} tasks", file=sys.stderr if errors else sys.stdout)
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
