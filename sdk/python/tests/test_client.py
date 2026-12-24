"""RL-FR-29, RL-T-26: typed client covers the API, sends idempotency keys, surfaces problem codes."""

from __future__ import annotations

import json
import threading
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any

import pytest
import yaml

from rolloutlab import Client, RolloutLabError
from rolloutlab.client import COVERED

STATE = {"polls": 0}
SEEN: list[dict[str, Any]] = []


class Fake(BaseHTTPRequestHandler):
    def log_message(self, *a: Any) -> None:
        pass

    def _send(self, code: int, body: Any, ctype: str = "application/json") -> None:
        b = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(b)))
        self.end_headers()
        self.wfile.write(b)

    def do_GET(self) -> None:
        SEEN.append({"m": "GET", "p": self.path, "auth": self.headers.get("Authorization")})
        if self.path.endswith("/campaigns/cmp_1"):
            STATE["polls"] += 1
            st = "COMPLETED" if STATE["polls"] >= 2 else "REHEARSING"
            self._send(200, {"id": "cmp_1", "state": st, "verdict": "TESTED_PASS" if st == "COMPLETED" else "PENDING"})
        elif self.path.endswith("/gate"):
            self._send(200, {"gate": {"passed": True, "exitCode": 0, "mode": "strict", "outcome": "TESTED_PASS", "reason": ""}})
        elif self.path.endswith("/projects/demo-order/tokens") or self.path.endswith("/projects/other/tokens"):
            self._send(200, {"items": [{"id": "prn_1", "kind": "service", "subject": "svc:ci", "name": "ci", "revoked": False}]})
        elif self.path.endswith("/candidates"):
            self._send(
                200,
                {"items": [{"id": "cand-01", "origin": "model", "actions": [], "modelVerdict": "MODEL_PASS", "labVerdict": "TESTED_PASS"}]},
            )
        else:
            self._send(
                404, {"type": "x", "title": "NOT_FOUND", "status": 404, "code": "NOT_FOUND", "detail": "nope", "request_id": "req_1"}
            )

    def do_POST(self) -> None:
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n)
        SEEN.append({"m": "POST", "p": self.path, "key": self.headers.get("Idempotency-Key"), "body": body})
        if self.path.endswith("/releases"):
            self._send(201, {"id": "rel_1", "resolved": {"digest": "sha256:x"}})
        elif self.path.endswith("/campaigns"):
            self._send(201, {"id": "cmp_1", "state": "QUEUED", "verdict": "PENDING"})
        elif self.path.endswith("/recovery-trials"):
            self._send(201, {"id": "cmp_2", "state": "QUEUED", "verdict": "PENDING", "mode": "full", "trial": json.loads(body or b"{}")})
        elif self.path.endswith("/tokens/prn_1/rotate"):
            p = {"id": "prn_2", "kind": "service", "subject": "svc:ci", "name": "ci", "revoked": False}
            self._send(201, {"token": "rlt_new", "principal": p, "note": "shown once"})
        elif self.path.endswith("/tokens/prn_gone/rotate"):
            self._send(409, {"code": "CONFLICT", "detail": "token is revoked", "request_id": "req_3"})
        elif self.path.endswith("/artifacts:delete"):
            self._send(200, {"id": "cmp_1", "state": "COMPLETED", "verdict": "TESTED_PASS"})
        elif self.path.endswith("/approvals"):
            self._send(
                403,
                {
                    "type": "x",
                    "title": "POLICY_DENIED",
                    "status": 403,
                    "code": "POLICY_DENIED",
                    "detail": "approvals require an authenticated human reviewer",
                    "request_id": "req_2",
                },
            )
        else:
            self._send(404, {"code": "NOT_FOUND", "detail": "", "request_id": ""})

    def do_PUT(self) -> None:
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        SEEN.append({"m": "PUT", "p": self.path, "body": body})
        if self.path.endswith("/campaigns/cmp_1/legal-hold"):
            self._send(200, {"id": "cmp_1", "state": "COMPLETED", "verdict": "TESTED_PASS"})
        else:
            self._send(403, {"code": "POLICY_DENIED", "detail": "needs project administration", "request_id": "req_4"})

    def do_DELETE(self) -> None:
        SEEN.append({"m": "DELETE", "p": self.path, "auth": self.headers.get("Authorization")})
        if self.path.endswith("/tokens/prn_1"):
            self.send_response(204)
            self.end_headers()
        else:
            self._send(404, {"code": "NOT_FOUND", "detail": "principal not found", "request_id": "req_3"})


@pytest.fixture
def client() -> Client:
    srv = HTTPServer(("127.0.0.1", 0), Fake)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    return Client(f"http://127.0.0.1:{srv.server_port}", "rlt_test", "demo-order")


def test_flow(client: Client) -> None:
    rel = client.create_release("release.yaml")
    job = client.start_campaign(rel["id"])
    assert SEEN[-1]["key"] and SEEN[-1]["key"].startswith("sdk-py-")
    done = client.wait(job["id"], poll=0.01)
    assert done["state"] == "COMPLETED"
    assert client.matrix("cmp_1")[0]["labVerdict"] == "TESTED_PASS"
    assert client.gate("cmp_1")["exitCode"] == 0
    assert all(s.get("auth") in (None, "Bearer rlt_test") for s in SEEN)


