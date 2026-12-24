#!/usr/bin/env python3
"""Backfill PR and release links of docs/specifications/traceability.yaml (SD-02, SD-12).

Every squash commit on main ends with "(#N)" and names requirement IDs in its subject, e.g.
"feat(lab): Kubernetes lab runner and kind end-to-end (RL-FR-35) (#6)". For each requirement the
script records the pull requests whose commit names it (prs) and the release tags that contain any
of those commits (releases, from git tag --contains). Existing values are kept (union), so links
added by hand survive. Run it after a merge and commit the result:

    python3 scripts/spec/backfill_prs.py [--ref origin/main] [--check]

--check exits 1 when the file would change (nothing is written).
"""

from __future__ import annotations

import argparse
import re
import sys

import check

PR_RE = re.compile(r"\(#(\d+)\)\s*$")


def pr_commits(ref: str) -> list[tuple[str, int, list[str]]]:
    """(commit, PR number, requirement IDs of the subject) for first-parent squash commits of ref."""
    out = check.git("log", "--first-parent", "--format=%H%x09%s", ref)
    if out is None:
        raise SystemExit(f"backfill_prs: git log {ref} failed")
    res = []
    for line in out.splitlines():
        sha, _, subject = line.partition("\t")
        m = PR_RE.search(subject)
        if m:
            ids = sorted(set(check.ID_RE.findall(subject[:m.start()])))
            res.append((sha, int(m.group(1)), ids))
    return res


def version_key(tag: str) -> tuple[object, ...]:
    return tuple(int(x) if x.isdigit() else x for x in re.split(r"[.\-]", tag.lstrip("v")))


def links(ref: str) -> dict[str, tuple[set[int], set[str]]]:
    """Requirement ID -> (PR numbers, release tags containing those PR commits)."""
    tags_of: dict[str, set[str]] = {}
    res: dict[str, tuple[set[int], set[str]]] = {}
    for sha, pr, ids in pr_commits(ref):
        if sha not in tags_of:
            out = check.git("tag", "--contains", sha) or ""
            tags_of[sha] = {t.strip() for t in out.splitlines() if re.match(r"^v\d", t.strip())}
        for rid in ids:
            prs, rel = res.setdefault(rid, (set(), set()))
            prs.add(pr)
            rel |= tags_of[sha]
    return res


def backfill(text: str, found: dict[str, tuple[set[int], set[str]]]) -> str:
    tr = check.parse_traceability(text)
    for rid, e in tr.items():
        if rid.startswith("__"):
            continue
        prs, rel = found.get(rid, (set(), set()))
        prs = prs | {int(p) for p in check.as_list(e.get("prs")) if p.isdigit()}
        rel = rel | set(check.as_list(e.get("releases")))
        text = check.set_entry_fields(text, rid, {"prs": sorted(prs), "releases": sorted(rel, key=version_key)})
    return text


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    ap.add_argument("--ref", default="HEAD", help="branch whose first-parent history is read (default HEAD)")
    ap.add_argument("--check", action="store_true", help="exit 1 when traceability.yaml would change")
    args = ap.parse_args(argv)
    path = check.SPEC / "traceability.yaml"
    text = path.read_text(encoding="utf-8")
    new = backfill(text, links(args.ref))
    if args.check:
        print("backfill_prs: up to date" if new == text else "backfill_prs: traceability.yaml is missing PR/release links")
        return 0 if new == text else 1
    if new != text:
        path.write_text(new, encoding="utf-8")
    n = sum(1 for e in check.parse_traceability(new).values() if e.get("prs"))
    print(f"backfill_prs: {n} requirements linked to pull requests")
    return 0


if __name__ == "__main__":
    sys.exit(main())
