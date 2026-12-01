"use client";
import { useT } from "./I18n";

export interface Ev { seq: number; type: string; at: string; data: unknown }

export function Timeline({ events }: { events: Ev[] }) {
  const { t } = useT();
  const shown = events.filter((e) => e.type !== "lab").slice(-60);
  return (
    <section aria-labelledby="tl">
      <h2 id="tl">{t("timeline")}</h2>
      <ol className="timeline" aria-live="polite">
        {shown.map((e) => (
          <li key={e.seq}>
            <time dateTime={e.at}>{new Date(e.at).toLocaleTimeString()}</time> <strong>{e.type}</strong>{" "}
            <code className="ev">{JSON.stringify(e.data)?.slice(0, 160)}</code>
          </li>
        ))}
      </ol>
    </section>
  );
}
