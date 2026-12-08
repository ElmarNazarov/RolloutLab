"use client";
import { useT } from "./I18n";
import { Provenance } from "./Provenance";
import { Verdict } from "./Verdict";

export interface Recovery { afterSteps: number; verdict: string; method?: string; declaredLoss?: string[] }
export interface Run { purpose: string; status: string; firstFailure?: { afterSteps: number; phase: string; invariant: string; detail: string } }
export interface CandidateRow {
  id: string;
  origin: string;
  actions: string[];
  modelVerdict: string;
  labVerdict: string;
  recovery?: Recovery[];
  runs?: Run[];
  notes?: string[];
  counterexample?: { invariant?: string; trace?: unknown[] } | null;
}

/** Candidate × verdict × recovery matrix. Lab verdicts are "observed"; model verdicts are "model only". */
export function Matrix({ candidates, selected }: { candidates: CandidateRow[]; selected: string | null }) {
  const { t } = useT();
  if (!candidates.length) return <p>{t("noCandidates")}</p>;
  return (
    <div className="table-wrap" tabIndex={0} role="region" aria-label={t("matrix")}>
      <table>
        <caption>{t("matrix")}</caption>
        <thead>
          <tr>
            <th scope="col">{t("candidate")}</th>
            <th scope="col">{t("origin")}</th>
            <th scope="col">{t("model")} <Provenance kind="modeled" /></th>
            <th scope="col">{t("lab")} <Provenance kind="observed" /></th>
            <th scope="col">{t("recovery")}</th>
            <th scope="col">{t("actions")}</th>
          </tr>
        </thead>
        <tbody>
          {candidates.map((c) => {
            const fail = c.runs?.find((r) => r.firstFailure)?.firstFailure;
            return (
              <tr key={c.id} aria-current={selected === c.id ? "true" : undefined} className={selected === c.id ? "selected" : undefined}>
                <th scope="row">
                  {c.id}
                  {selected === c.id && <span className="sr-only"> ({t("selected")})</span>}
                  {selected === c.id && <span aria-hidden="true"> ★</span>}
                </th>
                <td>{c.origin}</td>
                <td><Verdict value={c.modelVerdict} label={t("model")} /></td>
                <td>
                  <Verdict value={c.labVerdict || null} label={t("lab")} />
                  {fail && (
                    <details>
                      <summary>{t("firstFailure")}</summary>
                      <p>{t("afterSteps", { n: fail.afterSteps })} · {fail.phase} · <code>{fail.invariant}</code></p>
                      <p>{fail.detail}</p>
                    </details>
                  )}
                </td>
                <td>
                  <ul className="plain">
                    {(c.recovery ?? []).map((r) => (
                      <li key={r.afterSteps}>
                        {t("afterSteps", { n: r.afterSteps })}: <Verdict value={r.verdict} />
                        {r.declaredLoss?.length ? <small> − {r.declaredLoss.join(", ")}</small> : null}
                      </li>
                    ))}
                  </ul>
                </td>
                <td>
                  <ol className="steps">
                    {c.actions.map((a, i) => (
                      <li key={i}><code>{a}</code></li>
                    ))}
                  </ol>
                  {c.notes?.map((n, i) => <p key={i} className="note">{n}</p>)}
                </td>
              </tr>
            );
          })}
        </tbody>
      </table>
    </div>
  );
}
