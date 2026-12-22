"""Deterministic, model-free extraction of hypotheses from a registry (provider-off workflow).

It reads only files inside the registry directory, with size limits, and never executes them.
"""

from __future__ import annotations

import re
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import yaml

from .provider import Snippet
from .schemas import (
    Evidence,
    Expect,
    MissingInput,
    NoOrphans,
    NotNull,
    SuggestedEdge,
    SuggestedInvariant,
    Unique,
)

MAX_FILE_BYTES = 256 * 1024
MAX_SNIPPETS = 64
CODE_SUFFIXES = {".py", ".go", ".ts", ".js", ".java", ".kt", ".rb", ".sql", ".cs"}


class RegistryError(Exception):
    pass


def _safe_child(root: Path, rel: str) -> Path:
    p = (root / rel).resolve()
    if root != p and root not in p.parents:
        raise RegistryError(f"path escapes registry: {rel}")
    # resolve() has already followed links, so check the path as written, component by component.
    cur = root
    for part in Path(rel).parts:
        cur = cur / part
        if cur.is_symlink():
            raise RegistryError(f"symlinks are not followed: {rel}")
    return p


def _read(root: Path, rel: str) -> str:
    p = _safe_child(root, rel)
    if not p.is_file() or p.stat().st_size > MAX_FILE_BYTES:
        raise RegistryError(f"unreadable or too large: {rel}")
    return p.read_text(encoding="utf-8", errors="replace")


@dataclass
class Registry:
    root: Path
    project: dict[str, Any]

    @classmethod
    def load(cls, path: str | Path) -> Registry:
        root = Path(path).resolve()
        doc = yaml.safe_load(_read(root, "rolloutlab.yaml"))
        if not isinstance(doc, dict) or doc.get("kind") != "Project":
            raise RegistryError("rolloutlab.yaml is not a Project")
        return cls(root=root, project=doc)

    @property
    def id(self) -> str:
        return str(self.project["id"])

    def sql_recipes(self) -> list[tuple[str, str]]:
        out = []
        for r in self.project.get("recipes", []) or []:
            if r.get("kind") == "sql" and r.get("file"):
                out.append((str(r["id"]), str(r["file"])))
        return out

    def source_paths(self) -> dict[str, dict[str, str]]:
        return dict((self.project.get("topology") or {}).get("sourcePaths") or {})

    def code_files(self, rel_dir: str) -> list[str]:
        base = _safe_child(self.root, rel_dir)
        files = []
        for p in sorted(base.rglob("*")):
            if p.is_file() and not p.is_symlink() and p.suffix in CODE_SUFFIXES and p.stat().st_size <= MAX_FILE_BYTES:
                files.append(p.relative_to(self.root).as_posix())
        return files[:200]

    def read(self, rel: str) -> str:
        return _read(self.root, rel)


_ADD = re.compile(
    r"ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?([a-z_][a-z0-9_]*)\s+ADD\s+(?:COLUMN\s+)?(?:IF\s+NOT\s+EXISTS\s+)?([a-z_][a-z0-9_]*)", re.I
)
_DROP = re.compile(
    r"ALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?([a-z_][a-z0-9_]*)\s+DROP\s+(?:COLUMN\s+)?(?:IF\s+EXISTS\s+)?([a-z_][a-z0-9_]*)", re.I
)
_UNIQUE = re.compile(r"CREATE\s+UNIQUE\s+INDEX\s+(?:IF\s+NOT\s+EXISTS\s+)?\w+\s+ON\s+([a-z_][a-z0-9_]*)\s*\(([^)]+)\)", re.I)
_FK = re.compile(
    r"ALTER\s+TABLE\s+([a-z_][a-z0-9_]*)\s+ADD\s+(?:CONSTRAINT\s+\w+\s+)?FOREIGN\s+KEY\s*\(([a-z_][a-z0-9_]*)\)\s*REFERENCES\s+([a-z_][a-z0-9_]*)\s*\(([a-z_][a-z0-9_]*)\)",
    re.I,
)


def _line_of(text: str, pos: int) -> int:
    return text.count("\n", 0, pos) + 1


@dataclass
class Extraction:
    invariants: list[SuggestedInvariant]
    edges: list[SuggestedEdge]
    missing: list[MissingInput]
    snippets: list[Snippet]


