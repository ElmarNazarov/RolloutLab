import { cookies } from "next/headers";

export const SESSION_COOKIE = "rl_session";
export const LANG_COOKIE = "rl_lang";

export function apiBase(): string {
  const u = process.env.ROLLOUTLAB_API_URL ?? "http://127.0.0.1:8480";
  return u.replace(/\/+$/, "");
}

export async function sessionToken(): Promise<string | undefined> {
  return (await cookies()).get(SESSION_COOKIE)?.value;
}
