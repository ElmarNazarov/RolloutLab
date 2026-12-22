// RL-FR-29, RL-T-26, RL-NFR-17: request encoding, problem fallbacks, polling limits and query
// building of the typed client. wait() never turns a timeout or an abort into success.
import { afterEach, describe, expect, it, vi } from "vitest";
import { BLOCKED_STATES, Client, RolloutLabError, TERMINAL_STATES } from "../src/index.js";

interface Seen { method: string; url: URL; headers: Headers; body: ArrayBuffer | null; init: RequestInit }

function fake(handler: (s: Seen) => Response) {
  const seen: Seen[] = [];
  const f = (async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const req = new Request(input, init);
    const s: Seen = { method: req.method, url: new URL(req.url), headers: req.headers, body: req.body ? await req.arrayBuffer() : null, init };
    seen.push(s);
    return handler(s);
  }) as typeof fetch;
  return { f, seen };
}
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "Content-Type": "application/json" } });
const client = (f: typeof fetch, extra: Partial<ConstructorParameters<typeof Client>[0]> = {}) =>
  new Client({ baseUrl: "https://rl.example.com/", project: "demo", fetch: f, ...extra });

afterEach(() => vi.unstubAllGlobals());

describe("RolloutLabError", () => {
  it("includes the request id in the message only when there is one", () => {
    expect(new RolloutLabError(409, "CONFLICT", "busy", "req_7").message).toBe("409 CONFLICT: busy (request req_7)");
    const e = new RolloutLabError(500, "INTERNAL", "boom");
    expect(e.message).toBe("500 INTERNAL: boom");
    expect(e.requestId).toBe("");
    expect(e.name).toBe("RolloutLabError");
  });
});

describe("Client construction", () => {
  it.each(["http://localhost:8480", "http://[::1]:8480", "https://rl.example.com"])("accepts %s", (u) => {
    expect(() => new Client({ baseUrl: u, project: "p", fetch: (async () => json({})) as typeof fetch })).not.toThrow();
  });
  it.each(["http://10.0.0.1", "ftp://localhost", "http://localhost.example.com"])("refuses %s", (u) => {
    expect(() => new Client({ baseUrl: u, project: "p" })).toThrow(/https/);
  });
  it("strips trailing slashes from the base URL and falls back to the global fetch", async () => {
    const { f, seen } = fake(() => json({ id: "cmp_1", state: "QUEUED" }));
    vi.stubGlobal("fetch", f);
    const c = new Client({ baseUrl: "https://rl.example.com///", project: "a b" });
    await c.campaign("cmp/1");
    expect(seen[0]!.url.pathname).toBe("/v1/projects/a%20b/campaigns/cmp%2F1");
  });
});

describe("request encoding", () => {
  it("sends no Authorization header without a token and passes credentials through", async () => {
    const { f, seen } = fake(() => json({ id: "cmp_1", state: "QUEUED" }));
    await client(f, { credentials: "include" }).campaign("cmp_1");
    expect(seen[0]!.headers.get("Authorization")).toBeNull();
    expect(seen[0]!.headers.get("Accept")).toBe("application/json");
    expect(seen[0]!.init.credentials).toBe("include");
    expect(seen[0]!.body).toBeNull();
    expect(seen[0]!.headers.get("Content-Type")).toBeNull();
  });

  it("uploads bundles as raw application/zip bytes, not JSON", async () => {
    const { f, seen } = fake(() => json({ valid: false, trusted: false, problems: ["signature"] }));
    const bytes = new Uint8Array([0x50, 0x4b, 3, 4]);
    const r = await client(f, { token: "t" }).inspectBundle(bytes);
    expect(r).toEqual({ valid: false, trusted: false, problems: ["signature"] });
    expect(seen[0]!.method).toBe("POST");
    expect(seen[0]!.url.pathname).toBe("/v1/projects/demo/bundles:inspect");
    expect(seen[0]!.headers.get("Content-Type")).toBe("application/zip");
    expect([...new Uint8Array(seen[0]!.body!)]).toEqual([0x50, 0x4b, 3, 4]);
    expect(seen[0]!.init.credentials).toBeUndefined();
  });

  it("replays a bundle and downloads one as bytes", async () => {
    const { f, seen } = fake((s) => (s.url.pathname.endsWith("/download") ? new Response(new Uint8Array([1, 2, 3])) : json({ id: "cmp_r", state: "QUEUED" }, 201)));
    const c = client(f);
    expect((await c.replayBundle(new Uint8Array([9]))).id).toBe("cmp_r");
    expect([...(await c.downloadBundle("b 1"))]).toEqual([1, 2, 3]);
    expect(seen[1]!.url.pathname).toBe("/v1/projects/demo/bundles/b%201/download");
  });

  it("sends an empty JSON object when recovery trials name no checkpoints, and keeps a caller key", async () => {
    const { f, seen } = fake(() => json({ id: "cmp_t", state: "QUEUED" }, 201));
    const c = client(f);
    await c.startRecoveryTrials("cmp_1", "cand-01");
    await c.startRecoveryTrials("cmp_1", "cand-01", [], "key-1");
    expect(new TextDecoder().decode(seen[0]!.body!)).toBe("{}");
    expect(new TextDecoder().decode(seen[1]!.body!)).toBe("{}");
    expect(seen[0]!.headers.get("Idempotency-Key")).toMatch(/^sdk-ts-/);
    expect(seen[1]!.headers.get("Idempotency-Key")).toBe("key-1");
  });

  it("reuses a caller idempotency key and defaults the campaign mode to full", async () => {
    const { f, seen } = fake(() => json({ id: "cmp_1", state: "QUEUED" }, 201));
    await client(f).startCampaign("rel_1", undefined, "retry-1");
    expect(seen[0]!.headers.get("Idempotency-Key")).toBe("retry-1");
    expect(JSON.parse(new TextDecoder().decode(seen[0]!.body!))).toEqual({ mode: "full" });
  });
});

