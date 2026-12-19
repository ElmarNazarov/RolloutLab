"use client";
import { useT } from "./I18n";
import { Provenance } from "./Provenance";
import type { PlanCandidate } from "./ServiceGraph";
import { Verdict } from "./Verdict";

export interface GraphNode { id: number; hash: string; status: string; goal: boolean }
export interface GraphEdge { from: number; to: number; action: string }
export interface PlanGraph {
  verdict: string;
  /** Planner candidates with their steps and guards (source of the service dependency graph). */
  candidates?: PlanCandidate[];
  stats: { statesExplored: number; edges: number; unsafeStates: number; unknownStates: number; goalStates?: number; truncated?: boolean };
  proofScope?: { exhaustiveWithinBounds?: boolean; statement?: string };
  counterexamples?: { id: string; actions: string[]; violation: { invariant: string; detail?: string } }[];
  stateGraph?: { nodes: GraphNode[]; edges: GraphEdge[]; truncatedForExport: boolean } | null;
}

/** Rows rendered per table; larger exports are summarised so the page stays usable with a keyboard. */
const MAX_ROWS = 500;

/**
 * Accessible rendering of the planner's state graph (GET .../graph): captioned tables of model
 * states and transitions instead of a pointer-only drawing (RL-FR-31). Everything here is
 * model-only; a model state without violations is never called safe.
 */
export function StateGraph({ graph }: { graph: PlanGraph }) {
  const { t } = useT();
  const sg = graph.stateGraph;
  const statusLabel = (s: string) => (s === "unsafe" ? t("graphUnsafe") : s === "unknown" ? t("graphUnknown") : s === "safe" ? t("graphOk") : s);
  const statusTone = (s: string) => (s === "unsafe" ? "fail" : "unknown");
  const nodes = sg?.nodes.slice(0, MAX_ROWS) ?? [];
  const edges = sg?.edges.slice(0, MAX_ROWS) ?? [];
  return (
    <div>
      <p>
        <Provenance kind="modeled" /> {t("planVerdict")}: <Verdict value={graph.verdict} />{" "}
        {t("graphStats", { states: graph.stats.statesExplored, edges: graph.stats.edges, unsafe: graph.stats.unsafeStates, unknown: graph.stats.unknownStates })}
      </p>
      {graph.proofScope?.statement && (
        <p className="note">{t("proofScope")}: {graph.proofScope.statement}</p>
      )}
      {graph.counterexamples?.length ? (
        <section aria-labelledby="sg-cx">
          <h3 id="sg-cx">{t("counterexamples")} <Provenance kind="modeled" /></h3>
          <ul>
            {graph.counterexamples.map((c) => (
              <li key={c.id}>
                <code>{c.id}</code>: <code>{c.violation.invariant}</code>
                {c.violation.detail ? ` — ${c.violation.detail}` : ""} ({c.actions.join(" → ")})
              </li>
            ))}
          </ul>
        </section>
      ) : null}
      {!sg ? (
        <p>{t("graphNone")}</p>
      ) : (
        <>
          {(sg.truncatedForExport || sg.nodes.length > MAX_ROWS) && (
            <p className="note">{t("graphTruncated", { n: nodes.length, total: Math.max(graph.stats.statesExplored, sg.nodes.length) })}</p>
          )}
          <div className="table-wrap" tabIndex={0} role="region" aria-label={t("graphStates")}>
            <table>
              <caption>{t("graphStates")}</caption>
              <thead>
                <tr><th scope="col">{t("graphState")}</th><th scope="col">{t("digest")}</th><th scope="col">{t("status")}</th><th scope="col">{t("graphGoal")}</th></tr>
              </thead>
              <tbody>
                {nodes.map((n) => (
                  <tr key={n.id}>
                    <th scope="row">S{n.id}</th>
                    <td><code className="digest">{n.hash}</code></td>
                    <td><span className={`badge badge-${statusTone(n.status)}`} data-status={n.status}>{statusLabel(n.status)}</span></td>
                    <td>{n.goal ? t("yes") : t("no")}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
          <div className="table-wrap" tabIndex={0} role="region" aria-label={t("graphEdges")}>
            <table>
              <caption>{t("graphEdges")}</caption>
              <thead>
                <tr><th scope="col">{t("graphFrom")}</th><th scope="col">{t("action")}</th><th scope="col">{t("graphTo")}</th></tr>
              </thead>
              <tbody>
                {edges.map((e, i) => (
                  <tr key={`${e.from}-${e.to}-${i}`}>
                    <th scope="row">S{e.from}</th>
                    <td><code>{e.action}</code></td>
                    <td>S{e.to}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </div>
  );
}