def test_problem_codes(client: Client) -> None:
    with pytest.raises(RolloutLabError) as e:
        client.approve("cmp_1", "recipe:x", "sha256:" + "0" * 64)
    assert e.value.code == "POLICY_DENIED" and e.value.request_id == "req_2"
    with pytest.raises(RolloutLabError) as e2:
        client.result("cmp_missing")
    assert e2.value.status == 404


def test_service_tokens(client: Client) -> None:
    """RL-FR-01, RL-FR-28: list and revoke project service tokens (token values are never returned)."""
    toks = client.list_service_tokens()
    assert SEEN[-1]["m"] == "GET" and SEEN[-1]["p"] == "/v1/projects/demo-order/tokens"
    assert toks[0]["id"] == "prn_1" and toks[0]["revoked"] is False and "token" not in toks[0]
    client.list_service_tokens("other")
    assert SEEN[-1]["p"] == "/v1/projects/other/tokens"
    assert client.revoke_service_token("prn_1") is None
    assert SEEN[-1]["m"] == "DELETE" and SEEN[-1]["p"] == "/v1/projects/demo-order/tokens/prn_1"
    assert SEEN[-1]["auth"] == "Bearer rlt_test"
    with pytest.raises(RolloutLabError) as e:
        client.revoke_service_token("prn/../x")
    assert e.value.code == "NOT_FOUND"
    assert SEEN[-1]["p"] == "/v1/projects/demo-order/tokens/prn%2F..%2Fx"


def test_rotate_service_token(client: Client) -> None:
    """RL-FR-01, RL-FR-28: rotate a service token with a grace period; the new token is returned once."""
    r = client.rotate_service_token("prn_1", grace_seconds=3600)
    assert SEEN[-1]["m"] == "POST" and SEEN[-1]["p"] == "/v1/projects/demo-order/tokens/prn_1/rotate"
    assert json.loads(SEEN[-1]["body"]) == {"graceSeconds": 3600}
    assert r["token"].startswith("rlt_new") and r["principal"]["id"] == "prn_2"
    client.rotate_service_token("prn_1")
    assert json.loads(SEEN[-1]["body"]) == {"graceSeconds": 0}
    with pytest.raises(RolloutLabError) as e:
        client.rotate_service_token("prn_gone", project="demo-order")
    assert e.value.code == "CONFLICT"
    n = len(SEEN)
    for bad in (-1, 604801):
        with pytest.raises(ValueError):
            client.rotate_service_token("prn_1", grace_seconds=bad)
    assert len(SEEN) == n  # refused before any request


def test_recovery_trials(client: Client) -> None:
    """RL-FR-29: start on-demand recovery trials for a candidate, with an idempotency key."""
    c = client.start_recovery_trials("cmp_1", "cand-01", [1, 3])
    assert SEEN[-1]["m"] == "POST" and SEEN[-1]["p"] == "/v1/projects/demo-order/campaigns/cmp_1/candidates/cand-01/recovery-trials"
    assert SEEN[-1]["key"] and json.loads(SEEN[-1]["body"]) == {"checkpoints": [1, 3]}
    assert c["id"] == "cmp_2" and c["mode"] == "full"
    client.start_recovery_trials("cmp_1", "cand/x", idempotency_key="k1")
    assert SEEN[-1]["p"].endswith("/candidates/cand%2Fx/recovery-trials") and SEEN[-1]["key"] == "k1"


def test_retention(client: Client) -> None:
    """RL-FR-34, RL-FR-29: legal hold and artifact deletion send the reason and surface denials."""
    assert client.set_legal_hold("cmp_1", True, "review")["id"] == "cmp_1"
    assert SEEN[-1]["m"] == "PUT" and SEEN[-1]["p"] == "/v1/projects/demo-order/campaigns/cmp_1/legal-hold"
    assert json.loads(SEEN[-1]["body"]) == {"hold": True, "reason": "review"}
    assert client.delete_artifacts("cmp_1", "expired")["id"] == "cmp_1"
    assert SEEN[-1]["m"] == "POST" and SEEN[-1]["p"] == "/v1/projects/demo-order/campaigns/cmp_1/artifacts:delete"
    assert json.loads(SEEN[-1]["body"]) == {"reason": "expired"}
    with pytest.raises(RolloutLabError) as e:
        client.set_legal_hold("cmp_2", False, "done")
    assert e.value.code == "POLICY_DENIED"


def test_plain_http_only_on_loopback() -> None:
    with pytest.raises(ValueError):
        Client("http://rolloutlab.example.com", "t", "p")


def test_openapi_coverage() -> None:
    spec = yaml.safe_load((Path(__file__).resolve().parents[3] / "internal" / "api" / "openapi.yaml").read_text())
    ops = {(m, p) for p, item in spec["paths"].items() for m in item if m in ("get", "post", "put", "delete")}
    missing = COVERED - ops
    assert not missing, f"client targets operations absent from OpenAPI: {missing}"
    core = {o for o in ops if "/campaigns" in o[1] or "/bundles" in o[1]} - {
        ("get", "/projects/{project}/campaigns"),
        ("get", "/projects/{project}/campaigns/{campaign}/graph"),
        ("get", "/projects/{project}/campaigns/{campaign}/evidence/{digest}"),
        ("get", "/projects/{project}/bundles/{bundle}"),
        ("get", "/projects/{project}/bundles/{bundle}/manifest"),
        ("post", "/projects/{project}/bundles/{bundle}/replay"),
        ("post", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/bundle"),
    }
    core = {o for o in core if "/candidates/{candidate}/" not in o[1]}
    assert core <= COVERED, f"uncovered: {core - COVERED}"
