"use client";
import Link from "next/link";
import { use, useCallback, useEffect, useState } from "react";
import { useT } from "@/components/I18n";
import { ReleaseBuilder, type ReviewRequest } from "@/components/ReleaseBuilder";
import { Verdict } from "@/components/Verdict";
import { api, ApiError } from "@/lib/client";

interface Release { id: string; specFile: string; resolved: { digest: string }; missing?: { kind: string; ref: string; need: string }[]; createdAt: string }
interface Campaign { id: string; release: string; state: string; verdict: string; mode: string; createdAt: string }

export default function ProjectPage({ params }: { params: Promise<{ project: string }> }) {
  const { project } = use(params);
  const p = encodeURIComponent(project);
  const { t } = useT();
  const [rels, setRels] = useState<Release[]>([]);
  const [camps, setCamps] = useState<Campaign[]>([]);
  // A fresh object per press: pressing Review again (same id) re-validates and replaces a newer review.
  const [reviewRequest, setReviewRequest] = useState<ReviewRequest | null>(null);
  const [err, setErr] = useState("");
  const load = useCallback(() => {
    api<{ items: Release[] }>(`/projects/${p}/releases`).then((r) => setRels(r.items), (e: ApiError) => setErr(`${e.code}: ${e.detail}`));
    api<{ items: Campaign[] }>(`/projects/${p}/campaigns`).then((r) => setCamps(r.items), () => undefined);
  }, [p]);
  useEffect(load, [load]);
  return (
    <>
      <h1>{project}</h1>
      <nav aria-label={project} className="row">
        <Link href={`/projects/${p}/members`}>{t("members")}</Link>
        <Link href={`/projects/${p}/audit`}>{t("audit")}</Link>
        <Link href={`/projects/${p}/bundles`}>{t("bundles")}</Link>
        <Link href={`/projects/${p}/ops`}>{t("ops")}</Link>
        <Link href={`/projects/${p}/settings`}>{t("settings")}</Link>
      </nav>
      {err && <p role="alert" className="error">{err}</p>}
      <ReleaseBuilder
        project={project}
        reviewRequest={reviewRequest}
        onCreated={load}
        onStarted={(c) => { window.location.href = `/projects/${p}/campaigns/${encodeURIComponent(c)}`; }}
      />
      <h2>{t("releases")}</h2>
      <table>
        <caption className="sr-only">{t("releases")}</caption>
        <thead><tr><th scope="col">ID</th><th scope="col">{t("spec")}</th><th scope="col">{t("digest")}</th><th scope="col">{t("waitingFor")}</th><th scope="col"><span className="sr-only">{t("review")}</span></th></tr></thead>
        <tbody>
          {rels.map((r) => (
            <tr key={r.id}>
              <th scope="row"><code>{r.id}</code></th>
              <td>{r.specFile}</td>
              <td><code className="digest">{r.resolved.digest}</code></td>
              <td>{r.missing?.length ? r.missing.map((m) => `${m.kind} ${m.ref}`).join(", ") : "—"}</td>
              <td>
                <button type="button" onClick={() => setReviewRequest((prev) => ({ id: r.id, n: (prev?.n ?? 0) + 1 }))} aria-label={`${t("review")} ${r.id}`}>{t("review")}</button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <h2>{t("campaigns")}</h2>
      <table>
        <caption className="sr-only">{t("campaigns")}</caption>
        <thead><tr><th scope="col">ID</th><th scope="col">{t("state")}</th><th scope="col">{t("verdict")}</th><th scope="col">{t("mode")}</th></tr></thead>
        <tbody>
          {camps.map((c) => (
            <tr key={c.id}>
              <th scope="row"><Link href={`/projects/${p}/campaigns/${encodeURIComponent(c.id)}`}><code>{c.id}</code></Link></th>
              <td>{c.state}</td>
              <td><Verdict value={c.verdict} /></td>
              <td>{c.mode}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </>
  );
}