describe("query building", () => {
  it("lists campaigns with no query, a state filter, a cursor, or both", async () => {
    const { f, seen } = fake(() => json({ items: [], nextCursor: "" }));
    const c = client(f);
    await c.listCampaigns();
    await c.listCampaigns("QUEUED");
    await c.listCampaigns(undefined, "cur 1");
    await c.listCampaigns("FAILED", "c2");
    expect(seen.map((s) => s.url.pathname + s.url.search)).toEqual([
      "/v1/projects/demo/campaigns",
      "/v1/projects/demo/campaigns?state=QUEUED",
      "/v1/projects/demo/campaigns?cursor=cur+1",
      "/v1/projects/demo/campaigns?state=FAILED&cursor=c2",
    ]);
  });

  it("pages audit events with an encoded cursor and events from an offset (default 0)", async () => {
    const { f, seen } = fake(() => json({ items: [] }));
    const c = client(f);
    await c.audit();
    await c.audit("a/b");
    await c.events("cmp_1");
    await c.events("cmp_1", 42);
    expect(seen.map((s) => s.url.pathname + s.url.search)).toEqual([
      "/v1/projects/demo/audit",
      "/v1/projects/demo/audit?cursor=a%2Fb",
      "/v1/projects/demo/campaigns/cmp_1/events?format=json&after=0",
      "/v1/projects/demo/campaigns/cmp_1/events?format=json&after=42",
    ]);
  });

  it("reaches the remaining campaign and release operations with the right method and path", async () => {
    const { f, seen } = fake(() => json({}));
    const c = client(f);
    await c.validateRelease("rel 1");
    await c.coverage("cmp_1");
    await c.graph("cmp_1");
    await c.cancel("cmp_1");
    await c.resume("cmp_1");
    await c.bundle("b1");
    await c.approve("cmp_1", "db/orders", "sha256:1");
    expect(seen.map((s) => `${s.method} ${s.url.pathname}`)).toEqual([
      "POST /v1/projects/demo/releases/rel%201/validate",
      "GET /v1/projects/demo/campaigns/cmp_1/coverage",
      "GET /v1/projects/demo/campaigns/cmp_1/graph",
      "POST /v1/projects/demo/campaigns/cmp_1/cancel",
      "POST /v1/projects/demo/campaigns/cmp_1/resume",
      "GET /v1/projects/demo/bundles/b1",
      "POST /v1/projects/demo/campaigns/cmp_1/approvals",
    ]);
    expect(JSON.parse(new TextDecoder().decode(seen[6]!.body!))).toEqual({ resource: "db/orders", digest: "sha256:1", comment: "" });
  });
});

describe("problem handling", () => {
  it("falls back to UNKNOWN and the status text when the error body is not problem+json", async () => {
    const { f } = fake(() => new Response("<html>bad gateway</html>", { status: 502, statusText: "Bad Gateway" }));
    const e = await client(f).campaign("cmp_1").catch((x: unknown) => x);
    expect(e).toBeInstanceOf(RolloutLabError);
    expect(e).toMatchObject({ status: 502, code: "UNKNOWN", detail: "Bad Gateway", requestId: "" });
  });

  it("keeps an UNKNOWN code for a JSON problem without code or detail", async () => {
    const { f } = fake(() => json({}, 500));
    await expect(client(f).gate("cmp_1")).rejects.toMatchObject({ status: 500, code: "UNKNOWN", requestId: "" });
  });
});

describe("wait", () => {
  it("returns a blocked campaign (waiting for approval) instead of treating it as finished", async () => {
    const { f } = fake(() => json({ id: "cmp_1", state: "WAITING_APPROVAL", verdict: "PENDING" }));
    const c = await client(f).wait("cmp_1", { pollMs: 1 });
    expect(c.state).toBe("WAITING_APPROVAL");
    expect(BLOCKED_STATES.has(c.state)).toBe(true);
    expect(TERMINAL_STATES.has(c.state)).toBe(false);
  });

  it("rejects on timeout instead of reporting success", async () => {
    const { f, seen } = fake(() => json({ id: "cmp_1", state: "REHEARSING", verdict: "PENDING" }));
    await expect(client(f).wait("cmp_1", { timeoutMs: -1, pollMs: 1 })).rejects.toThrow("campaign cmp_1 still REHEARSING");
    expect(seen).toHaveLength(1);
  });

  it("rejects when aborted while the campaign is still running", async () => {
    const ctl = new AbortController();
    const { f, seen } = fake(() => {
      ctl.abort();
      return json({ id: "cmp_1", state: "PLANNING", verdict: "PENDING" });
    });
    await expect(client(f).wait("cmp_1", { pollMs: 1, signal: ctl.signal })).rejects.toThrow("aborted");
    expect(seen).toHaveLength(1);
  });

  it("polls with the defaults until a terminal state", async () => {
    vi.useFakeTimers();
    try {
      let n = 0;
      const { f } = fake(() => json({ id: "cmp_1", state: ++n > 1 ? "FAILED" : "QUEUED", verdict: "INCONCLUSIVE" }));
      const p = client(f).wait("cmp_1");
      await vi.advanceTimersByTimeAsync(2000);
      const c = await p;
      expect(c.state).toBe("FAILED");
      expect(c.verdict).toBe("INCONCLUSIVE");
      expect(n).toBe(2);
    } finally {
      vi.useRealTimers();
    }
  });
});
