"use client";
import { useCallback, useEffect, useState } from "react";
import { api, ApiError } from "@/lib/client";
import { useT } from "./I18n";

export interface AuditEvent { actor: string; action: string; detail?: string; at: string }

/** Project audit log (RL-FR-31), paged with the API cursor. */
export function AuditLog({ project }: { project: string }) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  const [items, setItems] = useState<AuditEvent[] | null>(null);
  const [next, setNext] = useState("");
  const [err, setErr] = useState("");
  const fetchPage = useCallback(
    async (cursor: string) => {
      setErr("");
      try {
        const q = cursor ? `?cursor=${encodeURIComponent(cursor)}` : "";
        const r = await api<{ items: AuditEvent[]; nextCursor?: string }>(`/projects/${p}/audit${q}`);
        setItems((old) => (cursor && old ? [...old, ...r.items] : r.items));
        setNext(r.nextCursor ?? "");
      } catch (e) {
        setErr(e instanceof ApiError ? `${e.code}: ${e.detail}` : String(e));
      }
    },
    [p],
  );
  useEffect(() => {
    void fetchPage("");
  }, [fetchPage]);

  return (
    <section aria-labelledby="audit-h">
      <h2 id="audit-h">{t("audit")}</h2>
      {err && <p role="alert" className="error">{err}</p>}
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items?.length === 0 && <p>{t("noAudit")}</p>}
      {items && items.length > 0 && (
        <div className="table-wrap" tabIndex={0} role="region" aria-labelledby="audit-h">
          <table>
            <caption>{t("audit")}</caption>
            <thead>
              <tr><th scope="col">{t("time")}</th><th scope="col">{t("actor")}</th><th scope="col">{t("action")}</th><th scope="col">{t("detail")}</th></tr>
            </thead>
            <tbody>
              {items.map((e, i) => (
                <tr key={`${e.at}-${i}`}>
                  <th scope="row"><time dateTime={e.at}>{new Date(e.at).toLocaleString()}</time></th>
                  <td>{e.actor}</td>
                  <td><code>{e.action}</code></td>
                  <td>{e.detail ?? ""}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {next && (
        <p>
          <button type="button" onClick={() => void fetchPage(next)}>{t("loadMore")}</button>
        </p>
      )}
    </section>
  );
}
