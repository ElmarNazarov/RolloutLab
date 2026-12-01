"use client";
import Link from "next/link";
import { use, useCallback, useEffect, useState } from "react";
import { useT } from "@/components/I18n";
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
  const [spec, setSpec] = useState("release.yaml");
  const [err, setErr] = useState("");
  const load = useCallback(() => {
    api<{ items: Release[] }>(`/projects/${p}/releases`).then((r) => setRels(r.items), (e: ApiError) => setErr(`${e.code}: ${e.detail}`));
    api<{ items: Campaign[] }>(`/projects/${p}/campaigns`).then((r) => setCamps(r.items), () => undefined);
  }, [p]);
  useEffect(load, [load]);
  async function create(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    try {
      await api(`/projects/${p}/releases`, { method: "POST", body: JSON.stringify({ specFile: spec }) });
      load();
    } catch (x) {
      setErr(x instanceof ApiError ? `${x.code}: ${x.detail}` : String(x));
    }
  }
  async function start(rel: string, mode: "full" | "model") {
    try {
      const c = await api<Campaign>(`/projects/${p}/releases/${encodeURIComponent(rel)}/campaigns`, {
        method: "POST",
        body: JSON.stringify({ mode }),
        headers: { "Idempotency-Key": `web-${crypto.randomUUID()}` },
      });
      window.location.href = `/projects/${p}/campaigns/${encodeURIComponent(c.id)}`;
    } catch (x) {
      setErr(x instanceof ApiError ? `${x.code}: ${x.detail}` : String(x));
    }
  }
  return (
    <>
      <h1>{project}</h1>
      {err && <p role="alert" className="error">{err}</p>}
      <h2>{t("createRelease")}</h2>
      <form onSubmit={create} className="inline">
        <label>
          {t("specFile")}
          <input value={spec} onChange={(e) => setSpec(e.target.value)} required pattern="[A-Za-z0-9._/-]+" />
        </label>
        <button type="submit">{t("create")}</button>
      </form>
      <h2>{t("releases")}</h2>
      <table>
        <thead><tr><th scope="col">ID</th><th scope="col">Spec</th><th scope="col">Digest</th><th scope="col">{t("waitingFor")}</th><th scope="col" /></tr></thead>
        <tbody>
          {rels.map((r) => (
            <tr key={r.id}>
              <th scope="row"><code>{r.id}</code></th>
              <td>{r.specFile}</td>
              <td><code className="digest">{r.resolved.digest}</code></td>
              <td>{r.missing?.length ? r.missing.map((m) => `${m.kind} ${m.ref}`).join(", ") : "—"}</td>
              <td className="row">
                <button type="button" onClick={() => start(r.id, "full")}>{t("startRehearsal")}</button>
                <button type="button" onClick={() => start(r.id, "model")}>{t("startPlan")}</button>
              </td>
            </tr>
          ))}
        </tbody>
      </table>
      <h2>{t("campaigns")}</h2>
      <table>
        <thead><tr><th scope="col">ID</th><th scope="col">{t("state")}</th><th scope="col">{t("verdict")}</th><th scope="col">Mode</th></tr></thead>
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
