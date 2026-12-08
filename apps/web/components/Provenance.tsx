"use client";
import { useT } from "./I18n";

export type ProvenanceKind = "observed" | "modeled" | "hypothesized";

/**
 * Marks where a statement comes from (RL-FR-31): observed in the lab, model only, or a hypothesis
 * from an unapproved / excluded input. Each kind has its own text and class, never only a colour.
 */
export function Provenance({ kind }: { kind: ProvenanceKind }) {
  const { t } = useT();
  return (
    <small className={`prov prov-${kind}`} data-provenance={kind}>
      {t(kind)}
    </small>
  );
}
