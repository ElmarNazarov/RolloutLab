import { verdictTone } from "@/lib/i18n";

/** Shows the stable verdict code with a tone; the tone never upgrades unknown to pass. */
export function Verdict({ value, label }: { value: string | undefined | null; label?: string }) {
  const v = value || "—";
  const tone = verdictTone[v] ?? "unknown";
  return (
    <span className={`badge badge-${tone}`} data-tone={tone} aria-label={label ? `${label}: ${v}` : v}>
      {v}
    </span>
  );
}
