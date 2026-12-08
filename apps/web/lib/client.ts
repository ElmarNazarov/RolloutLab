"use client";
// Browser-side calls go to this app's own proxy (/api/rl/...), which attaches the session token
// server-side. The browser never holds an API token.

/**
 * A REST problem (RFC 7807 shape). `fields` carries structured details such as `revoked` (the
 * revocation reason of a bundle, RL-FR-26) so views never have to parse `detail`.
 */
export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    public detail: string,
    public requestId: string,
    public fields: Record<string, string> = {},
  ) {
    super(`${code}: ${detail}`);
  }
}

/** One-line text for an error shown in a view. */
export function problemText(e: unknown): string {
  return e instanceof ApiError ? `${e.code}: ${e.detail}` : String(e);
}

function stringFields(v: unknown): Record<string, string> {
  if (!v || typeof v !== "object" || Array.isArray(v)) return {};
  return Object.fromEntries(Object.entries(v as Record<string, unknown>).filter((e): e is [string, string] => typeof e[1] === "string"));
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
    const p = ((await res.json().catch(() => ({}))) ?? {}) as { code?: string; detail?: string; request_id?: string; fields?: unknown };
    throw new ApiError(res.status, p.code ?? "UNKNOWN", p.detail ?? res.statusText, p.request_id ?? "", stringFields(p.fields));
  }
  return (await res.json()) as T;
}
