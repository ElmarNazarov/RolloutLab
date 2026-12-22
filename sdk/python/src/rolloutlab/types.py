"""TypedDicts mirroring the OpenAPI components (internal/api/openapi.yaml)."""

from __future__ import annotations

from typing import Literal, NotRequired, TypedDict

CampaignState = Literal[
    "DRAFT",
    "VALIDATING",
    "WAITING_APPROVAL",
    "WAITING_INPUT",
    "QUEUED",
    "MODELING",
    "PLANNING",
    "PROVISIONING",
    "REHEARSING",
    "RECOVERY_TESTING",
    "VERIFYING",
    "PACKAGING",
    "COMPLETED",
    "BUDGET_EXHAUSTED",
    "POLICY_DENIED",
    "FAILED",
    "CANCELLING",
    "CANCELLED",
    "RETRYING",
]
Verdict = Literal[
    "PENDING",
    "TESTED_PASS",
    "MODEL_ONLY",
    "MODEL_UNSAFE",
    "OBSERVED_UNSAFE",
    "NO_TESTED_PLAN",
    "INCONCLUSIVE",
    "UNSUPPORTED",
    "INFRA_ERROR",
]


# "class" is a Python keyword, so this TypedDict uses the functional syntax to match the JSON key.
Approvable = TypedDict("Approvable", {"resource": str, "class": str, "digest": str})


class Gate(TypedDict):
    passed: bool
    exitCode: int
    mode: str
    outcome: str
    reason: str


class Summary(TypedDict):
    selectedCandidate: NotRequired[str]
    candidates: int
    counterexamples: int
    gate: Gate


class Campaign(TypedDict):
    id: str
    project: str
    release: str
    state: CampaignState
    verdict: Verdict
    mode: str
    attempt: int
    pendingApproval: NotRequired[list[Approvable]]
    waitingFor: NotRequired[list[dict[str, str]]]
    bundleId: NotRequired[str]
    resultDigest: NotRequired[str]
    summary: NotRequired[Summary]


class Recovery(TypedDict):
    afterSteps: int
    verdict: str
    method: NotRequired[str]


class Candidate(TypedDict):
    id: str
    origin: str
    actions: list[str]
    modelVerdict: str
    labVerdict: str
    recovery: NotRequired[list[Recovery]]


class Result(TypedDict):
    resultVersion: str
    campaignId: str
    project: str
    release: str
    state: CampaignState
    verdict: Verdict
    selectedCandidate: str | None
    candidates: list[Candidate]
    coverage: dict[str, object]
    negativeControl: str
    gate: Gate
    digests: dict[str, str]


class Problem(TypedDict):
    type: str
    title: str
    status: int
    code: str
    detail: str
    request_id: str
    fields: NotRequired[dict[str, str]]


class ServiceToken(TypedDict):
    """A project service principal. Token values are never returned after creation."""

    id: str
    kind: str
    subject: str
    name: str
    project: NotRequired[str]
    scopes: NotRequired[list[str]]
    revoked: bool
    createdAt: str
    expiresAt: NotRequired[str]
