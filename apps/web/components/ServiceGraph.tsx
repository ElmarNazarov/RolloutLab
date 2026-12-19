"use client";
import { useT } from "./I18n";
import { Provenance } from "./Provenance";

export interface StepGuard { kind: string; service?: string; version?: string; feature?: string; channel?: string; allowed?: string[]; reason?: string }
export interface PlanStep { index: number; action: string; guards?: StepGuard[] | null }
export interface PlanCandidate { id: string; actions?: string[]; steps?: PlanStep[] | null }

export interface DepNode { id: string; kind: string }
export interface DepEdge { from: string; to: string; relation: string; reason: string; candidates: string[] }

/** "deploy:api@v2" -> service:api; "migrate:m3" -> migration:m3; "flag:f" -> flag:f; others keep their verb. */
function actionNode(action: string): DepNode {
  const [verb = "", rest = ""] = action.split(":", 2);
  const name = rest.split("@")[0] || action;
  const kind = verb === "deploy" || verb === "drain" || verb === "scale" ? "service" : verb === "migrate" ? "migration" : verb === "flag" ? "flag" : verb || "step";
  return { id: `${kind}:${name}`, kind };
}
function guardNode(g: StepGuard): DepNode | null {
  if (g.service) return { id: `service:${g.service}`, kind: "service" };
  if (g.feature) return { id: `feature:${g.feature}`, kind: "feature" };
  if (g.channel) return { id: `channel:${g.channel}`, kind: "channel" };
  return null;
}
function relation(g: StepGuard): string {
  if (g.service) return g.version ? `${g.kind} (${g.version})` : g.kind;
  if (g.channel && g.allowed?.length) return `${g.kind} [${g.allowed.join(", ")}]`;
  return g.kind;
}

/**
 * Builds the service dependency graph from the planner's candidate steps: every guard of a step
 * (a version that must be drained, a feature that must be present or absent, a channel that must be
 * clean) is an edge from the component the step changes to the component the guard names.
 */
export function dependencyGraph(candidates: PlanCandidate[]): { nodes: DepNode[]; edges: DepEdge[] } {
  const nodes = new Map<string, DepNode>();
  const edges = new Map<string, DepEdge>();
  for (const c of candidates) {
    for (const s of c.steps ?? []) {
      const from = actionNode(s.action);
      nodes.set(from.id, from);
      for (const g of s.guards ?? []) {
        const to = guardNode(g);
        if (!to || to.id === from.id) continue;
        nodes.set(to.id, to);
        const rel = relation(g);
        const key = `${from.id}|${rel}|${to.id}`;
        const e = edges.get(key) ?? { from: from.id, to: to.id, relation: rel, reason: g.reason ?? "", candidates: [] };
        if (!e.candidates.includes(c.id)) e.candidates.push(c.id);
        edges.set(key, e);
      }
    }
  }
  const byId = (a: { id: string }, b: { id: string }) => a.id.localeCompare(b.id);
  return {
    nodes: [...nodes.values()].sort(byId),
    edges: [...edges.values()].sort((a, b) => a.from.localeCompare(b.from) || a.to.localeCompare(b.to) || a.relation.localeCompare(b.relation)),
  };
}

/**
 * Service dependency graph (RL-FR-31) as captioned tables with row headers: the components and,
 * for each, what it depends on and what needs it. Model-derived, so labelled "model only".
 */
export function ServiceGraph({ candidates }: { candidates: PlanCandidate[] }) {
  const { t } = useT();
  const { nodes, edges } = dependencyGraph(candidates);
  return (
    <section aria-labelledby="svc-h">
      <h3 id="svc-h">{t("serviceGraph")} <Provenance kind="modeled" /></h3>
      <p className="hint">{t("serviceGraphHelp")}</p>
      {edges.length === 0 ? (
        <p>{t("noDependencies")}</p>
      ) : (
        <>
          <div className="table-wrap" tabIndex={0} role="region" aria-label={t("components")}>
            <table>
              <caption>{t("components")}</caption>
              <thead>
                <tr><th scope="col">{t("component")}</th><th scope="col">{t("kind")}</th><th scope="col">{t("dependsOn")}</th><th scope="col">{t("neededBy")}</th></tr>
              </thead>
              <tbody>
                {nodes.map((n) => {
                  const out = [...new Set(edges.filter((e) => e.from === n.id).map((e) => e.to))];
                  const inc = [...new Set(edges.filter((e) => e.to === n.id).map((e) => e.from))];
                  return (
                    <tr key={n.id}>
                      <th scope="row"><code>{n.id}</code></th>
                      <td>{n.kind}</td>
                      <td>{out.length ? out.map((x) => <code key={x} className="dep">{x} </code>) : "—"}</td>
                      <td>{inc.length ? inc.map((x) => <code key={x} className="dep">{x} </code>) : "—"}</td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          </div>
          <div className="table-wrap" tabIndex={0} role="region" aria-label={t("dependencies")}>
            <table>
              <caption>{t("dependencies")}</caption>
              <thead>
                <tr><th scope="col">{t("component")}</th><th scope="col">{t("relation")}</th><th scope="col">{t("dependsOn")}</th><th scope="col">{t("reason")}</th><th scope="col">{t("candidate")}</th></tr>
              </thead>
              <tbody>
                {edges.map((e) => (
                  <tr key={`${e.from}|${e.relation}|${e.to}`}>
                    <th scope="row"><code>{e.from}</code></th>
                    <td><code>{e.relation}</code></td>
                    <td><code>{e.to}</code></td>
                    <td>{e.reason}</td>
                    <td>{e.candidates.join(", ")}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        </>
      )}
    </section>
  );
}
