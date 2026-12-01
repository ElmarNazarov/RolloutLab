"use client";
import { useState } from "react";
import { useT } from "@/components/I18n";

export default function Login() {
  const { t } = useT();
  const [token, setToken] = useState("");
  const [err, setErr] = useState("");
  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    const res = await fetch("/api/session", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ token }) });
    if (res.ok) window.location.href = "/";
    else setErr(`${t("error")}: ${res.status}`);
  }
  return (
    <>
      <h1>{t("signIn")}</h1>
      <form onSubmit={submit} className="inline">
        <label>
          {t("tokenLabel")}
          <input type="password" autoComplete="off" value={token} onChange={(e) => setToken(e.target.value)} required size={48} />
        </label>
        <button type="submit">{t("signIn")}</button>
      </form>
      <p className="hint">{t("tokenHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
    </>
  );
}
