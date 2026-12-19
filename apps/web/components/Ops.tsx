"use client";
import { useCallback, useEffect, useState } from "react";
import { api, problemText } from "@/lib/client";
import { useT } from "./I18n";
import { Verdict } from "./Verdict";

export interface WorkerPool { id: string; runtime: string; available: boolean }
export interface QueuedCampaign {
  id: string; release: string; state: string; verdict: string; mode: string; attempt: number; crashes?: number;
  lease?: { worker: string; until: string; released?: boolean } | null; createdAt?: string;
}

export const STATES = [
  "DRAFT", "VALIDATING", "WAITING_APPROVAL", "WAITING_INPUT", "QUEUED", "RETRYING", "MODELING", "PLANNING", "PROVISIONING",
  "REHEARSING", "RECOVERY_TESTING", "VERIFYING", "PACKAGING", "CANCELLING", "COMPLETED", "BUDGET_EXHAUSTED", "POLICY_DENIED", "FAILED", "CANCELLED",
] as const;
type Group = "groupQueued" | "groupWaiting" | "groupRunning" | "groupFinished";
const GROUPS: Group[] = ["groupQueued", "groupWaiting", "groupRunning", "groupFinished"];
export function groupOf(state: string): Group {
  if (state === "QUEUED" || state === "RETRYING" || state === "DRAFT" || state === "VALIDATING") return "groupQueued";
  if (state.startsWith("WAITING")) return "groupWaiting";
  if (["COMPLETED", "BUDGET_EXHAUSTED", "POLICY_DENIED", "FAILED", "CANCELLED"].includes(state)) return "groupFinished";
  return "groupRunning";
}

/**
 * Ops queue and worker view (RL-FR-31, RL-FR-34): worker pools, and the project's campaigns grouped
 * by job state with their lease holder and lease expiry, filterable by state (GET .../campaigns?state=).
 */
export function Ops({ project, now = () => Date.now() }: { project: string; now?: () => number }) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  const [pools, setPools] = useState<WorkerPool[] | null>(null);
  const [items, setItems] = useState<QueuedCampaign[] | null>(null);
  const [next, setNext] = useState("");
  const [state, setState] = useState("");
  const [filter, setFilter] = useState("");
  const [err, setErr] = useState("");
  const fetchPage = useCallback(
    async (cursor: string) => {
      setErr("");
      try {
        const q = new URLSearchParams();
        if (filter) q.set("state", filter);
        if (cursor) q.set("cursor", cursor);
        const qs = q.toString();
        const r = await api<{ items: QueuedCampaign[]; nextCursor?: string }>(`/projects/${p}/campaigns${qs ? `?${qs}` : ""}`);
        setItems((old) => (cursor && old ? [...old, ...(r.items ?? [])] : r.items ?? []));
        setNext(r.nextCursor ?? "");
      } catch (e) {
        setErr(problemText(e));
      }
    },
    [p, filter],
  );
  useEffect(() => {
    void fetchPage("");
  }, [fetchPage]);
  useEffect(() => {
    api<{ items: WorkerPool[] }>("/worker-pools").then((r) => setPools(r.items ?? []), (e: unknown) => setErr(problemText(e)));
  }, []);

  const leaseText = (c: QueuedCampaign) => {
    if (!c.lease) return t("noLease");
    const until = Date.parse(c.lease.until);
    const expired = !c.lease.released && Number.isFinite(until) && until < now();
    return `${c.lease.worker} · ${new Date(c.lease.until).toLocaleString()}${expired ? ` (${t("leaseExpired")})` : ""}`;
  };
  return (
    <section aria-labelledby="ops-h">
      <h2 id="ops-h">{t("ops")}</h2>
      {err && <p role="alert" className="error">{err}</p>}
      {pools && (
        <table>
          <caption>{t("workerPools")}</caption>
          <thead><tr><th scope="col">ID</th><th scope="col">{t("runtime")}</th><th scope="col">{t("status")}</th></tr></thead>
          <tbody>
            {pools.map((w) => (
              <tr key={w.id}><th scope="row">{w.id}</th><td>{w.runtime}</td><td>{w.available ? t("available") : t("unavailable")}</td></tr>
            ))}
          </tbody>
        </table>
      )}
      <form className="inline" onSubmit={(e) => { e.preventDefault(); setFilter(state); }}>
        <label>
          {t("filterState")}
          <select name="state" value={state} onChange={(e) => setState(e.target.value)}>
            <option value="">{t("allStates")}</option>
            {STATES.map((s) => <option key={s} value={s}>{s}</option>)}
          </select>
        </label>
        <button type="submit">{t("apply")}</button>
      </form>
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items?.length === 0 && <p>{t("noCampaigns")}</p>}
      {items && items.length > 0 && GROUPS.map((g) => {
        const rows = items.filter((c) => groupOf(c.state) === g);
        if (!rows.length) return null;
        return (
          <div key={g} className="table-wrap" tabIndex={0} role="region" aria-label={`${t(g)} (${rows.length})`}>
            <table data-group={g}>
              <caption>{t(g)} ({rows.length})</caption>
              <thead>
                <tr><th scope="col">{t("campaign")}</th><th scope="col">{t("state")}</th><th scope="col">{t("lease")}</th><th scope="col">{t("attempt")}</th><th scope="col">{t("crashes")}</th><th scope="col">{t("verdict")}</th></tr>
              </thead>
              <tbody>
                {rows.map((c) => (
                  <tr key={c.id}>
                    <th scope="row"><a href={`/projects/${p}/campaigns/${encodeURIComponent(c.id)}`}><code>{c.id}</code></a></th>
                    <td>{c.state}</td>
                    <td>{leaseText(c)}</td>
                    <td>{c.attempt}</td>
                    <td>{c.crashes ?? 0}</td>
                    <td><Verdict value={c.verdict} /></td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        );
      })}
      {next && <p><button type="button" onClick={() => void fetchPage(next)}>{t("loadMore")}</button></p>}
    </section>
  );
}
