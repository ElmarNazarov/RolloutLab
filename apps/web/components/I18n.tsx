"use client";
import { createContext, useContext } from "react";
import { type Key, type Lang, t as translate } from "@/lib/i18n";

const Ctx = createContext<Lang>("en");

export function I18nProvider({ lang, children }: { lang: Lang; children: React.ReactNode }) {
  return <Ctx.Provider value={lang}>{children}</Ctx.Provider>;
}

export function useT() {
  const lang = useContext(Ctx);
  return { lang, t: (k: Key, v?: Record<string, string | number>) => translate(lang, k, v) };
}
