from __future__ import annotations

import json
import time
import urllib.error
import urllib.request
import uuid
from collections.abc import Iterator
from typing import Any, cast
from urllib.parse import quote, urlparse

from .types import Campaign, Candidate, Gate, Result, ServiceToken

TERMINAL_STATES = frozenset({"COMPLETED", "FAILED", "CANCELLED", "POLICY_DENIED", "BUDGET_EXHAUSTED"})
BLOCKED_STATES = frozenset({"WAITING_APPROVAL", "WAITING_INPUT"})


class RolloutLabError(Exception):
    """A problem+json error. ``code`` is stable; ``detail`` is informational only."""

    def __init__(self, status: int, code: str, detail: str, request_id: str = "") -> None:
        super().__init__(f"{status} {code}: {detail} (request {request_id})")
        self.status, self.code, self.detail, self.request_id = status, code, detail, request_id


class Client:
    """Project-scoped client. ``token`` is a user or project service token (``rlt_...``)."""

    def __init__(self, base_url: str, token: str, project: str, timeout: float = 60.0) -> None:
        u = urlparse(base_url)
        if u.scheme not in ("http", "https") or not u.hostname:
            raise ValueError("base_url must be http(s)")
        if u.scheme == "http" and u.hostname not in ("localhost", "127.0.0.1", "::1"):
            raise ValueError("plain http is only allowed for loopback servers")
        self.base, self.token, self.project, self.timeout = base_url.rstrip("/"), token, project, timeout

    # -- transport ---------------------------------------------------------------------------
    def _url(self, path: str, project: str | None = None) -> str:
        return f"{self.base}/v1/projects/{quote(project or self.project, safe='')}{path}"

    def _request(self, method: str, url: str, body: Any = None, headers: dict[str, str] | None = None, raw: bytes | None = None) -> bytes:
        data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
        h = {"Authorization": f"Bearer {self.token}", "Accept": "application/json"}
        if data is not None:
            h["Content-Type"] = "application/zip" if raw is not None else "application/json"
        h.update(headers or {})
        req = urllib.request.Request(url, data=data, method=method, headers=h)  # noqa: S310 - scheme validated in __init__
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:  # noqa: S310
                return cast(bytes, resp.read())
        except urllib.error.HTTPError as e:
            payload = e.read()
            try:
                p = json.loads(payload)
                raise RolloutLabError(e.code, p.get("code", "UNKNOWN"), p.get("detail", ""), p.get("request_id", "")) from None
            except ValueError:
                raise RolloutLabError(e.code, "UNKNOWN", payload[:200].decode(errors="replace")) from None

    def _json(self, method: str, path: str, body: Any = None, headers: dict[str, str] | None = None) -> Any:
        b = self._request(method, self._url(path), body, headers)
        return json.loads(b) if b else None

    # -- releases ----------------------------------------------------------------------------
    def create_release(self, spec_file: str) -> dict[str, Any]:
        return cast(dict[str, Any], self._json("POST", "/releases", {"specFile": spec_file}))

    def validate_release(self, release_id: str) -> dict[str, Any]:
        return cast(dict[str, Any], self._json("POST", f"/releases/{quote(release_id)}/validate"))

    # -- campaigns ---------------------------------------------------------------------------
    def start_campaign(self, release_id: str, mode: str = "full", idempotency_key: str | None = None) -> Campaign:
        """Start (or return the same) campaign. A key is generated when omitted so retries are safe."""
        key = idempotency_key or f"sdk-py-{uuid.uuid4()}"
        return cast(Campaign, self._json("POST", f"/releases/{quote(release_id)}/campaigns", {"mode": mode}, {"Idempotency-Key": key}))

    def start_recovery_trials(
        self, campaign_id: str, candidate_id: str, checkpoints: list[int] | None = None, idempotency_key: str | None = None
    ) -> Campaign:
        """Start on-demand recovery trials for a candidate of a finished campaign (RL-FR-29).

        Checkpoints count completed steps (default: the candidate's default checkpoints). The trial
        campaign reports recovery verdicts but never gates as pass (outcome RECOVERY_TRIALS_ONLY)."""
        key = idempotency_key or f"sdk-py-{uuid.uuid4()}"
        body: dict[str, Any] = {"checkpoints": checkpoints} if checkpoints else {}
        path = f"/campaigns/{quote(campaign_id, safe='')}/candidates/{quote(candidate_id, safe='')}/recovery-trials"
        return cast(Campaign, self._json("POST", path, body, {"Idempotency-Key": key}))

    def campaign(self, campaign_id: str) -> Campaign:
        return cast(Campaign, self._json("GET", f"/campaigns/{quote(campaign_id)}"))

    def wait(self, campaign_id: str, timeout: float = 3600, poll: float = 2.0, stop_when_blocked: bool = True) -> Campaign:
        """Poll until terminal (or blocked on approval/input). Raises TimeoutError; never assumes success."""
        deadline = time.monotonic() + timeout
        while True:
            c = self.campaign(campaign_id)
            if c["state"] in TERMINAL_STATES or (stop_when_blocked and c["state"] in BLOCKED_STATES):
                return c
            if time.monotonic() > deadline:
                raise TimeoutError(f"campaign {campaign_id} still {c['state']}")
            time.sleep(poll)

    def events(self, campaign_id: str, after: int = 0) -> Iterator[dict[str, Any]]:
        page = self._json("GET", f"/campaigns/{quote(campaign_id)}/events?format=json&after={int(after)}")
        yield from page.get("items", [])

    def result(self, campaign_id: str) -> Result:
        return cast(Result, self._json("GET", f"/campaigns/{quote(campaign_id)}/results"))

    def matrix(self, campaign_id: str) -> list[Candidate]:
        return cast(list[Candidate], self._json("GET", f"/campaigns/{quote(campaign_id)}/candidates")["items"])

    def coverage(self, campaign_id: str) -> dict[str, Any]:
        return cast(dict[str, Any], self._json("GET", f"/campaigns/{quote(campaign_id)}/coverage"))

    def gate(self, campaign_id: str) -> Gate:
        return cast(Gate, self._json("GET", f"/campaigns/{quote(campaign_id)}/gate")["gate"])

    def cancel(self, campaign_id: str) -> Campaign:
        return cast(Campaign, self._json("POST", f"/campaigns/{quote(campaign_id)}/cancel"))

    def resume(self, campaign_id: str) -> Campaign:
        return cast(Campaign, self._json("POST", f"/campaigns/{quote(campaign_id)}/resume"))

    def approve(self, campaign_id: str, resource: str, digest: str, comment: str = "") -> Campaign:
        """Approvals are accepted only from authenticated human reviewers (service tokens are refused)."""
        body = {"resource": resource, "digest": digest, "comment": comment}
        return cast(Campaign, self._json("POST", f"/campaigns/{quote(campaign_id)}/approvals", body))

    def set_legal_hold(self, campaign_id: str, hold: bool, reason: str) -> Campaign:
        """Place or release a legal hold (RL-FR-34). A hold blocks artifact deletion and the retention
        sweep. Requires project administration; audited."""
        body = {"hold": hold, "reason": reason}
        return cast(Campaign, self._json("PUT", f"/campaigns/{quote(campaign_id, safe='')}/legal-hold", body))

    def delete_artifacts(self, campaign_id: str, reason: str) -> Campaign:
        """Permanently delete a finished campaign's evidence; metadata and audit stay (RL-FR-34).
        Refused while the campaign runs or is under legal hold. Requires project administration."""
        return cast(Campaign, self._json("POST", f"/campaigns/{quote(campaign_id, safe='')}/artifacts:delete", {"reason": reason}))

    # -- bundles -----------------------------------------------------------------------------
    def download_bundle(self, bundle_id: str) -> bytes:
        return self._request("GET", self._url(f"/bundles/{quote(bundle_id)}/download"))

    def inspect_bundle(self, data: bytes) -> dict[str, Any]:
        return cast(dict[str, Any], json.loads(self._request("POST", self._url("/bundles:inspect"), raw=data)))

    def replay_bundle(self, data: bytes) -> Campaign:
        return cast(Campaign, json.loads(self._request("POST", self._url("/bundles:replay"), raw=data)))

    # -- service tokens (RL-FR-01) --------------------------------------------------------------
    def list_service_tokens(self, project: str | None = None) -> list[ServiceToken]:
        """Service principals of ``project`` (default: this client's project), revoked ones included.
        Requires member.manage (owner or admin); token values are never returned."""
        b = self._request("GET", self._url("/tokens", project))
        return cast(list[ServiceToken], json.loads(b)["items"])

    def revoke_service_token(self, principal_id: str, project: str | None = None) -> None:
        """Revokes a project service token at once (open event streams and downloads included). Idempotent."""
        self._request("DELETE", self._url(f"/tokens/{quote(principal_id, safe='')}", project))

    def rotate_service_token(self, principal_id: str, grace_seconds: int = 0, project: str | None = None) -> dict[str, Any]:
        """Rotates a project service token (RL-FR-01, RL-FR-28): returns ``{"token", "principal", "note"}``
        with the new token, shown once. The old token is revoked at once (``grace_seconds`` 0) or stays
        valid for ``grace_seconds`` (at most 7 days, never past its own expiry) while CI picks up the new
        one. Requires member.manage; a revoked or expired token is ``CONFLICT``."""
        if not 0 <= grace_seconds <= 7 * 24 * 3600:
            raise ValueError("grace_seconds must be between 0 and 604800 (7 days)")
        url = self._url(f"/tokens/{quote(principal_id, safe='')}/rotate", project)
        return cast(dict[str, Any], json.loads(self._request("POST", url, {"graceSeconds": int(grace_seconds)})))


