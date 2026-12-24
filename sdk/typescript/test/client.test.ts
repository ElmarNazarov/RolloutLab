// RL-FR-29, RL-T-26: typed client, idempotency, problem codes, OpenAPI coverage.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { parse } from "yaml";
import { Client, COVERED, RolloutLabError } from "../src/index.js";

function fake(routes: Record<string, (req: Request) => Response>) {
  const seen: Request[] = [];
  const f = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const req = new Request(input, init);
    seen.push(req);
    const key = `${req.method} ${new URL(req.url).pathname}`;
    const h = routes[key];
    return h ? h(req) : new Response(JSON.stringify({ code: "NOT_FOUND", detail: "nope", request_id: "req_9" }), { status: 404 });
  }) as typeof fetch;
  return { f, seen };
}
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });

describe("Client", () => {
  it("rejects plain http to non-loopback hosts", () => {
    expect(() => new Client({ baseUrl: "http://rl.example.com", project: "p" })).toThrow();
    expect(() => new Client({ baseUrl: "http://127.0.0.1:8480", project: "p" })).not.toThrow();
  });

  it("runs create → start → wait → matrix → gate", async () => {
    let polls = 0;
    const { f, seen } = fake({
      "POST /v1/projects/demo/releases": () => json({ id: "rel_1", resolved: { digest: "d", specDigest: "s" } }, 201),
      "POST /v1/projects/demo/releases/rel_1/campaigns": () => json({ id: "cmp_1", state: "QUEUED", verdict: "PENDING" }, 201),
      "GET /v1/projects/demo/campaigns/cmp_1": () => json({ id: "cmp_1", state: ++polls > 1 ? "COMPLETED" : "PLANNING", verdict: "MODEL_ONLY" }),
      "GET /v1/projects/demo/campaigns/cmp_1/candidates": () => json({ items: [{ id: "c1", origin: "model", actions: [], modelVerdict: "MODEL_PASS", labVerdict: "" }] }),
      "GET /v1/projects/demo/campaigns/cmp_1/gate": () => json({ gate: { passed: false, exitCode: 4, mode: "strict", outcome: "MODEL_ONLY", reason: "" } }),
    });
    const c = new Client({ baseUrl: "https://rl.example.com", token: "rlt_x", project: "demo", fetch: f });
    const rel = await c.createRelease("release.yaml");
    const job = await c.startCampaign(rel.id, "model");
    expect(seen[1]?.headers.get("Idempotency-Key")).toMatch(/^sdk-ts-/);
    expect(seen[1]?.headers.get("Authorization")).toBe("Bearer rlt_x");
    const done = await c.wait(job.id, { pollMs: 1 });
    expect(done.state).toBe("COMPLETED");
    expect((await c.matrix(job.id))[0]?.id).toBe("c1");
    const gate = await c.gate(job.id);
    expect(gate.passed).toBe(false);
    expect(gate.exitCode).toBe(4);
  });

  it("surfaces problem+json codes", async () => {
    const { f } = fake({
      "POST /v1/projects/demo/campaigns/cmp_1/approvals": () =>
        json({ code: "POLICY_DENIED", detail: "approvals require an authenticated human reviewer", request_id: "req_1" }, 403),
    });
    const c = new Client({ baseUrl: "https://rl.example.com", token: "rlt_svc", project: "demo", fetch: f });
    await expect(c.approve("cmp_1", "r", "sha256:0")).rejects.toMatchObject({ code: "POLICY_DENIED", status: 403, requestId: "req_1" });
    await expect(c.result("nope")).rejects.toBeInstanceOf(RolloutLabError);
  });

  it("lists and revokes project service tokens", async () => {
    const { f, seen } = fake({
      "GET /v1/projects/demo/tokens": () => json({ items: [{ id: "prn_1", kind: "service", subject: "svc:ci", name: "ci", revoked: false }] }),
      "GET /v1/projects/other/tokens": () => json({ items: [] }),
      "DELETE /v1/projects/demo/tokens/prn_1": () => new Response(null, { status: 204 }),
    });
    const c = new Client({ baseUrl: "https://rl.example.com", token: "rlt_owner", project: "demo", fetch: f });
    const toks = await c.listServiceTokens();
    expect(toks[0]?.id).toBe("prn_1");
    expect(toks[0]?.revoked).toBe(false);
    expect(await c.listServiceTokens("other")).toEqual([]);
    await expect(c.revokeServiceToken("prn_1")).resolves.toBeUndefined();
    const del = seen[seen.length - 1];
    expect(del?.method).toBe("DELETE");
    expect(del?.headers.get("Authorization")).toBe("Bearer rlt_owner");
    await expect(c.revokeServiceToken("prn/../x")).rejects.toMatchObject({ code: "NOT_FOUND", status: 404 });
    expect(new URL(seen[seen.length - 1]!.url).pathname).toBe("/v1/projects/demo/tokens/prn%2F..%2Fx");
  });

  it("rotates a project service token with a grace period", async () => {
    const { f, seen } = fake({
      "POST /v1/projects/demo/tokens/prn_1/rotate": () =>
        json({ token: "rlt_new", principal: { id: "prn_2", kind: "service", subject: "svc:ci", name: "ci", revoked: false }, note: "shown once" }, 201),
      "POST /v1/projects/other/tokens/prn_gone/rotate": () => json({ code: "CONFLICT", detail: "token is revoked", request_id: "req_3" }, 409),
    });
    const c = new Client({ baseUrl: "https://rl.example.com", token: "rlt_owner", project: "demo", fetch: f });
    const r = await c.rotateServiceToken("prn_1", { graceSeconds: 3600 });
    expect(r.token).toBe("rlt_new");
    expect(r.principal.id).toBe("prn_2");
    expect(JSON.parse(await seen[seen.length - 1]!.text())).toEqual({ graceSeconds: 3600 });
    await c.rotateServiceToken("prn_1");
    expect(JSON.parse(await seen[seen.length - 1]!.text())).toEqual({ graceSeconds: 0 });
    await expect(c.rotateServiceToken("prn_gone", { project: "other" })).rejects.toMatchObject({ code: "CONFLICT", status: 409 });
    const n = seen.length;
    await expect(c.rotateServiceToken("prn_1", { graceSeconds: 604801 })).rejects.toBeInstanceOf(RangeError);
    await expect(c.rotateServiceToken("prn_1", { graceSeconds: -1 })).rejects.toBeInstanceOf(RangeError);
    expect(seen.length).toBe(n);
  });

  it("starts recovery trials for a candidate with an idempotency key", async () => {
    const { f, seen } = fake({
      "POST /v1/projects/demo/campaigns/cmp_1/candidates/cand-01/recovery-trials": () => json({ id: "cmp_2", state: "QUEUED", mode: "full" }, 201),
    });
    const c = new Client({ baseUrl: "https://rl.example.com", token: "rlt_dev", project: "demo", fetch: f });
    const t = await c.startRecoveryTrials("cmp_1", "cand-01", [1, 3]);
    expect(t.id).toBe("cmp_2");
    const req = seen[seen.length - 1]!;
    expect(req.headers.get("Idempotency-Key")).toBeTruthy();
    expect(JSON.parse(await req.text())).toEqual({ checkpoints: [1, 3] });
  });

  it("targets only operations that exist in the OpenAPI document", () => {
    const spec = parse(readFileSync(new URL("../../../internal/api/openapi.yaml", import.meta.url), "utf8")) as { paths: Record<string, Record<string, unknown>> };
    const ops = new Set(Object.entries(spec.paths).flatMap(([p, item]) => Object.keys(item).map((m) => `${m} ${p}`)));
    for (const [m, p] of COVERED) expect(ops.has(`${m} ${p}`), `${m} ${p}`).toBe(true);
  });
});
