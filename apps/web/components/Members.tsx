"use client";
import { useCallback, useEffect, useState } from "react";
import { api, ApiError } from "@/lib/client";
import { useT } from "./I18n";

export interface Membership { project: string; subject: string; role: string; addedBy?: string; addedAt?: string }
export const ROLES = ["owner", "admin", "reviewer", "developer", "operator"] as const;

/** Project members and roles (RL-FR-31). The API enforces who may change roles. */
export function Members({ project }: { project: string }) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  const [items, setItems] = useState<Membership[] | null>(null);
  const [subject, setSubject] = useState("");
  const [role, setRole] = useState<string>("developer");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const fail = (e: unknown) => setErr(e instanceof ApiError ? `${e.code}: ${e.detail}` : String(e));
  const load = useCallback(() => {
    api<{ items: Membership[] }>(`/projects/${p}/members`).then((r) => setItems(r.items), fail);
  }, [p]);
  useEffect(load, [load]);

  async function save(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    setBusy(true);
    try {
      await api(`/projects/${p}/members/${encodeURIComponent(subject.trim())}`, { method: "PUT", body: JSON.stringify({ role }) });
      setSubject("");
      load();
    } catch (x) {
      fail(x);
    } finally {
      setBusy(false);
    }
  }
  async function remove(s: string) {
    if (!window.confirm(t("confirmRemove", { s }))) return;
    setErr("");
    try {
      await api(`/projects/${p}/members/${encodeURIComponent(s)}`, { method: "DELETE" });
      load();
    } catch (x) {
      fail(x);
    }
  }

  return (
    <section aria-labelledby="members-h">
      <h2 id="members-h">{t("members")}</h2>
      {err && <p role="alert" className="error">{err}</p>}
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items?.length === 0 && <p>{t("noMembers")}</p>}
      {items && items.length > 0 && (
        <table>
          <caption>{t("members")}</caption>
          <thead>
            <tr><th scope="col">{t("subject")}</th><th scope="col">{t("role")}</th><th scope="col">{t("addedBy")}</th><th scope="col"><span className="sr-only">{t("remove")}</span></th></tr>
          </thead>
          <tbody>
            {items.map((m) => (
              <tr key={m.subject}>
                <th scope="row">{m.subject}</th>
                <td>{m.role}</td>
                <td>{m.addedBy ?? "—"} {m.addedAt && <time dateTime={m.addedAt}>{new Date(m.addedAt).toLocaleDateString()}</time>}</td>
                <td>
                  <button type="button" onClick={() => remove(m.subject)} aria-label={`${t("remove")} ${m.subject}`}>{t("remove")}</button>
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
      <form onSubmit={save} className="inline">
        <label>
          {t("subject")}
          <input name="subject" value={subject} onChange={(e) => setSubject(e.target.value)} required maxLength={256} />
        </label>
        <label>
          {t("role")}
          <select name="role" value={role} onChange={(e) => setRole(e.target.value)}>
            {ROLES.map((r) => <option key={r} value={r}>{r}</option>)}
          </select>
        </label>
        <button type="submit" disabled={busy}>{t("setRole")}</button>
      </form>
    </section>
  );
}
