// @vitest-environment node
// RL-FR-31, RL-NFR-18: the same-origin proxy forwards member subjects that contain legal e-mail
// characters, re-encodes every catch-all segment before forwarding, and still refuses traversal,
// query smuggling and non-/v1 routes.
import { NextRequest } from "next/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.mock("@/lib/session", () => ({ apiBase: () => "http://api.test", sessionToken: async () => "tok" }));

const route = await import("@/app/api/rl/[...path]/route");

let upstream: string[] = [];
beforeEach(() => {
  upstream = [];
  vi.stubGlobal("fetch", vi.fn(async (u: string) => {
    upstream.push(String(u));
    return new Response("{}", { status: 200, headers: { "content-type": "application/json" } });
  }));
});
afterEach(() => vi.unstubAllGlobals());

function call(method: string, path: string[], search = "") {
  const req = new NextRequest(`http://web.test/api/rl/x${search}`, { method, headers: { origin: "http://web.test", host: "web.test" }, body: method === "GET" ? undefined : "{}" });
  const h = (route as unknown as Record<string, (r: NextRequest, c: { params: Promise<{ path: string[] }> }) => Promise<Response>>)[method];
  return h(req, { params: Promise.resolve({ path }) });
}

describe("API proxy path handling", () => {
  it("forwards a member subject with '+' and '@' and re-encodes it as a single segment", async () => {
    const res = await call("PUT", ["projects", "demo", "members", "user:a+b@example.com"]);
    expect(res.status).toBe(200);
    expect(upstream).toHaveLength(1);
    const u = new URL(upstream[0]);
    expect(u.pathname.split("/")).toEqual(["", "v1", "projects", "demo", "members", "user:a+b@example.com"]);
  });

  it("forwards DELETE for subjects with other e-mail atext characters", async () => {
    const res = await call("DELETE", ["projects", "demo", "members", "user:o'neil=x~y!z@example.com"]);
    expect(res.status).toBe(200);
    expect(decodeURIComponent(new URL(upstream[0]).pathname)).toBe("/v1/projects/demo/members/user:o'neil=x~y!z@example.com");
  });

  it("forwards GET /tokens and DELETE /tokens/{principal} and refuses deeper token paths", async () => {
    expect((await call("GET", ["tokens"])).status).toBe(200);
    expect((await call("DELETE", ["tokens", "prn_u1"])).status).toBe(200);
    expect(upstream.map((u) => new URL(u).pathname)).toEqual(["/v1/tokens", "/v1/tokens/prn_u1"]);
    expect((await call("GET", ["tokens", "prn_u1", "x"])).status).toBe(404);
    expect((await call("GET", ["worker-pools", "x"])).status).toBe(404);
    expect(upstream).toHaveLength(2);
  });

  it.each([
    [["projects", "demo", "..", "admin"]],
    [["projects", "."]],
    [["projects", "a/b"]],
    [["projects", "a?x=1"]],
    [["projects", "a#f"]],
    [["projects", "a%2F"]],
    [["projects", "a b"]],
    [["projects", ""]],
    [["admin"]],
  ])("refuses %j", async (path) => {
    const res = await call("GET", path);
    expect(res.status).toBe(404);
    expect(upstream).toHaveLength(0);
  });
});
