// Same-origin proxy to the RolloutLab API. Only /v1 project and capability routes are reachable;
// the session token is added here, so page scripts never see it. CSRF: state-changing requests
// must be same-origin (Origin header check) and JSON or zip.
import { NextRequest, NextResponse } from "next/server";
import { apiBase, sessionToken } from "@/lib/session";

// Next decodes the catch-all segments, so every check runs per decoded segment and every segment is
// re-encoded before it is forwarded: a segment can never introduce '/', '?', '#' or '%' upstream.
// SEGMENT admits identifiers and member subjects with RFC 5322 atext characters (user:a+b@example.com).
const ROOTS = new Set(["projects", "capabilities", "worker-pools", "tokens"]);
const SEGMENT = /^[A-Za-z0-9._:@+=!$&'*~-]+$/;
const encodeSegment = (s: string) => encodeURIComponent(s).replace(/%(3A|40|2B|3D|24|26)/gi, (m) => decodeURIComponent(m));
function allowed(path: string[]): boolean {
  if (path.length === 0 || !ROOTS.has(path[0])) return false;
  // /tokens and /tokens/{principal} (user tokens, RL-FR-01); other non-project roots are one segment.
  if (path[0] === "tokens" ? path.length > 2 : path[0] !== "projects" && path.length !== 1) return false;
  return path.every((p) => SEGMENT.test(p) && p !== "." && p !== "..");
}
const MAX_BODY = 32 << 20;

async function forward(req: NextRequest, ctx: { params: Promise<{ path: string[] }> }) {
  const { path } = await ctx.params;
  if (!allowed(path)) {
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
  const upstream = await fetch(`${apiBase()}/v1/${path.map(encodeSegment).join("/")}${req.nextUrl.search}`, init);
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
