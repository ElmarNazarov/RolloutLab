"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import { api, ApiError } from "@/lib/client";
import { useT } from "./I18n";
import { Provenance } from "./Provenance";

export interface MissingInput { kind: string; ref: string; need: string }
export interface ApprovableStatus { resource: string; class?: string; digest: string; approved: boolean }
export interface Validation {
  release: string; digest: string; ready: boolean;
  missing: MissingInput[]; excluded: MissingInput[]; approvables: ApprovableStatus[] | null; drift: string[];
}
interface Release { id: string; specFile: string; resolved: { digest: string } }
interface Campaign { id: string }

/**
 * Release builder (RL-FR-31): import a spec from the project registry, then review the resolved
 * digest, missing inputs, excluded (hypothesized) inputs, approvable resources and registry drift
 * before starting a campaign. Missing inputs do not block the start: the campaign waits for them.
 */
/** A request to review a release; `n` changes on every press so the same id re-validates. */
export interface ReviewRequest { id: string; n: number }

export function ReleaseBuilder({ project, reviewRequest, onCreated, onStarted }: {
  project: string;
  reviewRequest?: ReviewRequest | null;
  onCreated?: (release: string) => void;
  onStarted: (campaign: string) => void;
}) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  const [spec, setSpec] = useState("release.yaml");
  const [v, setV] = useState<Validation | null>(null);
  const [specOf, setSpecOf] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  const fail = (x: unknown) => setErr(x instanceof ApiError ? `${x.code}: ${x.detail}` : String(x));

  const review = useCallback(
    async (id: string, specFile = "") => {
      setErr("");
      try {
        setV(await api<Validation>(`/projects/${p}/releases/${encodeURIComponent(id)}/validate`, { method: "POST" }));
        setSpecOf(specFile);
      } catch (x) {
        fail(x);
      }
    },
    [p],
  );
  useEffect(() => {
    if (reviewRequest) void review(reviewRequest.id);
  }, [reviewRequest, review]);
  // Move focus to the review so keyboard and screen-reader users land on the result.
  useEffect(() => {
    if (v) heading.current?.focus();
  }, [v]);

  async function create(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    setBusy(true);
    try {
      const rel = await api<Release>(`/projects/${p}/releases`, { method: "POST", body: JSON.stringify({ specFile: spec }) });
      onCreated?.(rel.id);
      await review(rel.id, rel.specFile);
    } catch (x) {
      fail(x);
    } finally {
      setBusy(false);
    }
  }
  async function start(mode: "full" | "model") {
    if (!v) return;
    setErr("");
    setBusy(true);
    try {
      const c = await api<Campaign>(`/projects/${p}/releases/${encodeURIComponent(v.release)}/campaigns`, {
        method: "POST",
        body: JSON.stringify({ mode }),
        headers: { "Idempotency-Key": `web-${crypto.randomUUID()}` },
      });
      onStarted(c.id);
    } catch (x) {
      fail(x);
    } finally {
      setBusy(false);
    }
  }

  const approvables = v?.approvables ?? [];
  return (
    <section aria-labelledby="builder-h">
      <h2 id="builder-h">{t("builder")}</h2>
      <p className="hint">{t("builderHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
      <form onSubmit={create} className="inline">
        <label>
          {t("specFile")}
          <input name="specFile" value={spec} onChange={(e) => setSpec(e.target.value)} required pattern="[A-Za-z0-9._\/\-]+" />
        </label>
        <button type="submit" disabled={busy}>{t("create")}</button>
      </form>
      {v && (
        <section role="region" aria-labelledby="review-h" className="review">
          <h3 id="review-h" ref={heading} tabIndex={-1}>{t("releaseReview", { id: v.release })}</h3>
          <dl className="kv">
            {specOf && (<><dt>{t("spec")}</dt><dd>{specOf}</dd></>)}
            <dt>{t("digest")}</dt><dd><code className="digest">{v.digest}</code></dd>
            <dt>{t("status")}</dt><dd>{v.ready ? t("ready") : t("notReady")}</dd>
          </dl>
          <h4>{t("missingInputs")}</h4>
          {v.missing.length ? (
            <ul>{v.missing.map((m) => <li key={`${m.kind}:${m.ref}`}><code>{m.kind} {m.ref}</code>: {m.need}</li>)}</ul>
          ) : <p>{t("noneItem")}</p>}
          {v.excluded.length > 0 && (
            <>
              <h4>{t("excludedInputs")}</h4>
              <ul>{v.excluded.map((m) => <li key={`${m.kind}:${m.ref}`}><code>{m.kind} {m.ref}</code>: {m.need} <Provenance kind="hypothesized" /></li>)}</ul>
            </>
          )}
          {approvables.length > 0 ? (
            <table>
              <caption>{t("approvables")}</caption>
              <thead>
                <tr><th scope="col">{t("resource")}</th><th scope="col">{t("resourceClass")}</th><th scope="col">{t("digest")}</th><th scope="col">{t("status")}</th></tr>
              </thead>
              <tbody>
                {approvables.map((a) => (
                  <tr key={a.resource}>
                    <th scope="row">{a.resource}</th>
                    <td>{a.class ?? ""}</td>
                    <td><code className="digest">{a.digest}</code></td>
                    <td>{a.approved ? t("approvalDone") : t("approvalPending")}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          ) : (
            <p>{t("approvables")}: {t("noneItem")}</p>
          )}
          <p className="hint">{t("approveInCampaign")}</p>
          {v.drift.length > 0 && (
            <>
              <h4>{t("drift")}</h4>
              <ul>{v.drift.map((d) => <li key={d}>{d}</li>)}</ul>
            </>
          )}
          <div className="row">
            <button type="button" onClick={() => start("full")} disabled={busy}>{t("startRehearsal")}</button>
            <button type="button" onClick={() => start("model")} disabled={busy}>{t("startPlan")}</button>
          </div>
        </section>
      )}
    </section>
  );
}
