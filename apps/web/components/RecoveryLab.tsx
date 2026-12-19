"use client";
import { useState } from "react";
import { api, problemText } from "@/lib/client";
import { useT } from "./I18n";
import { Provenance } from "./Provenance";
import { Verdict } from "./Verdict";

export interface RecoveryTrial { method: string; status: string; detail?: string; lab?: string }
export interface CheckpointRecovery {
  afterSteps: number; verdict: string; method?: string; declaredLoss?: string[]; trials?: RecoveryTrial[] | null;
}
export interface RecoveryCandidate { id: string; actions: string[]; recovery?: CheckpointRecovery[] | null }
export interface TrialSpec { parent: string; candidate: string; checkpoints?: number[] }

export const MAX_TRIAL_CHECKPOINTS = 8;

/**
 * Recovery Lab (RL-FR-29, RL-FR-31): recovery verdicts per checkpoint, side by side across
 * candidates, and a form that starts on-demand recovery trials for one candidate. A checkpoint a
 * candidate did not test is shown as "not tested", never as a pass; a trials campaign is labelled
 * RECOVERY_TRIALS_ONLY and never as a release decision.
 */
export function RecoveryLab({ project, campaign, candidates, trial, onStarted }: {
  project: string;
  campaign: string;
  candidates: RecoveryCandidate[];
  trial?: TrialSpec | null;
  onStarted?: (campaign: string) => void;
}) {
  const { t } = useT();
  const base = `/projects/${encodeURIComponent(project)}/campaigns/${encodeURIComponent(campaign)}`;
  const [cand, setCand] = useState(candidates[0]?.id ?? "");
  const [picked, setPicked] = useState<number[]>([]);
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const [started, setStarted] = useState("");

  const steps = Array.from(new Set(candidates.flatMap((c) => (c.recovery ?? []).map((r) => r.afterSteps)))).sort((a, b) => a - b);
  const chosen = candidates.find((c) => c.id === cand);
  const maxSteps = chosen?.actions.length ?? 0;

  function toggle(n: number) {
    setPicked((old) => (old.includes(n) ? old.filter((x) => x !== n) : [...old, n].sort((a, b) => a - b)));
  }
  async function start(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    if (picked.length > MAX_TRIAL_CHECKPOINTS) {
      setErr(t("tooManyCheckpoints"));
      return;
    }
    setBusy(true);
    try {
      const c = await api<{ id: string }>(`${base}/candidates/${encodeURIComponent(cand)}/recovery-trials`, {
        method: "POST",
        body: JSON.stringify(picked.length ? { checkpoints: picked } : {}),
        headers: { "Idempotency-Key": `web-${crypto.randomUUID()}` },
      });
      setStarted(c.id);
      onStarted?.(c.id);
    } catch (x) {
      setErr(problemText(x));
    } finally {
      setBusy(false);
    }
  }

  return (
    <section aria-labelledby="rlab-h">
      <h2 id="rlab-h">{t("recoveryLab")}</h2>
      {trial && (
        <p className="note" role="note">
          <Verdict value="RECOVERY_TRIALS_ONLY" label={t("gate")} /> {t("trialsOnly")}{" "}
          {t("trialOf", { cand: trial.candidate, parent: trial.parent })}
        </p>
      )}
      <p className="hint">{t("recoveryCompareHelp")}</p>
      {steps.length === 0 ? (
        <p>{t("noRecovery")}</p>
      ) : (
        <div className="table-wrap" tabIndex={0} role="region" aria-label={t("recoveryCompare")}>
          <table>
            <caption>{t("recoveryCompare")} <Provenance kind="observed" /></caption>
            <thead>
              <tr>
                <th scope="col">{t("checkpoint")}</th>
                {candidates.map((c) => <th scope="col" key={c.id}>{c.id}</th>)}
              </tr>
            </thead>
            <tbody>
              {steps.map((n) => (
                <tr key={n}>
                  <th scope="row">{t("afterSteps", { n })}</th>
                  {candidates.map((c) => {
                    const r = c.recovery?.find((x) => x.afterSteps === n);
                    return (
                      <td key={c.id} data-candidate={c.id} data-checkpoint={n}>
                        {r ? (
                          <>
                            <Verdict value={r.verdict} label={`${c.id} ${t("afterSteps", { n })}`} />
                            {r.method && <small> {t("method")}: {r.method}</small>}
                            {r.declaredLoss?.length ? <p className="note">{t("declaredLoss")}: {r.declaredLoss.join(", ")}</p> : null}
                            {r.trials?.length ? (
                              <details>
                                <summary>{t("trials", { n: r.trials.length })}</summary>
                                <ul className="plain">
                                  {r.trials.map((tr, i) => (
                                    <li key={i}><code>{tr.method}</code>: <code>{tr.status}</code>{tr.detail ? ` — ${tr.detail}` : ""}</li>
                                  ))}
                                </ul>
                              </details>
                            ) : null}
                          </>
                        ) : (
                          <span className="badge badge-unknown" data-tone="unknown">{t("notTested")}</span>
                        )}
                      </td>
                    );
                  })}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {candidates.length > 0 && !trial && (
        <form onSubmit={start} aria-labelledby="trials-h">
          <h3 id="trials-h">{t("startTrials")}</h3>
          <p className="hint">{t("startTrialsHelp")}</p>
          {err && <p role="alert" className="error">{err}</p>}
          <label>
            {t("candidate")}
            <select name="trialCandidate" value={cand} onChange={(e) => { setCand(e.target.value); setPicked([]); }}>
              {candidates.map((c) => <option key={c.id} value={c.id}>{c.id}</option>)}
            </select>
          </label>
          {maxSteps > 0 && (
            <fieldset>
              <legend>{t("checkpoints")}</legend>
              {Array.from({ length: maxSteps }, (_, i) => i + 1).map((n) => (
                <label key={n} className="check">
                  <input type="checkbox" name="checkpoint" value={n} checked={picked.includes(n)} onChange={() => toggle(n)} />
                  {t("afterSteps", { n })}
                </label>
              ))}
            </fieldset>
          )}
          <button type="submit" disabled={busy || !cand}>{t("startTrials")}</button>
          {started && (
            <p role="status">
              {t("trialStarted")}{" "}
              <a href={`/projects/${encodeURIComponent(project)}/campaigns/${encodeURIComponent(started)}`}><code>{started}</code></a>
            </p>
          )}
        </form>
      )}
    </section>
  );
}
