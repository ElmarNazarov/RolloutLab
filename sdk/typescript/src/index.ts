import type { Campaign, Candidate, Coverage, Event, Gate, Page, Problem, Result, ServiceToken } from "./types.js";
export type * from "./types.js";

export const TERMINAL_STATES = new Set(["COMPLETED", "FAILED", "CANCELLED", "POLICY_DENIED", "BUDGET_EXHAUSTED"]);
export const BLOCKED_STATES = new Set(["WAITING_APPROVAL", "WAITING_INPUT"]);

/** A problem+json error. Branch on `code`; `detail` is informational only. */
export class RolloutLabError extends Error {
  constructor(public status: number, public code: string, public detail: string, public requestId = "") {
    super(`${status} ${code}: ${detail}${requestId ? ` (request ${requestId})` : ""}`);
    this.name = "RolloutLabError";
  }
}

export interface ClientOptions {
  baseUrl: string;
  /** Server-side token. Never ship an admin token to a browser; the web UI uses a session cookie. */
  token?: string;
  project: string;
  fetch?: typeof fetch;
  /** Send cookies (same-origin web UI). */
  credentials?: RequestCredentials;
}

const enc = encodeURIComponent;

export class Client {
  private readonly base: string;
  private readonly f: typeof fetch;

  constructor(private readonly opts: ClientOptions) {
    const u = new URL(opts.baseUrl);
    const loopback = ["localhost", "127.0.0.1", "[::1]"].includes(u.hostname);
    if (u.protocol !== "https:" && !(u.protocol === "http:" && loopback)) {
      throw new Error("baseUrl must be https (plain http only for loopback)");
    }
    this.base = opts.baseUrl.replace(/\/+$/, "");
    this.f = opts.fetch ?? globalThis.fetch.bind(globalThis);
  }

  private url(path: string, project = this.opts.project): string {
    return `${this.base}/v1/projects/${enc(project)}${path}`;
  }

  private async raw(method: string, path: string, body?: unknown, headers: Record<string, string> = {}, project?: string): Promise<Response> {
    const h: Record<string, string> = { Accept: "application/json", ...headers };
    if (this.opts.token) h.Authorization = `Bearer ${this.opts.token}`;
    let payload: BodyInit | undefined;
    if (body instanceof Uint8Array) {
      payload = body as unknown as BodyInit;
      h["Content-Type"] = "application/zip";
    } else if (body !== undefined) {
      payload = JSON.stringify(body);
      h["Content-Type"] = "application/json";
    }
    const init: RequestInit = { method, headers: h };
    if (payload !== undefined) init.body = payload;
    if (this.opts.credentials) init.credentials = this.opts.credentials;
    const res = await this.f(this.url(path, project), init);
    if (!res.ok) {
      let p: Partial<Problem> = {};
      try {
        p = (await res.json()) as Partial<Problem>;
      } catch {
        /* not problem+json */
      }
      throw new RolloutLabError(res.status, p.code ?? "UNKNOWN", p.detail ?? res.statusText, p.request_id ?? "");
    }
    return res;
  }

  private async json<T>(method: string, path: string, body?: unknown, headers?: Record<string, string>): Promise<T> {
    const res = await this.raw(method, path, body, headers);
    return (await res.json()) as T;
  }

