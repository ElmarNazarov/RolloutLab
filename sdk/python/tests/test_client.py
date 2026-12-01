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
