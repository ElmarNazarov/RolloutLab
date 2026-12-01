import { cookies, headers } from "next/headers";
import type { Lang } from "./i18n";
import { LANG_COOKIE } from "./session";

export async function currentLang(): Promise<Lang> {
  const c = (await cookies()).get(LANG_COOKIE)?.value;
  if (c === "ru" || c === "en") return c;
  const al = (await headers()).get("accept-language") ?? "";
  return al.toLowerCase().startsWith("ru") ? "ru" : "en";
}