  createRelease(specFile: string) {
    return this.json<{ id: string; resolved: { digest: string; specDigest: string } }>("POST", "/releases", { specFile });
  }
  validateRelease(releaseId: string) {
    return this.json<Record<string, unknown>>("POST", `/releases/${enc(releaseId)}/validate`);
  }
  listCampaigns(state?: string, cursor?: string) {
    const q = new URLSearchParams();
    if (state) q.set("state", state);
    if (cursor) q.set("cursor", cursor);
    return this.json<Page<Campaign>>("GET", `/campaigns${q.size ? `?${q}` : ""}`);
  }
  /** Starts (or returns the same) campaign. A key is generated when omitted so retries are safe. */
  startCampaign(releaseId: string, mode: "full" | "model" = "full", idempotencyKey?: string) {
    const key = idempotencyKey ?? `sdk-ts-${crypto.randomUUID()}`;
    return this.json<Campaign>("POST", `/releases/${enc(releaseId)}/campaigns`, { mode }, { "Idempotency-Key": key });
  }
  /** Starts on-demand recovery trials for a candidate of a finished campaign (RL-FR-29). Checkpoints
   * count completed steps (default: the candidate's default checkpoints). The trial campaign reports
   * recovery verdicts but never gates as pass (outcome RECOVERY_TRIALS_ONLY). */
  startRecoveryTrials(campaignId: string, candidateId: string, checkpoints?: number[], idempotencyKey?: string) {
    const key = idempotencyKey ?? `sdk-ts-${crypto.randomUUID()}`;
    return this.json<Campaign>("POST", `/campaigns/${enc(campaignId)}/candidates/${enc(candidateId)}/recovery-trials`,
      checkpoints?.length ? { checkpoints } : {}, { "Idempotency-Key": key });
  }
  campaign(id: string) {
    return this.json<Campaign>("GET", `/campaigns/${enc(id)}`);
  }
  /** Polls until terminal or blocked (approval/input). Rejects on timeout; never assumes success. */
  async wait(id: string, { timeoutMs = 3_600_000, pollMs = 2000, signal }: { timeoutMs?: number; pollMs?: number; signal?: AbortSignal } = {}) {
    const deadline = Date.now() + timeoutMs;
    for (;;) {
      const c = await this.campaign(id);
      if (TERMINAL_STATES.has(c.state) || BLOCKED_STATES.has(c.state)) return c;
      if (Date.now() > deadline) throw new Error(`campaign ${id} still ${c.state}`);
      if (signal?.aborted) throw new Error("aborted");
      await new Promise((r) => setTimeout(r, pollMs));
    }
  }
  events(id: string, after = 0) {
    return this.json<Page<Event>>("GET", `/campaigns/${enc(id)}/events?format=json&after=${after}`);
  }
  result(id: string) {
    return this.json<Result>("GET", `/campaigns/${enc(id)}/results`);
  }
  async matrix(id: string): Promise<Candidate[]> {
    return (await this.json<Page<Candidate>>("GET", `/campaigns/${enc(id)}/candidates`)).items;
  }
  coverage(id: string) {
    return this.json<Coverage>("GET", `/campaigns/${enc(id)}/coverage`);
  }
  graph(id: string) {
    return this.json<Record<string, unknown>>("GET", `/campaigns/${enc(id)}/graph`);
  }
  async gate(id: string): Promise<Gate> {
    return (await this.json<{ gate: Gate }>("GET", `/campaigns/${enc(id)}/gate`)).gate;
  }
  cancel(id: string) {
    return this.json<Campaign>("POST", `/campaigns/${enc(id)}/cancel`);
  }
  resume(id: string) {
    return this.json<Campaign>("POST", `/campaigns/${enc(id)}/resume`);
  }
  /** Accepted only from authenticated human reviewers; service tokens are refused server-side. */
  approve(id: string, resource: string, digest: string, comment = "") {
    return this.json<Campaign>("POST", `/campaigns/${enc(id)}/approvals`, { resource, digest, comment });
  }
  bundle(id: string) {
    return this.json<Record<string, unknown>>("GET", `/bundles/${enc(id)}`);
  }
  async downloadBundle(id: string): Promise<Uint8Array> {
    return new Uint8Array(await (await this.raw("GET", `/bundles/${enc(id)}/download`)).arrayBuffer());
  }
  inspectBundle(data: Uint8Array) {
    return this.json<{ valid: boolean; trusted: boolean; problems?: string[] }>("POST", "/bundles:inspect", data);
  }
  replayBundle(data: Uint8Array) {
    return this.json<Campaign>("POST", "/bundles:replay", data);
  }
  /** Service principals of `project` (default: this client's project), revoked ones included.
   * Requires member.manage (owner or admin); token values are never returned. */
  async listServiceTokens(project?: string): Promise<ServiceToken[]> {
    const res = await this.raw("GET", "/tokens", undefined, {}, project);
    return ((await res.json()) as Page<ServiceToken>).items;
  }
  /** Revokes a project service token at once (open event streams and downloads included). Idempotent. */
  async revokeServiceToken(principalId: string, project?: string): Promise<void> {
    await this.raw("DELETE", `/tokens/${enc(principalId)}`, undefined, {}, project);
  }
  /** Rotates a project service token (RL-FR-01, RL-FR-28). The new token is returned once. The old
   * token is revoked at once (graceSeconds 0) or stays valid for graceSeconds (at most 7 days, never
   * past its own expiry) while CI picks up the new one. Requires member.manage; a revoked or expired
   * token is CONFLICT. */
  async rotateServiceToken(principalId: string, opts: { graceSeconds?: number; project?: string } = {}): Promise<{ token: string; principal: ServiceToken; note: string }> {
    const graceSeconds = opts.graceSeconds ?? 0;
    if (!Number.isInteger(graceSeconds) || graceSeconds < 0 || graceSeconds > 604800) {
      throw new RangeError("graceSeconds must be an integer between 0 and 604800 (7 days)");
    }
    const res = await this.raw("POST", `/tokens/${enc(principalId)}/rotate`, { graceSeconds }, {}, opts.project);
    return (await res.json()) as { token: string; principal: ServiceToken; note: string };
  }
  audit(cursor?: string) {
    return this.json<Page<Record<string, unknown>>>("GET", `/audit${cursor ? `?cursor=${enc(cursor)}` : ""}`);
  }
}

/** Operations this client targets (checked against openapi.yaml by the test suite). */
export const COVERED: ReadonlyArray<readonly [string, string]> = [
  ["post", "/projects/{project}/releases"],
  ["post", "/projects/{project}/releases/{release}/validate"],
  ["get", "/projects/{project}/campaigns"],
  ["post", "/projects/{project}/releases/{release}/campaigns"],
  ["get", "/projects/{project}/campaigns/{campaign}"],
  ["get", "/projects/{project}/campaigns/{campaign}/events"],
  ["get", "/projects/{project}/campaigns/{campaign}/results"],
  ["get", "/projects/{project}/campaigns/{campaign}/candidates"],
  ["get", "/projects/{project}/campaigns/{campaign}/coverage"],
  ["get", "/projects/{project}/campaigns/{campaign}/graph"],
  ["get", "/projects/{project}/campaigns/{campaign}/gate"],
  ["post", "/projects/{project}/campaigns/{campaign}/cancel"],
  ["post", "/projects/{project}/campaigns/{campaign}/resume"],
  ["post", "/projects/{project}/campaigns/{campaign}/approvals"],
  ["post", "/projects/{project}/campaigns/{campaign}/candidates/{candidate}/recovery-trials"],
  ["get", "/projects/{project}/bundles/{bundle}"],
  ["get", "/projects/{project}/bundles/{bundle}/download"],
  ["post", "/projects/{project}/bundles:inspect"],
  ["post", "/projects/{project}/bundles:replay"],
  ["get", "/projects/{project}/audit"],
  ["get", "/projects/{project}/tokens"],
  ["delete", "/projects/{project}/tokens/{principal}"],
  ["post", "/projects/{project}/tokens/{principal}/rotate"],
];
