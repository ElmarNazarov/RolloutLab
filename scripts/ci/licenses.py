#!/usr/bin/env python3
"""Third-party licence audit and notices (RL-NFR-19, technical specification 17.4).

Reads what the pinned collectors wrote (scripts/ci/licenses.sh runs them in pinned containers):

  --go-report CSV      go-licenses v2.0.1 report (template scripts/ci/go-licenses.tpl: package,version,licence)
  --go-modules TXT     `go list -deps -f '{{with .Module}}{{.Path}} {{.Version}}{{end}}' ./cmd/...` (sorted)
  --cargo-metadata F   `cargo metadata --locked --format-version 1` of the planner workspace
  --npm LOCK           an npm package-lock.json (lockfileVersion 3); only production packages are judged
  --python JSON        pip-licenses --format json of a venv with only the runtime dependencies

Every shipped component's licence must be allowed (an SPDX expression: OR needs one allowed branch,
AND needs all, X WITH exception counts as X); a component the scanner could not classify fails unless a
reviewed override names its exact version, and a disallowed licence fails unless a reviewed exception
names the package. Then --write OUT writes the notices file, --check OUT fails when OUT is stale.

Standard library only. Exit code 0 when clean, 1 on a disallowed licence or a stale notices file, 2 on
usage errors. Nothing here reads credentials or the network.
"""

from __future__ import annotations

import argparse
import csv
import difflib
import fnmatch
import json
import re
import sys
from dataclasses import dataclass
from pathlib import Path

# Licences compatible with distributing RolloutLab under Apache-2.0 (permissive, attribution only).
# CC-BY-4.0 covers data files (caniuse-lite's browser tables, bundled by the web UI build).
ALLOWED = {
    "0BSD",
    "Apache-2.0",
    "BlueOak-1.0.0",
    "BSD-2-Clause",
    "BSD-3-Clause",
    "BSL-1.0",
    "CC-BY-4.0",
    "CC0-1.0",
    "ISC",
    "MIT",
    "MIT-0",
    "PSF-2.0",
    "Python-2.0",
    "Unicode-3.0",
    "Unicode-DFS-2016",
    "Unlicense",
    "Zlib",
}
ALLOWED_EXCEPTIONS = {"LLVM-exception"}


@dataclass(frozen=True)
class Waiver:
    ecosystem: str
    pattern: str  # fnmatch pattern on the package name
    reason: str


# Reviewed exceptions: a package whose licence is not in ALLOWED is accepted only when listed here.
EXCEPTIONS = [
    Waiver(
        "npm",
        "@img/sharp-*",
        "Optional platform packages of sharp (Next.js image optimisation) carrying the prebuilt libvips "
        "shared library under LGPL-3.0-or-later. The library is loaded dynamically, unmodified and "
        "replaceable, which LGPL-3.0 permits next to an Apache-2.0 work; its source is at "
        "https://github.com/lovell/sharp-libvips. Only the web UI image contains it; the release archives "
        "and the control-plane image do not.",
    ),
]


# Reviewed overrides for components the scanner could not classify: (ecosystem, name, version).
OVERRIDES = {
    ("go", "github.com/segmentio/asm", "v1.2.1"): (
        "MIT-0",
        "LICENSE is the MIT No Attribution text, which the go-licenses classifier does not know.",
    ),
}

# pip-licenses reports trove classifiers for older distributions; map the unambiguous ones to SPDX.
PYTHON_NAMES = {
    "MIT License": "MIT",
    "Apache Software License": "Apache-2.0",
    "Python Software Foundation License": "PSF-2.0",
    "ISC License (ISCL)": "ISC",
}
# The packages themselves and the venv's installer are not third-party runtime dependencies.
PYTHON_IGNORED = {"pip", "setuptools", "wheel", "rolloutlab", "rolloutlab-ai"}


@dataclass(frozen=True)
class Component:
    ecosystem: str  # go | cargo | npm | python
    name: str
    version: str  # "" for Python (resolved at install time, see the notices header)
    license: str
    source: str = ""  # where it was found (lockfile, GOOS)


