"use client";
import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { api, ApiError, problemText } from "@/lib/client";
import { Approvals, type Approvable } from "./Approvals";
import { EvidenceView } from "./EvidenceView";
import { useT } from "./I18n";
import { Matrix, type CandidateRow } from "./Matrix";
import { Provenance } from "./Provenance";
import { RecoveryLab, type TrialSpec } from "./RecoveryLab";
import { ServiceGraph } from "./ServiceGraph";
import { StateGraph, type PlanGraph } from "./StateGraph";
import { Timeline, type Ev } from "./Timeline";
import { Verdict } from "./Verdict";

/** A coverage gap (result.coverage.gaps): unmodeled lab components and inventory are UNKNOWN. */
export interface CoverageGap { kind: string; subject: string; detail: string }
const UNKNOWN_GAPS = new Set(["unmodeledLabComponent", "unmodeledInventory"]);
const GAP_LABEL: Record<string, "gapUnmodeledLabComponent" | "gapUnmodeledInventory"> = {
  unmodeledLabComponent: "gapUnmodeledLabComponent",
  unmodeledInventory: "gapUnmodeledInventory",
};

interface Gate { passed: boolean; exitCode: number; mode: string; outcome: string; reason: string }
interface Campaign {
  id: string; project: string; release: string; state: string; verdict: string; mode: string; attempt: number;
  pendingApproval?: Approvable[]; waitingFor?: { kind: string; ref: string; need: string }[]; bundleId?: string;
  error?: { code: string; message: string }; summary?: { gate: Gate; selectedCandidate?: string }; trial?: TrialSpec | null;
}
interface Result {
  verdict: string; selectedCandidate: string | null; candidates: CandidateRow[]; negativeControl: string; gate: Gate;
  digests: Record<string, string>; trial?: TrialSpec | null;
  coverage: {
    model?: string; statement?: string; proofScope?: { statement?: string };
    gaps?: CoverageGap[] | null; untested?: string[]; unsupported?: string[]; excluded?: { kind: string; ref: string; need: string }[];
  };
}
export const TERMINAL = new Set(["COMPLETED", "FAILED", "CANCELLED", "POLICY_DENIED", "BUDGET_EXHAUSTED"]);

/**
 * Campaign view (RL-FR-31): status, approvals, candidate matrix, evidence explorer, export
 * (signed bundle and result document), state graph and timeline, all reachable with the keyboard.
 */
