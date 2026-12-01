"use client";
import { useState } from "react";
import { api, ApiError } from "@/lib/client";
import { useT } from "./I18n";

export interface Approvable { resource: string; class?: string; digest: string }

export function Approvals({ project, campaign, pending, onChange }: { project: string; campaign: string; pending: Approvable[]; onChange: () => void }) {
  const { t } = useT();
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState("");
  if (!pending.length) return null;
  async function approve(a: Approvable) {
    setBusy(a.resource);
    setErr("");
    try {
      await api(`/projects/${encodeURIComponent(project)}/campaigns/${encodeURIComponent(campaign)}/approvals`, {
        method: "POST",
        body: JSON.stringify({ resource: a.resource, digest: a.digest, comment: "approved in web UI" }),
      });
      onChange();
    } catch (e) {
      setErr(e instanceof ApiError ? `${e.code}: ${e.detail}` : String(e));
    } finally {
      setBusy("");
    }
  }
  return (
    <section aria-labelledby="ap">
      <h2 id="ap">{t("approvals")}</h2>
      <p className="hint">{t("approveHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
      <ul className="plain">
        {pending.map((a) => (
          <li key={a.resource} className="approval">
            <code>{a.resource}</code> <small>{a.class}</small> <code className="digest">{a.digest}</code>{" "}
            <button type="button" onClick={() => approve(a)} disabled={busy === a.resource}>
              {t("approve")}
            </button>
          </li>
        ))}
      </ul>
    </section>
  );
}
