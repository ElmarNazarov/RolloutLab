"""RL-FR-29, RL-T-26, RL-NFR-17: transport and polling behaviour of the typed client: only http(s), plain
http only on loopback, problem+json codes surfaced (and UNKNOWN when the body is not JSON), raw bundle
uploads typed as zip, and ``wait`` never assumes success: it times out instead of reporting a pass."""

from __future__ import annotations

import io
import json
import urllib.error
from email.message import Message
from typing import Any

import pytest

from rolloutlab import Client, RolloutLabError
from rolloutlab import client as client_mod


class FakeResponse(io.BytesIO):
    def __enter__(self) -> FakeResponse:
        return self

    def __exit__(self, *a: object) -> None:
        self.close()


class Transport:
    """Fake urlopen: records requests and returns queued (status, body) answers."""

    def __init__(self) -> None:
        self.requests: list[Any] = []
        self.answers: list[tuple[int, bytes]] = []

    def answer(self, body: Any = None, status: int = 200, raw: bytes | None = None) -> None:
        self.answers.append((status, raw if raw is not None else (b"" if body is None else json.dumps(body).encode())))

    def __call__(self, req: Any, timeout: float) -> FakeResponse:
        self.requests.append(req)
        status, body = self.answers.pop(0) if self.answers else (200, b"")
        if status >= 400:
            raise urllib.error.HTTPError(req.full_url, status, "err", Message(), io.BytesIO(body))
        return FakeResponse(body)


@pytest.fixture
def transport(monkeypatch: pytest.MonkeyPatch) -> Transport:
    t = Transport()
    monkeypatch.setattr(client_mod.urllib.request, "urlopen", t)
    return t


@pytest.fixture
def client(transport: Transport) -> Client:
    return Client("https://rl.example.com/", "rlt_test", "demo order")


@pytest.mark.parametrize("url", ["ftp://rl.example.com", "rl.example.com", "https://", "file:///tmp/x"])
def test_base_url_must_be_http_or_https(url: str) -> None:
    with pytest.raises(ValueError, match=r"http\(s\)"):
        Client(url, "rlt_x", "p")


def test_https_remote_and_http_loopback_are_accepted() -> None:
    assert Client("https://rl.example.com/", "t", "p").base == "https://rl.example.com"
    for host in ("localhost", "127.0.0.1", "[::1]"):
        Client(f"http://{host}:8080", "t", "p")


def test_project_is_path_escaped_and_token_sent(client: Client, transport: Transport) -> None:
    transport.answer({"id": "rel_1", "valid": True})
    assert client.validate_release("rel_1") == {"id": "rel_1", "valid": True}
    req = transport.requests[0]
    assert req.full_url == "https://rl.example.com/v1/projects/demo%20order/releases/rel_1/validate"
    assert req.get_method() == "POST" and req.data is None
    assert req.get_header("Authorization") == "Bearer rlt_test" and req.get_header("Content-type") is None


def test_non_json_error_body_is_reported_as_unknown(client: Client, transport: Transport) -> None:
    transport.answer(status=502, raw=b"<html>Bad Gateway</html>")
    with pytest.raises(RolloutLabError) as exc:
        client.campaign("cmp_1")
    assert (exc.value.status, exc.value.code) == (502, "UNKNOWN")
    assert "Bad Gateway" in exc.value.detail


def test_problem_without_code_is_unknown_never_success(client: Client, transport: Transport) -> None:
    transport.answer({"detail": "broken"}, status=500)
    with pytest.raises(RolloutLabError) as exc:
        client.gate("cmp_1")
    assert exc.value.code == "UNKNOWN" and exc.value.detail == "broken"


def test_wait_times_out_instead_of_assuming_success(client: Client, monkeypatch: pytest.MonkeyPatch) -> None:
    polls: list[str] = []

    def stuck(cid: str) -> dict[str, str]:
        polls.append(cid)
        return {"id": cid, "state": "REHEARSING", "verdict": "PENDING"}

    monkeypatch.setattr(client, "campaign", stuck)
    monkeypatch.setattr(client_mod.time, "sleep", lambda s: None)
    with pytest.raises(TimeoutError, match="still REHEARSING"):
        client.wait("cmp_9", timeout=0, poll=0)
    assert polls == ["cmp_9"]


def test_wait_returns_on_block_unless_told_to_keep_polling(client: Client, monkeypatch: pytest.MonkeyPatch) -> None:
    states = iter(["WAITING_APPROVAL", "WAITING_INPUT", "BUDGET_EXHAUSTED"])
    monkeypatch.setattr(client, "campaign", lambda cid: {"id": cid, "state": next(states), "verdict": "PENDING"})
    monkeypatch.setattr(client_mod.time, "sleep", lambda s: None)
    assert client.wait("c", poll=0)["state"] == "WAITING_APPROVAL"
    c = client.wait("c", poll=0, stop_when_blocked=False)
    assert c["state"] == "BUDGET_EXHAUSTED" and c["verdict"] == "PENDING"


def test_events_coverage_and_lifecycle_calls(client: Client, transport: Transport) -> None:
    transport.answer({"items": [{"seq": 4, "type": "STEP"}, {"seq": 5, "type": "VERDICT"}]})
    transport.answer({"verdict": "INCONCLUSIVE", "uncovered": ["edge-1"]})
    transport.answer({"id": "c", "state": "CANCELLED", "verdict": "PENDING"})
    transport.answer({"id": "c", "state": "REHEARSING", "verdict": "PENDING"})
    transport.answer({})
    assert [e["seq"] for e in client.events("c", after=3)] == [4, 5]
    assert client.coverage("c")["verdict"] == "INCONCLUSIVE"
    assert client.cancel("c")["state"] == "CANCELLED"
    assert client.resume("c")["state"] == "REHEARSING"
    assert list(client.events("c")) == []
    urls = [(r.get_method(), r.full_url.split("/demo%20order")[1]) for r in transport.requests]
    assert urls == [
        ("GET", "/campaigns/c/events?format=json&after=3"),
        ("GET", "/campaigns/c/coverage"),
        ("POST", "/campaigns/c/cancel"),
        ("POST", "/campaigns/c/resume"),
        ("GET", "/campaigns/c/events?format=json&after=0"),
    ]


def test_bundles_are_raw_zip_bytes(client: Client, transport: Transport) -> None:
    transport.answer(raw=b"PK\x03\x04zip")
    transport.answer({"verified": False, "reason": "signature"})
    transport.answer({"id": "cmp_r", "state": "QUEUED", "verdict": "PENDING"})
    assert client.download_bundle("b 1") == b"PK\x03\x04zip"
    assert client.inspect_bundle(b"PK") == {"verified": False, "reason": "signature"}
    assert client.replay_bundle(b"PK")["id"] == "cmp_r"
    get, inspect, replay = transport.requests
    assert get.full_url.endswith("/bundles/b%201/download") and get.data is None
    assert inspect.full_url.endswith("/bundles:inspect") and inspect.data == b"PK"
    assert inspect.get_header("Content-type") == "application/zip" and replay.get_header("Content-type") == "application/zip"


def test_json_bodies_are_typed_json(client: Client, transport: Transport) -> None:
    transport.answer({"id": "cmp_1", "state": "QUEUED", "verdict": "PENDING"})
    client.start_campaign("rel_1", mode="model-only", idempotency_key="k1")
    req = transport.requests[0]
    assert req.get_header("Content-type") == "application/json" and req.get_header("Idempotency-key") == "k1"
    assert json.loads(req.data) == {"mode": "model-only"}
