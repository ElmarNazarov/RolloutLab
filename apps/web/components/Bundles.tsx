"use client";
import { useRef, useState } from "react";
import { ApiError, problemText, uploadZip } from "@/lib/client";
import { useT } from "./I18n";
import { Verdict } from "./Verdict";

export interface InspectReport {
  valid: boolean; signatureValid: boolean; trusted: boolean; expired: boolean; keyId?: string; digest: string;
  problems?: string[] | null;
  manifest?: { bundleId?: string; campaignId?: string; candidateId?: string; verdict?: string; createdAt?: string; expiresAt?: string } | null;
}

/**
 * Bundle inspect and replay upload (RL-FR-26, RL-FR-27, RL-FR-31). The archive goes to
 * POST .../bundles:inspect (checked, never executed) or .../bundles:replay (a fresh lab replay of a
 * trusted bundle). A signed verdict in an untrusted, invalid or expired bundle is not a result.
 */
export function Bundles({ project }: { project: string }) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  const fileRef = useRef<HTMLInputElement>(null);
  const [report, setReport] = useState<InspectReport | null>(null);
  const [campaign, setCampaign] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);

  async function send(kind: "inspect" | "replay") {
    setErr("");
    setCampaign("");
    const file = fileRef.current?.files?.[0];
    if (!file) {
      setErr(t("chooseFile"));
      return;
    }
    setBusy(true);
    try {
      if (kind === "inspect") {
        setReport((await uploadZip<InspectReport>(`/projects/${p}/bundles:inspect`, file)).body);
      } else {
        const r = await uploadZip<{ id?: string; report?: InspectReport }>(`/projects/${p}/bundles:replay`, file);
        if (r.body.report) {
          setReport(r.body.report);
        } else {
          setReport(null);
          setCampaign(r.body.id ?? "");
        }
      }
    } catch (x) {
      setErr(x instanceof ApiError && x.fields.revoked !== undefined ? `${t("bundleRevoked")}: ${x.fields.revoked}` : problemText(x));
    } finally {
      setBusy(false);
    }
  }

  const accepted = report ? report.valid && report.signatureValid && report.trusted && !report.expired : false;
  const yesNo = (v: boolean) => (v ? t("yes") : t("no"));
  return (
    <section aria-labelledby="bundles-h">
      <h2 id="bundles-h">{t("bundleUpload")}</h2>
      <p className="hint">{t("bundleUploadHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
      <form className="inline" onSubmit={(e) => { e.preventDefault(); void send("inspect"); }}>
        <label>
          {t("bundleFile")}
          <input ref={fileRef} type="file" name="bundle" accept=".zip,application/zip" />
        </label>
        <button type="submit" disabled={busy}>{t("inspect")}</button>
        <button type="button" disabled={busy} onClick={() => void send("replay")}>{t("replay")}</button>
      </form>
      {campaign && (
        <p role="status">
          {t("replayStarted")} <a href={`/projects/${p}/campaigns/${encodeURIComponent(campaign)}`}><code>{campaign}</code></a>
        </p>
      )}
      {report && (
        <section aria-labelledby="inspect-h" role="region">
          <h3 id="inspect-h">{t("inspectReport")}</h3>
          <table>
            <caption>{t("inspectReport")}</caption>
            <tbody>
              <tr><th scope="row">{t("valid")}</th><td data-check="valid">{yesNo(report.valid)}</td></tr>
              <tr><th scope="row">{t("signatureValid")}</th><td data-check="signatureValid">{yesNo(report.signatureValid)}</td></tr>
              <tr><th scope="row">{t("trusted")}</th><td data-check="trusted">{yesNo(report.trusted)}</td></tr>
              <tr><th scope="row">{t("expired")}</th><td data-check="expired">{yesNo(report.expired)}</td></tr>
              <tr><th scope="row">{t("keyId")}</th><td><code>{report.keyId || "—"}</code></td></tr>
              <tr><th scope="row">{t("digest")}</th><td><code className="digest">{report.digest}</code></td></tr>
              {report.manifest?.bundleId && <tr><th scope="row">{t("bundle")}</th><td><code>{report.manifest.bundleId}</code></td></tr>}
              {report.manifest?.campaignId && <tr><th scope="row">{t("campaign")}</th><td><code>{report.manifest.campaignId}</code></td></tr>}
              {report.manifest?.candidateId && <tr><th scope="row">{t("candidate")}</th><td><code>{report.manifest.candidateId}</code></td></tr>}
              {report.manifest?.verdict && (
                <tr>
                  <th scope="row">{t("signedVerdict")}</th>
                  {/* A verdict signed into a bundle that is not accepted here is shown as UNKNOWN in tone. */}
                  <td>{accepted ? <Verdict value={report.manifest.verdict} label={t("signedVerdict")} /> : <span className="badge badge-unknown" data-tone="unknown">{report.manifest.verdict}</span>}</td>
                </tr>
              )}
            </tbody>
          </table>
          {report.problems?.length ? (
            <>
              <h4>{t("problems")}</h4>
              <ul>{report.problems.map((x) => <li key={x} className="error">{x}</li>)}</ul>
            </>
          ) : null}
        </section>
      )}
    </section>
  );
}
