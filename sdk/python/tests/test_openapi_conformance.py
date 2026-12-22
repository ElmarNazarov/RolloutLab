"""RL-FR-29, SD-04: the SDK conforms to the versioned OpenAPI document (Master §17.2: SDKs are
generated or validated from OpenAPI).

- Every OpenAPI operation is covered by the client or explicitly excluded with a reason; the client
  targets no operation the document does not define.
- Every TypedDict field exists in its schema (internal/api/openapi.yaml components, or
  schemas/result/campaign-result.v1.schema.json for the result document) with a compatible type,
  the same required-ness and the same enum values.
"""

from __future__ import annotations

import json
import types
import typing
from pathlib import Path
from typing import Any, Literal, NotRequired, Required, get_args, get_origin, get_type_hints, is_typeddict

import pytest
import yaml

from rolloutlab import types as sdk
from rolloutlab.client import COVERED

ROOT = Path(__file__).resolve().parents[3]
OPENAPI: dict[str, Any] = yaml.safe_load((ROOT / "internal" / "api" / "openapi.yaml").read_text(encoding="utf-8"))
RESULT: dict[str, Any] = json.loads((ROOT / "schemas" / "result" / "campaign-result.v1.schema.json").read_text(encoding="utf-8"))

ADMIN = "project and installation administration; done through the CLI or the web UI"
VIEW = "read view not wrapped by this client; use the REST API, CLI or web UI"
EXPORT = "bundles are exported by the campaign pipeline; the SDK downloads them"
STORED_REPLAY = "stored-bundle replay is offered by the CLI, MCP replay_plan and the web UI; the SDK replays uploaded bundles"
EXCLUDED: dict[tuple[str, str], str] = {
    ("get", "/capabilities"): ADMIN,
    ("get", "/worker-pools"): ADMIN,
    ("get", "/projects"): ADMIN,
    ("post", "/projects"): ADMIN,
    ("get", "/projects/{project}"): ADMIN,
    ("get", "/projects/{project}/members"): ADMIN,
    ("put", "/projects/{project}/members/{subject}"): ADMIN,
    ("delete", "/projects/{project}/members/{subject}"): ADMIN,
    ("get", "/tokens"): ADMIN,
    ("delete", "/tokens/{principal}"): ADMIN,
    ("post", "/projects/{project}/tokens"): "token creation returns a secret once; done through the CLI or web UI by an administrator",
    ("get", "/projects/{project}/policies"): ADMIN,
    ("get", "/projects/{project}/sources"): ADMIN,
    ("post", "/projects/{project}/integrations"): ADMIN,
    ("get", "/projects/{project}/audit"): ADMIN,
    ("get", "/projects/{project}/releases"): VIEW,
    ("get", "/projects/{project}/releases/{release}"): VIEW,
    ("get", "/projects/{project}/campaigns"): VIEW,
    ("get", "/projects/{project}/campaigns/{campaign}/graph"): VIEW,
    ("get", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/steps"): VIEW,
    ("get", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/recovery"): VIEW,
    ("get", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/evidence"): VIEW,
    ("get", "/projects/{project}/campaigns/{campaign}/evidence/{digest}"): VIEW,
    ("post", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/bundle"): EXPORT,
    ("get", "/projects/{project}/bundles/{bundle}"): VIEW,
    ("get", "/projects/{project}/bundles/{bundle}/manifest"): VIEW,
    ("post", "/projects/{project}/bundles/{bundle}/replay"): STORED_REPLAY,
    ("post", "/webhooks/{project}/{integration}"): "called by GitHub or GitLab with a signed payload, not by SDK users",
}

# SDK type -> (document, schema name); None is the result document root.
SCHEMAS: dict[str, tuple[str, str | None]] = {
    "Campaign": ("openapi", "Campaign"),
    "Summary": ("openapi", "Summary"),
    "Gate": ("openapi", "Gate"),
    "Approvable": ("openapi", "Approvable"),
    "Problem": ("openapi", "Problem"),
    "ServiceToken": ("openapi", "ServiceToken"),
    "Result": ("result", None),
    "Candidate": ("result", "candidate"),
    "Recovery": ("result", "recovery"),
}


def openapi_ops() -> set[tuple[str, str]]:
    return {(m, p) for p, item in OPENAPI["paths"].items() for m in item if m in ("get", "post", "put", "delete", "patch")}


def test_every_operation_is_covered_or_excluded() -> None:
    ops = openapi_ops()
    assert not COVERED - ops, f"client targets operations absent from OpenAPI: {sorted(COVERED - ops)}"
    assert not set(EXCLUDED) - ops, f"stale exclusions: {sorted(set(EXCLUDED) - ops)}"
    assert not COVERED & set(EXCLUDED), f"covered and excluded: {sorted(COVERED & set(EXCLUDED))}"
    missing = ops - COVERED - set(EXCLUDED)
    assert not missing, f"OpenAPI operations neither covered nor excluded: {sorted(missing)}"
    assert all(reason.strip() for reason in EXCLUDED.values())


def resolve(schema: dict[str, Any], doc: str) -> dict[str, Any]:
    while "$ref" in schema:
        ref: str = schema["$ref"]
        if ref.startswith(RESULT["$id"]) or (doc == "result" and ref.startswith("#/")):
            doc, ref = "result", ref.removeprefix(RESULT["$id"]) or "#"
        node: Any = RESULT if doc == "result" else OPENAPI
        for part in ref.removeprefix("#").strip("/").split("/"):
            if part:
                node = node[part]
        schema = node
    return schema


def schema_of(name: str) -> tuple[dict[str, Any], str]:
    doc, key = SCHEMAS[name]
    if doc == "result":
        return (RESULT if key is None else RESULT["$defs"][key]), "result"
    return OPENAPI["components"]["schemas"][key], "openapi"


def schema_kinds(s: dict[str, Any]) -> tuple[set[str], set[Any] | None]:
    if "enum" in s:
        return {"enum"}, set(s["enum"])
    if "const" in s:
        return {"enum"}, {s["const"]}
    t = s.get("type")
    if t is None:
        return ({"object"} if "properties" in s else {"any"}), None
    return (set(t) if isinstance(t, list) else {t}), None


def sdk_kinds(tp: Any) -> tuple[set[str], set[Any] | None]:
    origin = get_origin(tp)
    if origin in (Required, NotRequired):
        return sdk_kinds(get_args(tp)[0])
    if origin is Literal:
        return {"enum"}, set(get_args(tp))
    if origin in (typing.Union, types.UnionType):
        kinds: set[str] = set()
        values: set[Any] | None = None
        for a in get_args(tp):
            k, v = sdk_kinds(a)
            kinds |= k
            if v is not None:
                values = (values or set()) | v
        return kinds, values
    if origin is list:
        return {"array"}, None
    if origin is dict or is_typeddict(tp):
        return {"object"}, None
    simple = {str: "string", int: "integer", bool: "boolean", float: "number", type(None): "null"}
    if tp in simple:
        return {simple[tp]}, None
    return {"any"}, None


def compatible(field: str, tp: Any, s: dict[str, Any], doc: str) -> list[str]:
    while get_origin(tp) in (Required, NotRequired):
        tp = get_args(tp)[0]
    s = resolve(s, doc)
    sk, sv = schema_kinds(s)
    k, v = sdk_kinds(tp)
    if "any" in k or "any" in sk:
        return []
    errs = []
    if ("null" in k) != ("null" in sk):
        errs.append(f"{field}: nullability differs (sdk {sorted(k)}, schema {sorted(sk)})")
    k, sk = k - {"null"}, sk - {"null"}
    if k == {"enum"}:
        if sk != {"enum"} or v != sv:
            errs.append(f"{field}: enum differs (sdk {sorted(map(str, v or []))}, schema {sorted(map(str, sv or []))})")
    elif k == {"string"} and sk == {"enum"}:
        pass  # a plain string may carry an enum
    elif k == {"integer"} and sk == {"number"}:
        pass
    elif k != sk:
        errs.append(f"{field}: type differs (sdk {sorted(k)}, schema {sorted(sk)})")
    if k == {"array"} and sk == {"array"} and "items" in s and get_args(tp):
        errs += compatible(field + "[]", get_args(tp)[0], s["items"], doc)
    return errs


@pytest.mark.parametrize("name", sorted(SCHEMAS))
def test_type_conforms_to_schema(name: str) -> None:
    td = getattr(sdk, name)
    schema, doc = schema_of(name)
    schema = resolve(schema, doc)
    props: dict[str, Any] = schema.get("properties", {})
    required = set(schema.get("required", []))
    hints = get_type_hints(td, include_extras=True)
    errs: list[str] = []
    for field, tp in hints.items():
        if field not in props:
            errs.append(f"{field}: not in the schema")
            continue
        errs += compatible(field, tp, props[field], doc)
    # Required-ness from the annotations: __required_keys__ misses NotRequired under postponed annotations.
    sdk_required = {f for f, tp in hints.items() if get_origin(tp) is Required or (td.__total__ and get_origin(tp) is not NotRequired)}
    for field in sorted(required - sdk_required):
        errs.append(f"{field}: required by the schema but optional or missing in the SDK")
    for field in sorted(sdk_required - required):
        errs.append(f"{field}: required in the SDK but optional in the schema")
    assert not errs, f"{name} differs from its schema:\n" + "\n".join(errs)


def test_every_sdk_type_is_mapped() -> None:
    tds = {n for n, v in vars(sdk).items() if is_typeddict(v)}
    assert tds == set(SCHEMAS), f"unmapped SDK types: {sorted(tds - set(SCHEMAS))}"


def test_result_gate_matches_openapi_gate() -> None:
    a = OPENAPI["components"]["schemas"]["Gate"]
    b = RESULT["$defs"]["gate"]
    assert a["required"] == b["required"] and a["properties"] == b["properties"]
