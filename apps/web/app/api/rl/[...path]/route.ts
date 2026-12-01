// Same-origin proxy to the RolloutLab API. Only /v1 project and capability routes are reachable;
// the session token is added here, so page scripts never see it. CSRF: state-changing requests
// must be same-origin (Origin header check) and JSON or zip.
import { NextRequest, NextResponse } from "next/server";
import { apiBase, sessionToken } from "@/lib/session";

const ALLOWED = /^(projects(\/[A-Za-z0-9._:-]+)*|capabilities|worker-pools)$/;
const MAX_BODY = 32 << 20;

async function forward(req: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  const { path } = await ctx.params;
  const joined = path.join("/");
  if (!ALLOWED.test(joined) || path.some((p) => p === ".." || p === ".")) {
    return NextResponse.json({ code: "NOT_FOUND", detail: "route not proxied" }, { status: 404 });
  }
  const token = await sessionToken();
  if (!token) return NextResponse.json({ code: "UNAUTHENTICATED", detail: "sign in" }, { status: 401 });
  if (req.method !== "GET") {
    const origin = req.headers.get("origin");
    if (!origin || new URL(origin).host !== req.headers.get("host")) {
      return NextResponse.json({ code: "POLICY_DENIED", detail: "cross-origin request refused" }, { status: 403 });
    }
  }
  const body = req.method === "GET" || req.method === "HEAD" ? undefined : await req.arrayBuffer();
  if (body && body.byteLength > MAX_BODY) return NextResponse.json({ code: "RESOURCE_LIMIT", detail: "body too large" }, { status: 413 });
  const headers: Record<string, string> = { Authorization: `Bearer ${token}`, Accept: req.headers.get("accept") ?? "application/json" };
  const ct = req.headers.get("content-type");
  if (ct) headers["Content-Type"] = ct;
  const idem = req.headers.get("idempotency-key");
  if (idem) headers["Idempotency-Key"] = idem;
  const init: RequestInit = { method: req.method, headers, cache: "no-store" };
  if (body) init.body = body;
  const upstream = await fetch(`${apiBase()}/v1/${joined}${req.nextUrl.search}`, init);
  const out = new NextResponse(upstream.body, { status: upstream.status });
  for (const h of ["content-type", "content-disposition", "x-request-id"]) {
    const v = upstream.headers.get(h);
    if (v) out.headers.set(h, v);
  }
  return out;
}

export const GET = forward;
export const POST = forward;
export const PUT = forward;
export const DELETE = forward;
export const dynamic = "force-dynamic";
