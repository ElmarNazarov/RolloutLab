// Minimal fetch fake for component tests: routes "METHOD /api/rl/..." to canned JSON responses and
// records every call so tests can assert what the UI sent.
import { vi } from "vitest";

export interface Call { method: string; path: string; body: unknown; headers: Record<string, string> }
export type Handler = (call: Call) => { status?: number; body?: unknown } | undefined;

export function installFakeApi(routes: Record<string, unknown | Handler>) {
  const calls: Call[] = [];
  const fn = vi.fn(async (input: RequestInfo | URL, init: RequestInit = {}) => {
    const url = new URL(String(input), "http://localhost");
    const method = (init.method ?? "GET").toUpperCase();
    const path = url.pathname.replace(/^\/api\/rl/, "") + url.search;
    const headers = Object.fromEntries(Object.entries((init.headers ?? {}) as Record<string, string>).map(([k, v]) => [k.toLowerCase(), v]));
    const call: Call = { method, path, body: typeof init.body === "string" ? JSON.parse(init.body) : init.body ?? undefined, headers };
    calls.push(call);
    const key = `${method} ${path}`;
    const route = routes[key] ?? routes[`${method} ${url.pathname.replace(/^\/api\/rl/, "")}`];
    if (route === undefined) {
      return new Response(JSON.stringify({ code: "NOT_FOUND", detail: key }), { status: 404 });
    }
    const out = typeof route === "function" ? (route as Handler)(call) ?? {} : { body: route };
    return new Response(out.body === undefined ? null : JSON.stringify(out.body), {
      status: out.status ?? 200,
      headers: { "Content-Type": "application/json" },
    });
  });
  vi.stubGlobal("fetch", fn);
  return calls;
}
