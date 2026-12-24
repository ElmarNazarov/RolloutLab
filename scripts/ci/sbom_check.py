#!/usr/bin/env python3
"""Checks an SPDX 2.x JSON SBOM written by syft (RL-NFR-19, technical specification 17.4: SBOM in CI).

  sbom_check.py SBOM.spdx.json --require golang --require cargo=20 [--expect pkg:golang/github.com/go-chi/chi/v5]

--require TYPE[=MIN]  at least MIN (default 1) packages whose package URL has that type (pkg:TYPE/...)
--expect PREFIX       some package URL starts with PREFIX

Prints the package count per package URL type. Standard library only. Exit code 0 when every
requirement holds, 1 otherwise, 2 on usage errors or an unreadable or non-SPDX file.
"""

from __future__ import annotations

import argparse
import json
import sys
from collections import Counter
from pathlib import Path


def purls(doc: dict) -> list[str]:
    out = []
    for p in doc.get("packages", []):
        for r in p.get("externalRefs", []):
            if r.get("referenceType") == "purl" and isinstance(r.get("referenceLocator"), str):
                out.append(r["referenceLocator"])
    return out


def type_counts(doc: dict) -> Counter[str]:
    c: Counter[str] = Counter()
    for u in purls(doc):
        if u.startswith("pkg:") and "/" in u:
            c[u[4:].split("/", 1)[0]] += 1
    return c


def check(doc: dict, require: list[str], expect: list[str]) -> list[str]:
    if not str(doc.get("spdxVersion", "")).startswith("SPDX-2."):
        return [f"not an SPDX 2.x document (spdxVersion {doc.get('spdxVersion')!r})"]
    counts, problems = type_counts(doc), []
    for r in require:
        name, _, n = r.partition("=")
        want = int(n) if n else 1
        if counts[name] < want:
            problems.append(f"{counts[name]} pkg:{name} packages, want at least {want}")
    all_purls = purls(doc)
    for e in expect:
        if not any(u.startswith(e) for u in all_purls):
            problems.append(f"no package URL starts with {e}")
    return problems


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("sbom")
    ap.add_argument("--require", action="append", default=[])
    ap.add_argument("--expect", action="append", default=[])
    a = ap.parse_args(argv)
    try:
        doc = json.loads(Path(a.sbom).read_text(encoding="utf-8"))
        for r in a.require:
            _, _, n = r.partition("=")
            if n and not n.isdigit():
                raise ValueError(f"--require {r}: MIN must be a number")
    except (OSError, ValueError) as e:
        print(f"sbom_check: {e}", file=sys.stderr)
        return 2
    counts = type_counts(doc)
    print(f"sbom_check: {a.sbom}: " + ", ".join(f"pkg:{k} {v}" for k, v in sorted(counts.items())))
    problems = check(doc, a.require, a.expect)
    for p in problems:
        print(f"sbom_check: {a.sbom}: {p}", file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