class LicenceError(ValueError):
    pass


_TOKEN = re.compile(r"\s*(\(|\)|[A-Za-z0-9.+\-:]+)")


def _tokens(expr: str) -> list[str]:
    # Legacy crates.io and npm forms: "MIT/Apache-2.0" and "Apache-2.0 / MIT" mean OR.
    expr = re.sub(r"\s*/\s*", " OR ", expr.strip())
    out, pos = [], 0
    while pos < len(expr):
        m = _TOKEN.match(expr, pos)
        if not m:
            raise LicenceError(f"cannot parse licence expression {expr!r}")
        out.append(m.group(1))
        pos = m.end()
        while pos < len(expr) and expr[pos].isspace():
            pos += 1
    if not out:
        raise LicenceError("empty licence expression")
    return out


def allowed(expr: str, allow: set[str] = ALLOWED) -> bool:
    """Whether the SPDX expression is satisfiable with the allowed licences."""
    toks = _tokens(expr)
    pos = 0

    def peek() -> str | None:
        return toks[pos] if pos < len(toks) else None

    def take() -> str:
        nonlocal pos
        if pos >= len(toks):
            raise LicenceError(f"incomplete licence expression {expr!r}")
        pos += 1
        return toks[pos - 1]

    def factor() -> bool:
        t = take()
        if t == "(":
            v = disj()
            if take() != ")":
                raise LicenceError(f"unbalanced parentheses in {expr!r}")
            return v
        if t in (")", "AND", "OR", "WITH"):
            raise LicenceError(f"unexpected {t!r} in {expr!r}")
        ok = t in allow
        if peek() == "WITH":
            take()
            ok = ok and take() in ALLOWED_EXCEPTIONS
        return ok

    def conj() -> bool:
        v = factor()
        while peek() == "AND":
            take()
            v = factor() and v
        return v

    def disj() -> bool:
        v = conj()
        while peek() == "OR":
            take()
            v = conj() or v
        return v

    result = disj()
    if pos != len(toks):
        raise LicenceError(f"trailing tokens in licence expression {expr!r}")
    return result


# ---------- collectors' outputs ----------


def read_go(report: str, modules: str, source: str = "") -> list[Component]:
    """Go modules linked into the binaries, with the licences go-licenses found per package."""
    mods: dict[str, str] = {}
    for line in modules.splitlines():
        parts = line.split()
        if len(parts) == 2:  # the main module has no version and is RolloutLab itself
            mods[parts[0]] = parts[1]
    lic: dict[str, set[str]] = {}
    for row in csv.reader(report.splitlines()):
        if not row:
            continue
        if len(row) != 3:
            raise LicenceError(f"go report row {row!r}: want package,version,licence")
        pkg, _, name = row
        owner = max((m for m in mods if pkg == m or pkg.startswith(m + "/")), key=len, default=None)
        if owner is None:
            raise LicenceError(f"go package {pkg} belongs to no module of the build list")
        lic.setdefault(owner, set()).add(name.strip() or "Unknown")
    out = []
    for mod in sorted(lic):
        names = lic[mod]
        expr = " AND ".join(sorted(names)) if "Unknown" not in names else "Unknown"
        out.append(Component("go", mod, mods[mod], expr, source))
    return out


def read_cargo(metadata: dict) -> list[Component]:
    """Crates compiled into the workspace binaries: normal and build dependencies, never dev ones."""
    members = set(metadata["workspace_members"])
    pkgs = {p["id"]: p for p in metadata["packages"]}
    nodes = {n["id"]: n for n in metadata["resolve"]["nodes"]}
    seen: set[str] = set()
    stack = list(members)
    while stack:
        pid = stack.pop()
        if pid in seen:
            continue
        seen.add(pid)
        for dep in nodes[pid].get("deps", []):
            kinds = {k.get("kind") for k in dep.get("dep_kinds", [])}
            if kinds & {None, "build"}:
                stack.append(dep["pkg"])
    out = []
    for pid in seen - members:
        p = pkgs[pid]
        out.append(Component("cargo", p["name"], p["version"], p.get("license") or "Unknown", "Cargo.lock"))
    return out