def extract(reg: Registry) -> Extraction:
    invs: dict[str, SuggestedInvariant] = {}
    edges: list[SuggestedEdge] = []
    missing: list[MissingInput] = []
    snippets: list[Snippet] = []
    added: list[tuple[str, str, Evidence]] = []
    dropped: list[tuple[str, str, Evidence]] = []
    for _, rel in reg.sql_recipes():
        try:
            sql = reg.read(rel)
        except RegistryError as e:
            missing.append(MissingInput(kind="migration", ref=rel, need=str(e)[:300]))
            continue
        snippets.append(Snippet(path=rel, commit="worktree", text=sql))
        for m in _ADD.finditer(sql):
            if m.group(2).lower() in ("constraint", "foreign", "primary", "unique", "check"):
                continue
            ev = Evidence(path=rel, line=_line_of(sql, m.start()), kind="static")
            added.append((m.group(1).lower(), m.group(2).lower(), ev))
        for m in _DROP.finditer(sql):
            if m.group(2).lower() in ("constraint", "default", "not"):
                continue
            dropped.append((m.group(1).lower(), m.group(2).lower(), Evidence(path=rel, line=_line_of(sql, m.start()), kind="static")))
        for m in _UNIQUE.finditer(sql):
            cols = [c.strip().lower() for c in m.group(2).split(",")]
            if all(re.fullmatch(r"[a-z_][a-z0-9_]{0,62}", c) for c in cols):
                iid = f"suggested-unique-{m.group(1).lower()}-{'-'.join(cols)}"[:120]
                invs[iid] = SuggestedInvariant(
                    id=iid,
                    rationale=f"migration declares a unique index on {m.group(1)}({', '.join(cols)})",
                    expect=Expect(unique=Unique(table=m.group(1).lower(), columns=cols)),
                    phases=["final"],
                    evidence=[Evidence(path=rel, line=_line_of(sql, m.start()), kind="static")],
                    confidence="high",
                )
        for m in _FK.finditer(sql):
            t, c, rt, rc = (g.lower() for g in m.groups())
            iid = f"suggested-no-orphans-{t}-{c}"
            invs[iid] = SuggestedInvariant(
                id=iid,
                rationale=f"{t}.{c} references {rt}.{rc}",
                expect=Expect(noOrphans=NoOrphans(table=t, column=c, refTable=rt, refColumn=rc)),
                evidence=[Evidence(path=rel, line=_line_of(sql, m.start()), kind="static")],
                confidence="high",
            )
    for table, col, ev in added:
        iid = f"suggested-not-null-{table}-{col}"
        invs[iid] = SuggestedInvariant(
            id=iid,
            rationale=f"new column {table}.{col} is probably expected to be populated after backfill",
            expect=Expect(notNull=NotNull(table=table, column=col)),
            phases=["final"],
            evidence=[ev],
            confidence="medium",
        )
    # Who reads/writes the columns that change? Static text search in each service version's sources.
    watched = {(t, c) for t, c, _ in added + dropped}
    for svc, paths in sorted(reg.source_paths().items()):
        for ver in ("old", "new"):
            rel_dir = paths.get(ver)
            if not rel_dir:
                continue
            try:
                files = reg.code_files(rel_dir)
            except RegistryError as e:
                missing.append(MissingInput(kind="source", ref=f"{svc}@{ver}", need=str(e)[:300]))
                continue
            for f in files:
                text = reg.read(f)
                hit = False
                for table, col in sorted(watched):
                    for m in re.finditer(rf"\b{re.escape(col)}\b", text):
                        line = _line_of(text, m.start())
                        ln = text.splitlines()[line - 1].lower() if text else ""
                        access = "write" if re.search(r"\b(insert|update|set)\b", ln) else "read"
                        edges.append(
                            SuggestedEdge(
                                consumer=f"{svc}@{ver}",
                                resource=f"column:{table}.{col}",
                                access=access,
                                evidence=[Evidence(path=f, line=line, kind="static")],
                                confidence="medium",
                            )
                        )
                        hit = True
                        break
                if hit and len(snippets) < MAX_SNIPPETS:
                    snippets.append(Snippet(path=f, commit="worktree", text=text))
    for im in reg.project.get("images", []) or []:
        if not im.get("digest"):
            lock = reg.root / "rolloutlab.lock.json"
            if not lock.exists() or str(im.get("ref")) not in lock.read_text(encoding="utf-8"):
                missing.append(MissingInput(kind="image", ref=str(im.get("ref")), need="pin the image digest (rolloutlab release pin)"))
    return Extraction(invariants=list(invs.values()), edges=_dedupe_edges(edges), missing=missing, snippets=snippets[:MAX_SNIPPETS])


def _dedupe_edges(edges: list[SuggestedEdge]) -> list[SuggestedEdge]:
    seen: dict[tuple[str, str, str], SuggestedEdge] = {}
    for e in edges:
        seen.setdefault((e.consumer, e.resource, e.access), e)
    return list(seen.values())