export function CampaignView({ project, campaign }: { project: string; campaign: string }) {
  const base = `/projects/${encodeURIComponent(project)}/campaigns/${encodeURIComponent(campaign)}`;
  const { t } = useT();
  const [c, setC] = useState<Campaign | null>(null);
  const [res, setRes] = useState<Result | null>(null);
  const [graph, setGraph] = useState<PlanGraph | null>(null);
  const [events, setEvents] = useState<Ev[]>([]);
  const [err, setErr] = useState("");
  const [revoked, setRevoked] = useState<{ bundle: string; reason: string } | null>(null);
  const after = useRef(0);
  const fail = (e: unknown) => setErr(problemText(e));
  const load = useCallback(async () => {
    try {
      const cur = await api<Campaign>(base);
      setC(cur);
      const ev = await api<{ items: Ev[] }>(`${base}/events?format=json&after=${after.current}`);
      if (ev.items.length) {
        after.current = ev.items[ev.items.length - 1]!.seq;
        setEvents((old) => [...old, ...ev.items]);
      }
      if (cur.state === "COMPLETED") setRes(await api<Result>(`${base}/results`));
    } catch (e) {
      fail(e);
    }
  }, [base]);
  const terminal = c ? TERMINAL.has(c.state) : false;
  const bundleId = c?.bundleId;
  // A revoked bundle is reported by the API as a problem with fields.revoked (RL-FR-26): show the
  // reason and do not offer a download that would fail.
  useEffect(() => {
    if (!bundleId) return;
    let live = true;
    api(`/projects/${encodeURIComponent(project)}/bundles/${encodeURIComponent(bundleId)}`).then(
      () => live && setRevoked(null),
      (e: unknown) => {
        if (!live) return;
        if (e instanceof ApiError && e.fields.revoked !== undefined) setRevoked({ bundle: bundleId, reason: e.fields.revoked });
      },
    );
    return () => {
      live = false;
    };
  }, [project, bundleId]);
  useEffect(() => {
    void load();
  }, [load]);
  useEffect(() => {
    if (terminal) return;
    const id = setInterval(() => void load(), 2000);
    return () => clearInterval(id);
  }, [load, terminal]);
  async function act(path: string) {
    try {
      await api(`${base}/${path}`, { method: "POST" });
      void load();
    } catch (e) {
      fail(e);
    }
  }
  async function loadGraph() {
    setErr("");
    try {
      setGraph(await api<PlanGraph>(`${base}/graph`));
    } catch (e) {
      fail(e);
    }
  }
  const gate = res?.gate ?? c?.summary?.gate;
  const statement = res?.coverage.statement ?? res?.coverage.proofScope?.statement;
  // On-demand recovery trials (RL-FR-29) never gate as pass, whatever the stored gate says.
  const trial = res?.trial ?? c?.trial ?? null;
  return (
    <>
      <h1>{campaign}</h1>
      {err && <p role="alert" className="error">{err}</p>}
      {!c ? (
        <p aria-busy="true">{t("loading")}</p>
      ) : (
        <>
          <dl className="kv" aria-live="polite">
            <dt>{t("state")}</dt><dd>{c.state} <small>(attempt {c.attempt}, {c.mode})</small></dd>
            <dt>{t("verdict")}</dt><dd><Verdict value={c.verdict} label={t("verdict")} /></dd>
            {trial ? (<><dt>{t("gate")}</dt><dd><Verdict value="RECOVERY_TRIALS_ONLY" /> {t("trialsOnly")}</dd></>) : gate && (<><dt>{t("gate")}</dt><dd><Verdict value={gate.outcome} /> {gate.passed ? t("passed") : t("blocked")} · exit {gate.exitCode} · {gate.mode}</dd></>)}
            {res && (<><dt>{t("selected")}</dt><dd>{res.selectedCandidate ?? "—"}</dd><dt>{t("negativeControl")}</dt><dd>{res.negativeControl}</dd></>)}
            {c.error && (<><dt>{t("error")}</dt><dd className="error">{c.error.code}: {c.error.message}</dd></>)}
          </dl>
          <div className="row">
            {!TERMINAL.has(c.state) && <button type="button" onClick={() => act("cancel")}>{t("cancel")}</button>}
            {(c.state === "FAILED" || c.state.startsWith("WAITING")) && <button type="button" onClick={() => act("resume")}>{t("resume")}</button>}
            <button type="button" onClick={() => void load()}>{t("refresh")}</button>
          </div>
          <Approvals project={project} campaign={campaign} pending={c.pendingApproval ?? []} onChange={() => void load()} />
          {c.waitingFor?.length ? (
            <section><h2>{t("waitingFor")}</h2><ul>{c.waitingFor.map((w) => <li key={w.ref}><code>{w.kind} {w.ref}</code>: {w.need}</li>)}</ul></section>
          ) : null}
          {res && (
            <>
              <h2>{t("matrix")}</h2>
              <Matrix candidates={res.candidates} selected={res.selectedCandidate} />
              <RecoveryLab project={project} campaign={campaign} candidates={res.candidates} trial={trial} />
              <section aria-labelledby="cov">
                <h2 id="cov">{t("coverage")}</h2>
                {statement && <p>{statement} <Provenance kind="modeled" /></p>}
                {res.coverage.gaps?.length ? (
                  <ul className="plain" aria-label={t("coverageGaps")}>
                    {res.coverage.gaps.map((g) => (
                      <li key={`${g.kind}|${g.subject}|${g.detail}`} className="note">
                        {UNKNOWN_GAPS.has(g.kind) && <Verdict value="UNKNOWN" />} {GAP_LABEL[g.kind] ? t(GAP_LABEL[g.kind]!) : g.kind}: <code>{g.subject}</code> — {g.detail}
                      </li>
                    ))}
                  </ul>
                ) : null}
                {res.coverage.untested?.map((u) => <p key={u} className="note">{t("untested")}: {u}</p>)}
                {res.coverage.unsupported?.map((u) => <p key={u} className="note">{u}</p>)}
                {res.coverage.excluded?.map((x) => <p key={x.ref} className="note">{t("excluded")}: {x.kind} {x.ref} — {x.need} <Provenance kind="hypothesized" /></p>)}
                <dl className="kv">{Object.entries(res.digests).map(([k, v]) => (<Fragment key={k}><dt>{k}</dt><dd><code className="digest">{v}</code></dd></Fragment>))}</dl>
              </section>
              <EvidenceView project={project} campaign={campaign} candidates={res.candidates.map((x) => x.id)} selected={res.selectedCandidate} />
            </>
          )}
          {(c.bundleId || res) && (
            <section aria-labelledby="export-h">
              <h2 id="export-h">{t("export")}</h2>
              <ul className="plain">
                {c.bundleId && revoked?.bundle === c.bundleId ? (
                  <li className="error">
                    {t("bundleRevoked")}: {revoked.reason} <code className="digest">{c.bundleId}</code>
                  </li>
                ) : c.bundleId ? (
                  <li>
                    {t("bundle")}:{" "}
                    <a href={`/api/rl/projects/${encodeURIComponent(project)}/bundles/${encodeURIComponent(c.bundleId)}/download`} download>{t("download")}</a>{" "}
                    <code className="digest">{c.bundleId}</code>
                  </li>
                ) : (
                  <li>{t("noBundle")}</li>
                )}
                {res && (
                  <li>
                    <a href={`/api/rl${base}/results`} download={`${campaign}-result.json`}>{t("exportResult")}</a>
                  </li>
                )}
              </ul>
            </section>
          )}
          <section aria-labelledby="graph-h">
            <h2 id="graph-h">{t("stateGraph")}</h2>
            {graph ? (
              <>
                <StateGraph graph={graph} />
                <ServiceGraph candidates={graph.candidates ?? []} />
              </>
            ) : <button type="button" onClick={() => void loadGraph()}>{t("showGraph")}</button>}
          </section>
          <Timeline events={events} />
        </>
      )}
    </>
  );
}
