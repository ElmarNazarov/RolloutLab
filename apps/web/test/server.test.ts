// @vitest-environment node
// RL-FR-01, RL-FR-31, RL-NFR-18: the session endpoint only accepts same-origin sign-ins, verifies the
// token against the API before it stores it in an HTTP-only cookie, and keeps the language cookie
// separate; the proxy needs that session cookie and refuses cross-origin writes and oversized bodies.
import { NextRequest } from "next/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const jar = new Map<string, string>();
const hdrs = new Map<string, string>();
vi.mock("next/headers", () => ({
  cookies: async () => ({ get: (k: string) => (jar.has(k) ? { name: k, value: jar.get(k)! } : undefined) }),
  headers: async () => ({ get: (k: string) => hdrs.get(k.toLowerCase()) ?? null }),
}));

const session = await import("@/app/api/session/route");
const proxy = await import("@/app/api/rl/[...path]/route");
const { currentLang } = await import("@/lib/lang");
const { apiBase, sessionToken, SESSION_COOKIE, LANG_COOKIE } = await import("@/lib/session");

let upstream: { url: string; init: RequestInit }[] = [];
let upstreamStatus = 200;
beforeEach(() => {
  jar.clear();
  hdrs.clear();
  upstream = [];
  upstreamStatus = 200;
  vi.stubEnv("ROLLOUTLAB_API_URL", "http://api.test/");
  vi.stubGlobal("fetch", vi.fn(async (u: string, init: RequestInit = {}) => {
    upstream.push({ url: String(u), init });
    return new Response('{"items":[]}', { status: upstreamStatus, headers: { "content-type": "application/json", "x-request-id": "req_1" } });
  }));
});
afterEach(() => {
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

function signIn(body: unknown, { origin = "http://web.test", host = "web.test", url = "http://web.test/api/session" }: { origin?: string | null; host?: string; url?: string } = {}) {
  const headers: Record<string, string> = { host, "content-type": "application/json" };
  if (origin !== null) headers.origin = origin;
  return session.POST(new NextRequest(url, { method: "POST", headers, body: typeof body === "string" ? body : JSON.stringify(body) }));
}

describe("lib/session", () => {
  it("uses ROLLOUTLAB_API_URL without trailing slashes, and the loopback API by default", () => {
    vi.stubEnv("ROLLOUTLAB_API_URL", "https://api.example.com//");
    expect(apiBase()).toBe("https://api.example.com");
    vi.stubEnv("ROLLOUTLAB_API_URL", undefined as unknown as string);
    delete process.env.ROLLOUTLAB_API_URL;
    expect(apiBase()).toBe("http://127.0.0.1:8480");
  });

  it("reads the session token from its cookie only", async () => {
    expect(await sessionToken()).toBeUndefined();
    jar.set(SESSION_COOKIE, "rlt_x");
    expect(await sessionToken()).toBe("rlt_x");
  });
});

describe("currentLang", () => {
  it("prefers a valid language cookie over Accept-Language", async () => {
    jar.set(LANG_COOKIE, "ru");
    hdrs.set("accept-language", "en-US");
    expect(await currentLang()).toBe("ru");
    jar.set(LANG_COOKIE, "en");
    hdrs.set("accept-language", "ru-RU");
    expect(await currentLang()).toBe("en");
  });

  it("ignores an unknown cookie value and falls back to Accept-Language, then English", async () => {
    jar.set(LANG_COOKIE, "de");
    hdrs.set("accept-language", "RU-ru,en;q=0.5");
    expect(await currentLang()).toBe("ru");
    hdrs.set("accept-language", "fr-FR");
    expect(await currentLang()).toBe("en");
    hdrs.clear();
    expect(await currentLang()).toBe("en");
  });
});

describe("POST /api/session", () => {
  it.each([
    ["no Origin header", null, "web.test"],
    ["a foreign Origin", "http://evil.test", "web.test"],
    ["an Origin whose port differs", "http://web.test:8080", "web.test"],
  ])("refuses a sign-in with %s and never calls the API", async (_n, origin, host) => {
    const res = await signIn({ token: "rlt_x" }, { origin, host });
    expect(res.status).toBe(403);
    expect(await res.json()).toEqual({ code: "POLICY_DENIED" });
    expect(upstream).toHaveLength(0);
    expect(res.cookies.get(SESSION_COOKIE)).toBeUndefined();
  });

  it("verifies the token against the API, then stores it HTTP-only, strict and not readable by scripts", async () => {
    const res = await signIn({ token: "rlt_good" });
    expect(res.status).toBe(200);
    expect(upstream).toHaveLength(1);
    expect(upstream[0]!.url).toBe("http://api.test/v1/projects");
    expect((upstream[0]!.init.headers as Record<string, string>).Authorization).toBe("Bearer rlt_good");
    const c = res.cookies.get(SESSION_COOKIE)!;
    expect(c.value).toBe("rlt_good");
    expect(c.httpOnly).toBe(true);
    expect(c.sameSite).toBe("strict");
    expect(c.secure).toBe(false);
    expect(c.maxAge).toBe(8 * 3600);
    expect(res.cookies.get(LANG_COOKIE)).toBeUndefined();
  });

  it("marks the session cookie secure behind https", async () => {
    const res = await signIn({ token: "rlt_good" }, { origin: "https://web.test", url: "https://web.test/api/session" });
    expect(res.cookies.get(SESSION_COOKIE)?.secure).toBe(true);
  });

  it("answers 401 and sets no cookie when the API refuses the token", async () => {
    upstreamStatus = 401;
    const res = await signIn({ token: "rlt_bad" });
    expect(res.status).toBe(401);
    expect(await res.json()).toEqual({ code: "UNAUTHENTICATED" });
    expect(res.cookies.get(SESSION_COOKIE)).toBeUndefined();
  });

  it.each([
    ["a missing token", {}],
    ["an empty token", { token: "" }],
    ["an oversized token", { token: "x".repeat(8193) }],
    ["a body that is not JSON", "not json"],
    ["an unknown language without token", { lang: "de" }],
  ])("refuses %s with INVALID_INPUT before calling the API", async (_n, body) => {
    const res = await signIn(body);
    expect(res.status).toBe(422);
    expect(await res.json()).toEqual({ code: "INVALID_INPUT" });
    expect(upstream).toHaveLength(0);
  });

  it("stores only the language when no token is sent", async () => {
    const res = await signIn({ lang: "ru" });
    expect(res.status).toBe(200);
    expect(res.cookies.get(LANG_COOKIE)?.value).toBe("ru");
    expect(res.cookies.get(SESSION_COOKIE)).toBeUndefined();
    expect(upstream).toHaveLength(0);
  });

  it("stores both the language and a verified token", async () => {
    const res = await signIn({ lang: "en", token: "rlt_good" });
    expect(res.cookies.get(LANG_COOKIE)?.value).toBe("en");
    expect(res.cookies.get(SESSION_COOKIE)?.value).toBe("rlt_good");
  });
});

describe("DELETE /api/session", () => {
  it("expires the session cookie", async () => {
    const res = await session.DELETE();
    expect(res.status).toBe(200);
    const c = res.cookies.get(SESSION_COOKIE);
    expect(c?.value).toBe("");
    expect(res.headers.get("set-cookie")).toMatch(/rl_session=;.*Expires=Thu, 01 Jan 1970/i);
  });
});

describe("API proxy session and CSRF checks", () => {
  type H = (r: NextRequest, c: { params: Promise<{ path: string[] }> }) => Promise<Response>;
  const handler = (m: string) => (proxy as unknown as Record<string, H>)[m]!;
  const call = (method: string, path: string[], headers: Record<string, string> = {}, body?: BodyInit) =>
    handler(method)(new NextRequest("http://web.test/api/rl/x?state=QUEUED", { method, headers: { host: "web.test", ...headers }, body }), { params: Promise.resolve({ path }) });

  it("answers 401 without a session cookie and never calls the API", async () => {
    const res = await call("GET", ["projects", "demo"]);
    expect(res.status).toBe(401);
    expect((await res.json()).code).toBe("UNAUTHENTICATED");
    expect(upstream).toHaveLength(0);
  });

  it("adds the session token server-side, keeps the query and passes selected response headers", async () => {
    jar.set(SESSION_COOKIE, "rlt_s");
    const res = await call("GET", ["projects", "demo", "campaigns"]);
    expect(res.status).toBe(200);
    expect(upstream[0]!.url).toBe("http://api.test/v1/projects/demo/campaigns?state=QUEUED");
    const h = upstream[0]!.init.headers as Record<string, string>;
    expect(h.Authorization).toBe("Bearer rlt_s");
    expect(h.Accept).toBe("application/json");
    expect(h["Content-Type"]).toBeUndefined();
    expect(h["Idempotency-Key"]).toBeUndefined();
    expect(upstream[0]!.init.body).toBeUndefined();
    expect(res.headers.get("x-request-id")).toBe("req_1");
    expect(res.headers.get("content-disposition")).toBeNull();
  });

  it.each([
    ["no Origin", {}],
    ["a foreign Origin", { origin: "http://evil.test" }],
  ])("refuses a write with %s", async (_n, extra) => {
    jar.set(SESSION_COOKIE, "rlt_s");
    const res = await call("POST", ["projects", "demo", "releases"], { "content-type": "application/json", ...extra }, "{}");
    expect(res.status).toBe(403);
    expect((await res.json()).code).toBe("POLICY_DENIED");
    expect(upstream).toHaveLength(0);
  });

  it("forwards a same-origin write with its content type, Accept and idempotency key", async () => {
    jar.set(SESSION_COOKIE, "rlt_s");
    const res = await call("POST", ["projects", "demo", "releases", "rel-1", "campaigns"], {
      origin: "http://web.test", "content-type": "application/json", accept: "application/problem+json", "idempotency-key": "web-1",
    }, '{"mode":"full"}');
    expect(res.status).toBe(200);
    const h = upstream[0]!.init.headers as Record<string, string>;
    expect(h["Content-Type"]).toBe("application/json");
    expect(h["Idempotency-Key"]).toBe("web-1");
    expect(h.Accept).toBe("application/problem+json");
    expect(new TextDecoder().decode(upstream[0]!.init.body as ArrayBuffer)).toBe('{"mode":"full"}');
  });

  it("refuses a body over 32 MiB with RESOURCE_LIMIT", async () => {
    jar.set(SESSION_COOKIE, "rlt_s");
    const res = await call("POST", ["projects", "demo", "bundles:inspect"], { origin: "http://web.test", "content-type": "application/zip" }, new Uint8Array((32 << 20) + 1));
    expect(res.status).toBe(413);
    expect((await res.json()).code).toBe("RESOURCE_LIMIT");
    expect(upstream).toHaveLength(0);
  });
});
