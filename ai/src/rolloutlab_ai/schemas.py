"""Pydantic schemas for AI suggestions (RL-FR-32).

Design rules:
* ``extra="forbid"`` everywhere: unknown fields (e.g. ``command``, ``shell``) are rejected.
* Every suggestion carries evidence that must point into a snippet the provider was shown.
* Status is always ``unapproved``; nothing in this package can set it otherwise.
* Confidence is a category, never a probability presented as proof.
"""

from __future__ import annotations

import re
from typing import Annotated, Literal

from pydantic import BaseModel, ConfigDict, Field, field_validator, model_validator

Ident = Annotated[str, Field(pattern=r"^[a-z_][a-z0-9_]{0,62}$")]
SafeID = Annotated[str, Field(pattern=r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$")]
Confidence = Literal["low", "medium", "high"]

# Text that looks like an instruction to execute something is rejected outright.
_SHELLISH = re.compile(
    r"(\$\(|`|\|\s*sh\b|\bsudo\b|\brm\s+-rf\b|\bcurl\b|\bwget\b|\bbash\b|\bpowershell\b|;\s*\w+\s|&&|\bexec\b|\beval\b|"
    r"\bkubectl\b|\bdocker\s+(run|exec)\b|\bpsql\b|DROP\s+DATABASE)",
    re.IGNORECASE,
)


class Strict(BaseModel):
    model_config = ConfigDict(extra="forbid", frozen=True, str_max_length=2000)


def _no_shell(v: str) -> str:
    if _SHELLISH.search(v):
        raise ValueError("free text must not contain executable instructions")
    return v


class Evidence(Strict):
    """A reference into an input snippet: ``path@commit:line``."""

    path: Annotated[str, Field(max_length=512)]
    commit: Annotated[str, Field(max_length=64)] = "worktree"
    line: Annotated[int, Field(ge=1)] | None = None
    kind: Literal["declared", "static", "observed", "hypothesized"] = "hypothesized"

    @field_validator("path")
    @classmethod
    def _safe_path(cls, v: str) -> str:
        if v.startswith("/") or ".." in v.split("/") or "\\" in v or ":" in v:
            raise ValueError("evidence path must be a relative path inside the registry")
        return v

    def ref(self) -> str:
        return f"{self.path}@{self.commit}" + (f":{self.line}" if self.line else "")


class NotNull(Strict):
    table: Ident
    column: Ident


class Unique(Strict):
    table: Ident
    columns: Annotated[list[Ident], Field(min_length=1, max_length=8)]


class NoOrphans(Strict):
    table: Ident
    column: Ident
    refTable: Ident  # noqa: N815 - mirrors the invariant schema
    refColumn: Ident  # noqa: N815


class AckedPresent(Strict):
    table: Ident
    key: Ident


class Expect(Strict):
    notNull: NotNull | None = None  # noqa: N815
    unique: Unique | None = None
    noOrphans: NoOrphans | None = None  # noqa: N815
    ackedPresent: AckedPresent | None = None  # noqa: N815

    @model_validator(mode="after")
    def _exactly_one(self) -> Expect:
        if sum(x is not None for x in (self.notNull, self.unique, self.noOrphans, self.ackedPresent)) != 1:
            raise ValueError("exactly one typed predicate is required")
        return self


class SuggestedInvariant(Strict):
    id: SafeID
    rationale: Annotated[str, Field(max_length=600)]
    expect: Expect
    phases: list[Literal["baseline", "transition", "mixed", "final", "recovery"]] = Field(default_factory=list)
    evidence: Annotated[list[Evidence], Field(min_length=1, max_length=8)]
    confidence: Confidence
    status: Literal["unapproved"] = "unapproved"

    @field_validator("rationale")
    @classmethod
    def _rationale(cls, v: str) -> str:
        return _no_shell(v)

    def observation(self) -> str:
        return "ackLedger" if self.expect.ackedPresent else "sqlReadOnly"


class SuggestedEdge(Strict):
    """A hypothesized dependency, e.g. ``api@old reads orders.status``."""

    consumer: Annotated[str, Field(pattern=r"^[a-z0-9-]{1,63}@(old|new)$")]
    resource: Annotated[str, Field(pattern=r"^(table|column|endpoint|event):[A-Za-z0-9_./-]{1,200}$")]
    access: Literal["read", "write", "produce", "consume"]
    evidence: Annotated[list[Evidence], Field(min_length=1, max_length=8)]
    confidence: Confidence
    status: Literal["unapproved"] = "unapproved"


class SuggestedAction(Strict):
    """A candidate rollout action drawn from the typed action vocabulary; never a command."""

    kind: Literal["deploy", "migrate", "backfill", "flag", "drain", "rollback"]
    target: SafeID
    rationale: Annotated[str, Field(max_length=600)]
    evidence: Annotated[list[Evidence], Field(min_length=1, max_length=8)]
    confidence: Confidence
    status: Literal["unapproved"] = "unapproved"

    @field_validator("rationale")
    @classmethod
    def _rationale(cls, v: str) -> str:
        return _no_shell(v)


class MissingInput(Strict):
    kind: Literal["image", "migration", "contract", "workload", "invariant", "fixture", "source"]
    ref: Annotated[str, Field(max_length=200)]
    need: Annotated[str, Field(max_length=400)]

    @field_validator("need")
    @classmethod
    def _need(cls, v: str) -> str:
        return _no_shell(v)


class Provenance(Strict):
    provider: str
    model: str
    prompt_digest: str
    snippets: int
    input_tokens: int = 0
    output_tokens: int = 0
    redactions: int = 0


class SuggestionSet(Strict):
    api_version: Literal["rolloutlab.io/ai-suggestions/v1"] = "rolloutlab.io/ai-suggestions/v1"
    project: SafeID
    invariants: list[SuggestedInvariant] = Field(default_factory=list, max_length=50)
    edges: list[SuggestedEdge] = Field(default_factory=list, max_length=200)
    actions: list[SuggestedAction] = Field(default_factory=list, max_length=50)
    missing: list[MissingInput] = Field(default_factory=list, max_length=50)
    rejected: list[str] = Field(default_factory=list, max_length=200)
    provenance: Provenance
    note: str = (
        "Suggestions are unapproved hypotheses. They are excluded from verification until a reviewer approves them; "
        "they never decide a verdict."
    )