def read_npm(lock: dict, source: str) -> list[Component]:
    """Production packages of an npm v3 lockfile (dev and dev-only optional packages are not shipped)."""
    if lock.get("lockfileVersion") != 3:
        raise LicenceError(f"{source}: lockfileVersion {lock.get('lockfileVersion')}, want 3")
    out = []
    for key, p in lock.get("packages", {}).items():
        if not key or p.get("dev") or p.get("devOptional") or p.get("link"):
            continue
        name = p.get("name") or key.rsplit("node_modules/", 1)[-1]
        lic = p.get("license")
        if isinstance(lic, dict):  # legacy {"type": ...}
            lic = lic.get("type")
        out.append(Component("npm", name, p.get("version", ""), lic or "Unknown", source))
    return out


def read_python(entries: list[dict], source: str) -> list[Component]:
    out = []
    for e in entries:
        name = re.sub(r"[-_.]+", "-", e["Name"]).lower()
        if name in PYTHON_IGNORED:
            continue
        lic = PYTHON_NAMES.get(e.get("License", ""), e.get("License", "") or "Unknown")
        out.append(Component("python", name, "", lic, source))
    return out


# ---------- policy ----------


def judge(components: list[Component]) -> tuple[list[Component], list[str], set[str]]:
    """Applies overrides; returns (effective components, problems, exception patterns used)."""
    eff, problems, used = [], [], set()
    for c in components:
        o = OVERRIDES.get((c.ecosystem, c.name, c.version))
        if o is not None and c.license in ("Unknown", ""):
            c = Component(c.ecosystem, c.name, c.version, o[0], c.source)
        eff.append(c)
        try:
            ok = allowed(c.license)
        except LicenceError as e:
            ok, why = False, str(e)
        else:
            why = f"licence {c.license!r} is not allowed"
        if ok:
            continue
        ex = next((x for x in EXCEPTIONS if x.ecosystem == c.ecosystem and fnmatch.fnmatchcase(c.name, x.pattern)), None)
        if ex is not None and c.license != "Unknown":
            used.add(f"{ex.ecosystem}:{ex.pattern}")
            continue
        at = f"{c.name}@{c.version}" if c.version else c.name
        problems.append(f"{c.ecosystem} {at} ({c.source or '-'}): {why}")
    return eff, problems, used


def _dedupe(cs: list[Component]) -> list[Component]:
    best: dict[tuple[str, str, str], Component] = {}
    for c in cs:
        best.setdefault((c.ecosystem, c.name, c.version), c)
    return sorted(best.values(), key=lambda c: (c.ecosystem, c.name.lower(), c.version))


SECTIONS = [
    ("go", "Go modules", "compiled into rolloutlab, rolloutlab-operator and rolloutlab-labproxy (Linux, macOS and Windows builds)"),
    ("cargo", "Rust crates", "compiled into rolloutlab-planner (dev-dependencies excluded)"),
    ("npm", "npm packages", "production dependencies of the web UI (apps/web) and the TypeScript SDK"),
    ("python", "Python packages", "runtime dependencies of rolloutlab-ai and the Python SDK; versions are resolved at install time within the ranges of their pyproject.toml"),
]


