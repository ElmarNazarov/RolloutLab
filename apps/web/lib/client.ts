"use client";
// Browser-side calls go to this app's own proxy (/api/rl/...), which attaches the session token
// server-side. The browser never holds an API token.
export class ApiError extends Error {
  constructor(public status: number, public code: string, public detail: string, public requestId: string) {
    super(`${code}: ${detail}`);
  }
}

export async function api<T>(path: string, init: RequestInit = {}): Promise<T> {
  const res = await fetch(`/api/rl${path}`, {
    ...init,
    headers: { "Content-Type": "application/json", ...(init.headers ?? {}) },
    credentials: "same-origin",
    cache: "no-store",
  });
  if (res.status === 401) {
    window.location.href = "/login";
    throw new ApiError(401, "UNAUTHENTICATED", "sign in", "");
  }
  if (!res.ok) {
    const p = (await res.json().catch(() => ({}))) as { code?: string; detail?: string; request_id?: string };
    throw new ApiError(res.status, p.code ?? "UNKNOWN", p.detail ?? res.statusText, p.request_id ?? "");
  }
  return (await res.json()) as T;
}
