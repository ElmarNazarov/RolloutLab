import { NextRequest, NextResponse } from "next/server";
import { LANG_COOKIE, SESSION_COOKIE, apiBase } from "@/lib/session";

// POST {token} verifies the token against the API and stores it in an HTTP-only cookie.
export async function POST(req: NextRequest) {
  const origin = req.headers.get("origin");
  if (!origin || new URL(origin).host !== req.headers.get("host")) {
    return NextResponse.json({ code: "POLICY_DENIED" }, { status: 403 });
  }
  const { token, lang } = (await req.json().catch(() => ({}))) as { token?: string; lang?: string };
  const res = NextResponse.json({ ok: true });
  if (lang === "en" || lang === "ru") {
    res.cookies.set(LANG_COOKIE, lang, { sameSite: "lax", path: "/", maxAge: 365 * 86400 });
    if (!token) return res;
  }
  if (!token || token.length > 8192) return NextResponse.json({ code: "INVALID_INPUT" }, { status: 422 });
  const check = await fetch(`${apiBase()}/v1/projects`, { headers: { Authorization: `Bearer ${token}` }, cache: "no-store" });
  if (!check.ok) return NextResponse.json({ code: "UNAUTHENTICATED" }, { status: 401 });
  res.cookies.set(SESSION_COOKIE, token, {
    httpOnly: true,
    sameSite: "strict",
    secure: req.nextUrl.protocol === "https:",
    path: "/",
    maxAge: 8 * 3600,
  });
  return res;
}

export async function DELETE() {
  const res = NextResponse.json({ ok: true });
  res.cookies.delete(SESSION_COOKIE);
  return res;
}
