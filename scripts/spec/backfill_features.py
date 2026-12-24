#!/usr/bin/env python3
"""Backfill feature and task links of docs/specifications/traceability.yaml (SD-02, SD-03).

A requirement belongs to a feature folder specs/NNN-name/ when the feature's spec.md title names
it (or, with no ID in the title, the spec.md body does). A task row of that feature's tasks.md
(table row "| T5b | ... | tests |" or checklist "- [x] T3 ...") is linked as T-NNN-XX to every
requirement whose listed tests the row names (path::name or the bare test name) and to every
requirement ID the row itself names. Existing values are kept (union). Folders added later are
picked up on the next run:

    python3 scripts/spec/backfill_features.py [--check]
"""

from __future__ import annotations

import argparse
import re
import sys

import check

ROW_RE = re.compile(r"^\s*(?:\|\s*|[-*]\s+\[[ xX]\]\s+)(T[\w.-]*?)(?=\s|\|)(.*)$", re.M)


def task_rows(md: str) -> list[tuple[str, str, str, str]]:
    """(task id, row text, text naming requirement IDs, text naming tests) per task row. A table
    with Requirements and Tests columns (the Spec Kit layout) is read by column; other rows (older
    tables, checklists) use the whole row for both."""
    cols: dict[str, int] = {}
    rows = []
    for line in md.splitlines():
        cells = [c.strip() for c in line.strip().strip("|").split("|")] if line.lstrip().startswith("|") else []
        if cells and cells[0] in ("ID", "#"):
            cols = {c.lower(): i for i, c in enumerate(cells)}
            continue
        m = ROW_RE.match(line)
        if not m:
            continue
        task, rest = m.group(1), m.group(2)
        if cells and "requirements" in cols and "tests" in cols and len(cells) == len(cols):
            rows.append((task, rest, cells[cols["requirements"]], cells[cols["tests"]]))
        else:
            rows.append((task, rest, rest, rest))
    return rows


def feature_links(tr: dict[str, dict[str, object]]) -> dict[str, tuple[set[str], set[str]]]:
    names: dict[str, set[str]] = {}
    for rid, e in tr.items():
        for t in check.as_list(e.get("tests")):
            names.setdefault(t.split("::", 1)[-1], set()).add(rid)
            names.setdefault(t, set()).add(rid)
    res: dict[str, tuple[set[str], set[str]]] = {}
    for feat, d in check.feature_dirs().items():
        spec = d / "spec.md"
        if spec.is_file():
            text = spec.read_text(encoding="utf-8")
            title = text.splitlines()[0] if text else ""
            for rid in set(check.ID_RE.findall(title) or check.ID_RE.findall(text)):
                if rid in tr:
                    res.setdefault(rid, (set(), set()))[0].add(feat)
        tasks = d / "tasks.md"
        if not tasks.is_file():
            continue
        for task, rest, req_text, test_text in task_rows(tasks.read_text(encoding="utf-8")):
            ref = check.task_ref(feat, task) or (task if check.TASK_REF_RE.match(task) else "")
            if not ref:
                continue
            rids = {r for r in check.ID_RE.findall(req_text) if r in tr}
            for token in re.split(r"[;,]", test_text) + re.findall(r"\b[A-Za-z_]\w*\b", test_text):
                rids |= names.get(token.strip(), set())
            for rid in rids:
                f, t = res.setdefault(rid, (set(), set()))
                f.add(feat)
                t.add(ref)
    return res


def backfill(text: str) -> str:
    tr = check.parse_traceability(text)
    found = feature_links(tr)
    for rid, e in tr.items():
        if rid.startswith("__"):
            continue
        feats, tasks = found.get(rid, (set(), set()))
        feats = feats | set(check.as_list(e.get("features")))
        tasks = tasks | set(check.as_list(e.get("tasks")))
        text = check.set_entry_fields(text, rid, {"features": sorted(feats), "tasks": sorted(tasks)})
    return text


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--check", action="store_true", help="exit 1 when traceability.yaml would change")
    args = ap.parse_args(argv)
    path = check.SPEC / "traceability.yaml"
    text = path.read_text(encoding="utf-8")
    new = backfill(text)
    if args.check:
        print("backfill_features: up to date" if new == text else "backfill_features: feature/task links missing")
        return 0 if new == text else 1
    if new != text:
        path.write_text(new, encoding="utf-8")
    n = sum(1 for e in check.parse_traceability(new).values() if e.get("features"))
    print(f"backfill_features: {n} requirements linked to feature folders")
    return 0


if __name__ == "__main__":
    sys.exit(main())
