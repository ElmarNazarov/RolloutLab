"use client";
import { useT } from "./I18n";

export function LangSwitch() {
  const { lang, t } = useT();
  async function set(l: "en" | "ru") {
    await fetch("/api/session", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ lang: l }) });
    window.location.reload();
  }
  return (
    <div role="group" aria-label={t("language")} className="lang">
      {(["en", "ru"] as const).map((l) => (
        <button key={l} type="button" aria-pressed={lang === l} onClick={() => set(l)}>
          {l.toUpperCase()}
        </button>
      ))}
    </div>
  );
}
