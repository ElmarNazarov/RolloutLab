"use client";
import { useCallback, useEffect, useState } from "react";
import { api, problemText } from "@/lib/client";
import { useT } from "./I18n";
import { Verdict } from "./Verdict";

export interface TokenPrincipal {
  id: string; kind: string; subject: string; name: string; project?: string; scopes?: string[] | null;
  revoked: boolean; bootstrap?: boolean; createdAt: string; expiresAt?: string;
}

/** One token list (project service tokens or user tokens) with keyboard-reachable revoke buttons. */
function TokenTable({ title, id, listPath, revokePath }: { title: string; id: string; listPath: string; revokePath: (principal: string) => string }) {
  const { t } = useT();
  const [items, setItems] = useState<TokenPrincipal[] | null>(null);
  const [err, setErr] = useState("");
  const load = useCallback(() => {
    api<{ items: TokenPrincipal[] }>(listPath).then((r) => setItems(r.items ?? []), (e: unknown) => setErr(problemText(e)));
  }, [listPath]);
  useEffect(load, [load]);
  async function revoke(p: TokenPrincipal) {
    if (!window.confirm(t("confirmRevoke", { s: p.name || p.id }))) return;
    setErr("");
    try {
      await api(revokePath(p.id), { method: "DELETE" });
      load();
    } catch (e) {
      setErr(problemText(e));
    }
  }
  return (
    <section aria-labelledby={id}>
      <h3 id={id}>{title}</h3>
      {err && <p role="alert" className="error">{err}</p>}
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items?.length === 0 && <p>{t("noTokens")}</p>}
      {items && items.length > 0 && (
        <table>
          <caption>{title}</caption>
          <thead>
            <tr><th scope="col">{t("name")}</th><th scope="col">{t("subject")}</th><th scope="col">{t("scopes")}</th><th scope="col">{t("status")}</th><th scope="col">{t("expires")}</th><th scope="col"><span className="sr-only">{t("revoke")}</span></th></tr>
          </thead>
          <tbody>
            {items.map((p) => (
              <tr key={p.id}>
                <th scope="row">{p.name || p.id} <code className="digest">{p.id}</code></th>
                <td>{p.subject}</td>
                <td>{p.scopes?.join(", ") || "—"}</td>
                <td>{p.revoked ? t("revoked") : t("active")}</td>
                <td>{p.expiresAt ? <time dateTime={p.expiresAt}>{new Date(p.expiresAt).toLocaleString()}</time> : "—"}</td>
                <td>
                  {!p.revoked && (
                    <button type="button" onClick={() => void revoke(p)} aria-label={`${t("revoke")} ${p.name || p.id}`}>{t("revoke")}</button>
                  )}
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

/** Project service tokens and the caller's user tokens (RL-FR-01, RL-FR-31). Values are never shown. */
export function Tokens({ project }: { project: string }) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  return (
    <section aria-labelledby="tokens-h">
      <h2 id="tokens-h">{t("tokens")}</h2>
      <p className="hint">{t("tokensHelp")}</p>
      <TokenTable id="svc-tokens-h" title={t("serviceTokens")} listPath={`/projects/${p}/tokens`} revokePath={(x) => `/projects/${p}/tokens/${encodeURIComponent(x)}`} />
      <TokenTable id="user-tokens-h" title={t("userTokens")} listPath="/tokens" revokePath={(x) => `/tokens/${encodeURIComponent(x)}`} />
    </section>
  );
}

export interface PolicyInfo {
  id: string; source: string; path?: string; digest?: string;
  policy: { gate?: { mode?: string }; retention?: { evidenceDays?: number } };
}

/** Read-only list of the project's policies (registry files plus the builtin default). */
export function Policies({ project }: { project: string }) {
  const { t } = useT();
  const [items, setItems] = useState<PolicyInfo[] | null>(null);
  const [err, setErr] = useState("");
  useEffect(() => {
    api<{ items: PolicyInfo[] }>(`/projects/${encodeURIComponent(project)}/policies`).then((r) => setItems(r.items ?? []), (e: unknown) => setErr(problemText(e)));
  }, [project]);
  return (
    <section aria-labelledby="pol-h">
      <h2 id="pol-h">{t("policies")}</h2>
      <p className="hint">{t("policiesHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items && items.length > 0 && (
        <table>
          <caption>{t("policies")}</caption>
          <thead>
            <tr><th scope="col">ID</th><th scope="col">{t("source")}</th><th scope="col">{t("digest")}</th><th scope="col">{t("gateMode")}</th><th scope="col">{t("evidenceDays")}</th></tr>
          </thead>
          <tbody>
            {items.map((x) => (
              <tr key={x.id}>
                <th scope="row">{x.id}</th>
                <td>{x.source}{x.path ? <> (<code>{x.path}</code>)</> : null}</td>
                <td>{x.digest ? <code className="digest">{x.digest}</code> : "—"}</td>
                <td>{x.policy.gate?.mode ?? "—"}</td>
                <td>{x.policy.retention?.evidenceDays ?? "—"}</td>
              </tr>
            ))}
          </tbody>
        </table>
      )}
    </section>
  );
}

/** Registers a signed GitHub/GitLab webhook integration; the secret is an env var name only. */
export function Integrations({ project }: { project: string }) {
  const { t } = useT();
  const [f, setF] = useState({ provider: "github", secretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_", spec: "release.yaml", mode: "full", repo: "", notifyUrl: "" });
  const [err, setErr] = useState("");
  const [ok, setOk] = useState(false);
  const [busy, setBusy] = useState(false);
  const set = (k: keyof typeof f) => (e: React.ChangeEvent<HTMLInputElement | HTMLSelectElement>) => setF((o) => ({ ...o, [k]: e.target.value }));
  async function submit(e: React.FormEvent) {
    e.preventDefault();
    setErr("");
    setOk(false);
    setBusy(true);
    try {
      const body: Record<string, string> = { provider: f.provider, secretEnv: f.secretEnv, spec: f.spec, mode: f.mode, repo: f.repo };
      if (f.notifyUrl) body.notifyUrl = f.notifyUrl;
      await api(`/projects/${encodeURIComponent(project)}/integrations`, { method: "POST", body: JSON.stringify(body) });
      setOk(true);
    } catch (x) {
      setErr(problemText(x));
    } finally {
      setBusy(false);
    }
  }
  return (
    <section aria-labelledby="int-h">
      <h2 id="int-h">{t("integrations")}</h2>
      <p className="hint">{t("integrationHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
      {ok && <p role="status">{t("integrationCreated")}</p>}
      <form onSubmit={submit} className="stack">
        <label>{t("provider")}
          <select name="provider" value={f.provider} onChange={set("provider")}>
            <option value="github">GitHub</option>
            <option value="gitlab">GitLab</option>
          </select>
        </label>
        <label>{t("secretEnv")}
          <input name="secretEnv" value={f.secretEnv} onChange={set("secretEnv")} required pattern="ROLLOUTLAB_WEBHOOK_SECRET_[A-Z0-9_]{1,64}" />
        </label>
        <label>{t("specFile")}
          <input name="spec" value={f.spec} onChange={set("spec")} required />
        </label>
        <label>{t("mode")}
          <select name="mode" value={f.mode} onChange={set("mode")}>
            <option value="full">full</option>
            <option value="model">model</option>
          </select>
        </label>
        <label>{t("repo")}
          <input name="repo" value={f.repo} onChange={set("repo")} required />
        </label>
        <label>{t("notifyUrl")}
          <input name="notifyUrl" type="url" value={f.notifyUrl} onChange={set("notifyUrl")} pattern="https://.*" maxLength={512} />
        </label>
        <button type="submit" disabled={busy}>{t("register")}</button>
      </form>
    </section>
  );
}

export interface RetainedCampaign {
  id: string; state: string; verdict: string; retainUntil?: string;
  legalHold?: { by: string; reason: string; at: string } | null;
  artifactsDeleted?: { by: string; reason: string; at: string } | null;
}

/** Retention: legal hold (PUT .../legal-hold) and artifact deletion (POST .../artifacts:delete), RL-FR-34. */
export function Retention({ project }: { project: string }) {
  const { t } = useT();
  const p = encodeURIComponent(project);
  const [items, setItems] = useState<RetainedCampaign[] | null>(null);
  const [cid, setCid] = useState("");
  const [reason, setReason] = useState("");
  const [err, setErr] = useState("");
  const [busy, setBusy] = useState(false);
  const load = useCallback(() => {
    api<{ items: RetainedCampaign[] }>(`/projects/${p}/campaigns`).then((r) => {
      setItems(r.items ?? []);
      setCid((old) => old || r.items?.[0]?.id || "");
    }, (e: unknown) => setErr(problemText(e)));
  }, [p]);
  useEffect(load, [load]);
  const cur = items?.find((c) => c.id === cid);
  async function run(path: string, init: RequestInit) {
    setErr("");
    setBusy(true);
    try {
      await api(`/projects/${p}/campaigns/${encodeURIComponent(cid)}/${path}`, init);
      setReason("");
      load();
    } catch (x) {
      setErr(problemText(x));
    } finally {
      setBusy(false);
    }
  }
  function hold(on: boolean) {
    void run("legal-hold", { method: "PUT", body: JSON.stringify({ hold: on, reason: reason.trim() }) });
  }
  function del() {
    if (!window.confirm(t("confirmDeleteArtifacts", { s: cid }))) return;
    void run("artifacts:delete", { method: "POST", body: JSON.stringify({ reason: reason.trim() }) });
  }
  return (
    <section aria-labelledby="ret-h">
      <h2 id="ret-h">{t("retention")}</h2>
      <p className="hint">{t("retentionHelp")}</p>
      {err && <p role="alert" className="error">{err}</p>}
      {!items && !err && <p aria-busy="true">{t("loading")}</p>}
      {items && items.length > 0 && (
        <>
          <table>
            <caption>{t("retention")}</caption>
            <thead>
              <tr><th scope="col">{t("campaign")}</th><th scope="col">{t("verdict")}</th><th scope="col">{t("retainUntil")}</th><th scope="col">{t("legalHold")}</th><th scope="col">{t("artifactsDeleted")}</th></tr>
            </thead>
            <tbody>
              {items.map((c) => (
                <tr key={c.id}>
                  <th scope="row"><code>{c.id}</code></th>
                  <td><Verdict value={c.verdict} /></td>
                  <td>{c.retainUntil ? <time dateTime={c.retainUntil}>{new Date(c.retainUntil).toLocaleDateString()}</time> : "—"}</td>
                  <td>{c.legalHold ? `${t("held")}: ${c.legalHold.reason} (${c.legalHold.by})` : "—"}</td>
                  <td>{c.artifactsDeleted ? `${c.artifactsDeleted.reason} (${c.artifactsDeleted.by})` : "—"}</td>
                </tr>
              ))}
            </tbody>
          </table>
          <form className="stack" onSubmit={(e) => { e.preventDefault(); hold(!cur?.legalHold); }}>
            <label>{t("campaign")}
              <select name="retentionCampaign" value={cid} onChange={(e) => setCid(e.target.value)}>
                {items.map((c) => <option key={c.id} value={c.id}>{c.id}</option>)}
              </select>
            </label>
            <label>{t("reason")}
              <input name="reason" value={reason} onChange={(e) => setReason(e.target.value)} required maxLength={500} />
            </label>
            <div className="row">
              <button type="submit" disabled={busy || !cid}>{cur?.legalHold ? t("releaseHold") : t("placeHold")}</button>
              <button type="button" disabled={busy || !cid || !reason.trim() || !!cur?.legalHold} onClick={del}>{t("deleteArtifacts")}</button>
            </div>
          </form>
        </>
      )}
    </section>
  );
}
