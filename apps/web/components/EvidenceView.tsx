"use client";
import { useState } from "react";
import { api, ApiError } from "@/lib/client";
import { useT } from "./I18n";
import { Provenance } from "./Provenance";

interface EvRun {
  purpose: string; lab?: string; status: string; failure?: string; infraError?: string; traceRef?: string; actions?: number;
  firstFailure?: { afterSteps: number; phase: string; invariant: string; detail: string };
}
interface CandidateEvidence {
  id: string;
  runs?: EvRun[] | null;
  counterexample?: { id?: string; invariant?: string; actions?: string[]; violation?: { invariant: string; detail?: string } } | null;
}

/**
 * Evidence explorer (RL-FR-31): lab runs of one candidate (observed) with their stored traces, and
 * the model counterexample (model only) kept visibly separate.
 */
export function EvidenceView({ project, campaign, candidates, selected }: {
  project: string; campaign: string; candidates: string[]; selected: string | null;
}) {
  const { t } = useT();
  const base = `/projects/${encodeURIComponent(project)}/campaigns/${encodeURIComponent(campaign)}`;
  const [cand, setCand] = useState(selected ?? candidates[0] ?? "");
  const [ev, setEv] = useState<CandidateEvidence | null>(null);
  const [trace, setTrace] = useState<{ ref: string; body: string } | null>(null);
  const [err, setErr] = useState("");
  const fail = (x: unknown) => setErr(x instanceof ApiError ? `${x.code}: ${x.detail}` : String(x));

  async function show(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    setTrace(null);
    try {
      setEv(await api<CandidateEvidence>(`${base}/candidates/${encodeURIComponent(cand)}/evidence`));
    } catch (x) {
      fail(x);
    }
  }
  async function openTrace(ref: string) {
    setErr("");
    try {
      const body = await api<unknown>(`${base}/evidence/${encodeURIComponent(ref)}`);
      setTrace({ ref, body: JSON.stringify(body, null, 2) });
    } catch (x) {
      fail(x);
    }
  }

  if (!candidates.length) return null;
  const runs = ev?.runs ?? [];
  const cx = ev?.counterexample;
  return (
    <section aria-labelledby="evidence-h">
      <h2 id="evidence-h">{t("evidence")}</h2>
      {err && <p role="alert" className="error">{err}</p>}
      <form onSubmit={show} className="inline">
        <label>
          {t("candidate")}
          <select name="candidate" value={cand} onChange={(e) => setCand(e.target.value)}>
            {candidates.map((c) => <option key={c} value={c}>{c}{c === selected ? ` (${t("selected")})` : ""}</option>)}
          </select>
        </label>
        <button type="submit">{t("showEvidence")}</button>
      </form>
      {ev && (
        <>
          {runs.length === 0 ? (
            <p>{t("noRuns")}</p>
          ) : (
            <div className="table-wrap">
              <table>
                <caption>{t("runs")}</caption>
                <thead>
                  <tr><th scope="col">{t("purpose")}</th><th scope="col">{t("lab")}</th><th scope="col">{t("status")}</th><th scope="col">{t("trace")}</th></tr>
                </thead>
                <tbody>
                  {runs.map((r, i) => (
                    <tr key={`${r.purpose}-${i}`}>
                      <th scope="row">{r.purpose}</th>
                      <td>{r.lab ?? "—"}</td>
                      <td>
                        <code>{r.status}</code> <Provenance kind="observed" />
                        {r.firstFailure && (
                          <p>{t("firstFailure")}: {t("afterSteps", { n: r.firstFailure.afterSteps })} · {r.firstFailure.phase} · <code>{r.firstFailure.invariant}</code> — {r.firstFailure.detail}</p>
                        )}
                        {r.infraError && <p className="note">{r.infraError}</p>}
                      </td>
                      <td>
                        {r.traceRef ? (
                          <button type="button" onClick={() => openTrace(r.traceRef!)} aria-label={`${t("viewTrace")} ${r.purpose}`}>{t("viewTrace")}</button>
                        ) : "—"}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
          )}
          {cx && (
            <section aria-labelledby="cx-h">
              <h3 id="cx-h">{t("counterexample")} <Provenance kind="modeled" /></h3>
              <p>
                <code>{cx.violation?.invariant ?? cx.invariant ?? ""}</code>
                {cx.violation?.detail ? ` — ${cx.violation.detail}` : ""}
                {cx.actions?.length ? ` (${cx.actions.join(" → ")})` : ""}
              </p>
            </section>
          )}
          {trace && (
            <pre className="trace" tabIndex={0} role="region" aria-label={`${t("trace")} ${trace.ref}`}>{trace.body}</pre>
          )}
        </>
      )}
    </section>
  );
}
