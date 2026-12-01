"use client";
import { Fragment, use, useCallback, useEffect, useRef, useState } from "react";
import { Approvals, type Approvable } from "@/components/Approvals";
import { useT } from "@/components/I18n";
import { Matrix, type CandidateRow } from "@/components/Matrix";
import { Timeline, type Ev } from "@/components/Timeline";
import { Verdict } from "@/components/Verdict";
import { api, ApiError } from "@/lib/client";

interface Gate { passed: boolean; exitCode: number; mode: string; outcome: string; reason: string }
interface Campaign {
  id: string; project: string; release: string; state: string; verdict: string; mode: string; attempt: number;
  pendingApproval?: Approvable[]; waitingFor?: { kind: string; ref: string; need: string }[]; bundleId?: string;
  error?: { code: string; message: string }; summary?: { gate: Gate; selectedCandidate?: string };
}
interface Result {
  verdict: string; selectedCandidate: string | null; candidates: CandidateRow[]; negativeControl: string; gate: Gate;
  digests: Record<string, string>;
  coverage: { statement: string; untested?: string[]; unsupported?: string[]; excluded?: { kind: string; ref: string; need: string }[] };
}
const TERMINAL = new Set(["COMPLETED", "FAILED", "CANCELLED", "POLICY_DENIED", "BUDGET_EXHAUSTED"]);

export default function CampaignPage({ params }: { params: Promise<{ project: string; campaign: string }> }) {
  const { project, campaign } = use(params);
  const base = `/projects/${encodeURIComponent(project)}/campaigns/${encodeURIComponent(campaign)}`;
  const { t } = useT();
  const [c, setC] = useState<Campaign | null>(null);
  const [res, setRes] = useState<Result | null>(null);
  const [events, setEvents] = useState<Ev[]>([]);
  const [err, setErr] = useState("");
  const after = useRef(0);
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
      setErr(e instanceof ApiError ? `${e.code}: ${e.detail}` : String(e));
    }
  }, [base]);
  useEffect(() => {
    void load();
    const id = setInterval(() => {
      if (!c || !TERMINAL.has(c.state)) void load();
    }, 2000);
    return () => clearInterval(id);
  }, [load, c]);
  async function act(path: string) {
    try {
      await api(`${base}/${path}`, { method: "POST" });
      void load();
    } catch (e) {
      setErr(e instanceof ApiError ? `${e.code}: ${e.detail}` : String(e));
    }
  }
  const gate = res?.gate ?? c?.summary?.gate;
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
            {gate && (<><dt>{t("gate")}</dt><dd><Verdict value={gate.outcome} /> {gate.passed ? t("passed") : t("blocked")} · exit {gate.exitCode} · {gate.mode}</dd></>)}
            {res && (<><dt>{t("selected")}</dt><dd>{res.selectedCandidate ?? "—"}</dd><dt>Negative control</dt><dd>{res.negativeControl}</dd></>)}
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
              <section aria-labelledby="cov">
                <h2 id="cov">{t("coverage")}</h2>
                <p>{res.coverage.statement}</p>
                {res.coverage.untested?.map((u) => <p key={u} className="note">{t("untested")}: {u}</p>)}
                {res.coverage.excluded?.map((x) => <p key={x.ref} className="note">{t("excluded")}: {x.kind} {x.ref} — {x.need} ({t("hypothesized")})</p>)}
                <dl className="kv">{Object.entries(res.digests).map(([k, v]) => (<Fragment key={k}><dt>{k}</dt><dd><code className="digest">{v}</code></dd></Fragment>))}</dl>
              </section>
            </>
          )}
          {c.bundleId && (
            <section aria-labelledby="bd">
              <h2 id="bd">{t("bundle")}</h2>
              <a href={`/api/rl/projects/${encodeURIComponent(project)}/bundles/${encodeURIComponent(c.bundleId)}/download`} download>{t("download")}</a>{" "}
              <code className="digest">{c.bundleId}</code>
            </section>
          )}
          <Timeline events={events} />
        </>
      )}
    </>
  );
}