# Operations of internal/api/openapi.yaml this client covers (checked by tests/test_openapi.py).
COVERED = {
    ("post", "/projects/{project}/releases"),
    ("post", "/projects/{project}/releases/{release}/validate"),
    ("post", "/projects/{project}/releases/{release}/campaigns"),
    ("get", "/projects/{project}/campaigns/{campaign}"),
    ("get", "/projects/{project}/campaigns/{campaign}/events"),
    ("get", "/projects/{project}/campaigns/{campaign}/results"),
    ("get", "/projects/{project}/campaigns/{campaign}/candidates"),
    ("get", "/projects/{project}/campaigns/{campaign}/coverage"),
    ("get", "/projects/{project}/campaigns/{campaign}/gate"),
    ("post", "/projects/{project}/campaigns/{campaign}/cancel"),
    ("post", "/projects/{project}/campaigns/{campaign}/resume"),
    ("post", "/projects/{project}/campaigns/{campaign}/approvals"),
    ("put", "/projects/{project}/campaigns/{campaign}/legal-hold"),
    ("post", "/projects/{project}/campaigns/{campaign}/artifacts:delete"),
    ("post", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/recovery-trials"),
    ("get", "/projects/{project}/bundles/{bundle}/download"),
    ("post", "/projects/{project}/bundles:inspect"),
    ("post", "/projects/{project}/bundles:replay"),
    ("get", "/projects/{project}/tokens"),
    ("delete", "/projects/{project}/tokens/{principal}"),
    ("post", "/projects/{project}/tokens/{principal}/rotate"),
}