def notices(components: list[Component], used: set[str]) -> str:
    cs = _dedupe(components)
    lines = [
        "# Third-party notices",
        "",
        "RolloutLab is licensed under the Apache License 2.0 (see LICENSE). It includes the third-party",
        "components below, each under its own licence (SPDX expressions). Each component's licence text and",
        "copyright notices are in its source distribution at the listed version. The Go standard library",
        "and runtime (BSD-3-Clause) and the Rust standard library (MIT OR Apache-2.0) are compiled into the",
        "binaries as well.",
        "",
        "This file is generated by `scripts/ci/licenses.sh` (`--write`); CI fails when it is out of date or",
        "when a component's licence is not allowed by `scripts/ci/licenses.py` (Rust: `deny.toml`).",
        "",
    ]
    for eco, title, what in SECTIONS:
        rows = [c for c in cs if c.ecosystem == eco]
        if not rows:
            continue
        lines += [f"## {title}", "", f"{len(rows)} components: {what}.", ""]
        if eco == "python":
            lines += ["| Package | Licence |", "| --- | --- |"]
            lines += [f"| {c.name} | {c.license} |" for c in rows]
        else:
            lines += ["| Component | Version | Licence |", "| --- | --- | --- |"]
            lines += [f"| {c.name} | {c.version} | {c.license} |" for c in rows]
        lines.append("")
    exc = [x for x in EXCEPTIONS if f"{x.ecosystem}:{x.pattern}" in used]
    ovr = [(k, v) for k, v in sorted(OVERRIDES.items()) if any((c.ecosystem, c.name, c.version) == k for c in cs)]
    if exc or ovr:
        lines += ["## Reviewed exceptions", ""]
        lines += [f"- {x.ecosystem} `{x.pattern}`: {x.reason}" for x in exc]
        lines += [f"- {k[0]} `{k[1]}` {k[2]} is {v[0]}: {v[1]}" for k, v in ovr]
        lines.append("")
    return "\n".join(lines)


def main(argv: list[str]) -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--go-report", action="append", default=[])
    ap.add_argument("--go-modules", action="append", default=[])
    ap.add_argument("--cargo-metadata")
    ap.add_argument("--npm", action="append", default=[])
    ap.add_argument("--python", action="append", default=[])
    g = ap.add_mutually_exclusive_group()
    g.add_argument("--write", metavar="OUT")
    g.add_argument("--check", metavar="OUT")
    a = ap.parse_args(argv)
    if len(a.go_report) != len(a.go_modules):
        ap.error("every --go-report needs its --go-modules")
    comps: list[Component] = []
    try:
        for rep, mods in zip(a.go_report, a.go_modules):
            comps += read_go(Path(rep).read_text(encoding="utf-8"), Path(mods).read_text(encoding="utf-8"), Path(rep).name)
        if a.cargo_metadata:
            comps += read_cargo(json.loads(Path(a.cargo_metadata).read_text(encoding="utf-8")))
        for lock in a.npm:
            comps += read_npm(json.loads(Path(lock).read_text(encoding="utf-8")), lock)
        for p in a.python:
            comps += read_python(json.loads(Path(p).read_text(encoding="utf-8")), Path(p).name)
    except (OSError, LicenceError, KeyError, json.JSONDecodeError) as e:
        print(f"licenses: {e}", file=sys.stderr)
        return 2
    eff, problems, used = judge(comps)
    by_eco: dict[str, int] = {}
    for c in _dedupe(eff):
        by_eco[c.ecosystem] = by_eco.get(c.ecosystem, 0) + 1
    print("licenses: " + ", ".join(f"{k} {v}" for k, v in sorted(by_eco.items())) + " components")
    for p in problems:
        print(f"licenses: DISALLOWED {p}", file=sys.stderr)
    text = notices(eff, used)
    stale = False
    if a.write:
        Path(a.write).write_text(text, encoding="utf-8", newline="\n")
    elif a.check:
        cur = Path(a.check).read_text(encoding="utf-8") if Path(a.check).exists() else ""
        if cur != text:
            stale = True
            diff = difflib.unified_diff(cur.splitlines(), text.splitlines(), a.check, "generated", lineterm="", n=0)
            print("\n".join(list(diff)[:80]), file=sys.stderr)
            print(f"licenses: {a.check} is out of date; run scripts/ci/licenses.sh --write", file=sys.stderr)
    return 1 if problems or stale else 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
