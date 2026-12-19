// RL-FR-31, RL-FR-29, RL-FR-34, RL-T-27, RL-NFR-18: Recovery Lab compare-per-checkpoint and recovery
// trials, bundle inspect / replay upload, service dependency graph, settings (tokens, policies,
// integrations, retention) and the Ops queue view are keyboard-usable, captioned, and never show
// UNKNOWN / RECOVERY_TRIALS_ONLY / untrusted verdicts with a pass tone.
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { Bundles } from "@/components/Bundles";
import { CampaignView } from "@/components/CampaignView";
import { I18nProvider } from "@/components/I18n";
import { Ops } from "@/components/Ops";
import { RecoveryLab, type RecoveryCandidate } from "@/components/RecoveryLab";
import { dependencyGraph, ServiceGraph, type PlanCandidate } from "@/components/ServiceGraph";
import { Integrations, Policies, Retention, Tokens } from "@/components/Settings";
import { en, ru, t } from "@/lib/i18n";
import { installFakeApi, type Call } from "./fakeApi";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

async function tabTo(user: UserEvent, match: (el: Element) => boolean, max = 80): Promise<HTMLElement> {
  for (let i = 0; i < max; i++) {
    await user.tab();
    const el = document.activeElement;
    if (el && el !== document.body && match(el)) return el as HTMLElement;
  }
  throw new Error("element not reachable with the Tab key");
}
const named = (role: string, name: RegExp | string) => (el: Element) => {
  const tag = el.tagName === "INPUT" ? ((el as HTMLInputElement).type === "checkbox" ? "checkbox" : (el as HTMLInputElement).type === "file" ? "file" : "textbox") : "";
  const r = el.getAttribute("role") ?? ({ BUTTON: "button", A: "link", SELECT: "combobox" } as Record<string, string>)[el.tagName] ?? tag;
  if (r !== role) return false;
  const text = el.getAttribute("aria-label") ?? el.closest("label")?.textContent ?? el.textContent ?? "";
  return typeof name === "string" ? text.includes(name) : name.test(text);
};
const wrap = (ui: React.ReactNode, lang: "en" | "ru" = "en") => <I18nProvider lang={lang}>{ui}</I18nProvider>;

const recCandidates: RecoveryCandidate[] = [
  {
    id: "cand-01", actions: ["migrate:expand", "deploy:api", "migrate:contract"],
    recovery: [
      { afterSteps: 1, verdict: "ROLLBACK_TESTED", method: "rollback", trials: [{ method: "rollback", status: "PASS", detail: "old api healthy" }] },
      { afterSteps: 2, verdict: "UNKNOWN", trials: [] },
    ],
  },
  {
    id: "cand-02", actions: ["deploy:api", "migrate:expand"],
    recovery: [{ afterSteps: 2, verdict: "RESTORE_TESTED_WITH_DECLARED_LOSS", method: "restore", declaredLoss: ["orders written after backup"] }],
  },
];

describe("Recovery Lab (RL-FR-29, RL-FR-31)", () => {
  it("compares recovery verdicts per checkpoint side by side with row headers and marks untested checkpoints", () => {
    render(wrap(<RecoveryLab project="demo" campaign="cmp-1" candidates={recCandidates} />));
    const table = screen.getByRole("table", { name: new RegExp(en.recoveryCompare) });
    expect(within(table).getAllByRole("columnheader").map((h) => h.textContent)).toEqual([en.checkpoint, "cand-01", "cand-02"]);
    expect(within(table).getAllByRole("rowheader").map((h) => h.textContent)).toEqual([t("en", "afterSteps", { n: 1 }), t("en", "afterSteps", { n: 2 })]);
    expect(within(table).getByText("observed in lab")).toBeTruthy();
    const cell = (cand: string, n: number) => table.querySelector(`td[data-candidate="${cand}"][data-checkpoint="${n}"]`) as HTMLElement;
    expect(within(cell("cand-01", 1)).getByText("ROLLBACK_TESTED").dataset.tone).toBe("pass");
    expect(within(cell("cand-01", 2)).getByText("UNKNOWN").dataset.tone).toBe("unknown");
    expect(within(cell("cand-02", 1)).getByText(en.notTested).dataset.tone).toBe("unknown");
    const loss = cell("cand-02", 2);
    expect(within(loss).getByText("RESTORE_TESTED_WITH_DECLARED_LOSS").dataset.tone).toBe("unknown");
    expect(loss.textContent).toContain("orders written after backup");
    expect(table.querySelectorAll('[data-tone="pass"]')).toHaveLength(1);
  });

  it("starts recovery trials for the chosen candidate and checkpoints with the keyboard", async () => {
    const calls = installFakeApi({
      "POST /projects/demo/campaigns/cmp-1/candidates/cand-02/recovery-trials": () => ({ status: 201, body: { id: "cmp-t1", state: "QUEUED", verdict: "PENDING" } }),
    });
    const user = userEvent.setup();
    render(wrap(<RecoveryLab project="demo" campaign="cmp-1" candidates={recCandidates} />));
    const select = await tabTo(user, named("combobox", en.candidate));
    await user.selectOptions(select, "cand-02");
    expect(document.activeElement).toBe(select);
    await tabTo(user, named("checkbox", t("en", "afterSteps", { n: 2 })));
    await user.keyboard(" ");
    await tabTo(user, named("button", en.startTrials));
    await user.keyboard("{Enter}");
    const link = await screen.findByRole("link", { name: "cmp-t1" });
    expect(link.getAttribute("href")).toBe("/projects/demo/campaigns/cmp-t1");
    const post = calls.find((c) => c.method === "POST")!;
    expect(post.path).toBe("/projects/demo/campaigns/cmp-1/candidates/cand-02/recovery-trials");
    expect(post.body).toEqual({ checkpoints: [2] });
    expect(post.headers["idempotency-key"]).toMatch(/^web-/);
  });

  it("labels a recovery-trials campaign RECOVERY_TRIALS_ONLY and never pass-toned, even with a stored passing gate", async () => {
    const trial = { parent: "cmp-1", candidate: "cand-01", checkpoints: [1] };
    installFakeApi({
      "GET /projects/demo/campaigns/cmp-t1": { id: "cmp-t1", project: "demo", release: "rel-1", state: "COMPLETED", verdict: "INCONCLUSIVE", mode: "full", attempt: 1, trial },
      "GET /projects/demo/campaigns/cmp-t1/events": { items: [] },
      "GET /projects/demo/campaigns/cmp-t1/results": {
        verdict: "INCONCLUSIVE", selectedCandidate: null, negativeControl: "NOT_RUN", trial, digests: {},
        // A tampered or legacy gate must not turn into a pass in the UI.
        gate: { passed: true, exitCode: 0, mode: "enforce", outcome: "TESTED_PASS", reason: "" },
        candidates: [{ id: "cand-01", origin: "model", actions: ["migrate:expand"], modelVerdict: "MODEL_PASS", labVerdict: "", recovery: [{ afterSteps: 1, verdict: "ROLLBACK_TESTED", trials: [] }] }],
        coverage: { statement: "Tested at checkpoint 1 only." },
      },
    });
    render(wrap(<CampaignView project="demo" campaign="cmp-t1" />));
    const lab = await screen.findByRole("heading", { name: en.recoveryLab });
    const gateDd = screen.getByText(en.gate).nextElementSibling as HTMLElement;
    expect(within(gateDd).getByText("RECOVERY_TRIALS_ONLY").dataset.tone).toBe("unknown");
    expect(gateDd.textContent).not.toContain("TESTED_PASS");
    expect(gateDd.textContent).not.toContain(en.passed);
    const section = lab.closest("section")!;
    expect(within(section).getByText("RECOVERY_TRIALS_ONLY").dataset.tone).toBe("unknown");
    expect(within(section).getByText(new RegExp(en.trialsOnly.slice(0, 30))).textContent).toContain("cand-01");
    // No new trials are offered from a trials campaign.
    expect(within(section).queryByRole("button", { name: en.startTrials })).toBeNull();
  });
});

const zip = () => new File([new Uint8Array([0x50, 0x4b, 3, 4])], "bundle.zip", { type: "application/zip" });

describe("Bundle inspect and replay upload (RL-FR-26, RL-FR-27)", () => {
  it("inspects an uploaded bundle and shows an untrusted signed verdict without a pass tone", async () => {
    const calls = installFakeApi({
      "POST /projects/demo/bundles:inspect": {
        valid: true, signatureValid: true, trusted: false, expired: false, keyId: "k-ext", digest: "sha256:abc",
        manifest: { bundleId: "bdl_9", campaignId: "cmp-x", candidateId: "cand-01", verdict: "TESTED_PASS" },
        problems: ["signing key k-ext is not trusted"],
      },
    });
    const user = userEvent.setup();
    render(wrap(<Bundles project="demo" />));
    const input = await tabTo(user, named("file", en.bundleFile));
    await user.upload(input, zip());
    await tabTo(user, named("button", en.inspect));
    await user.keyboard("{Enter}");
    const report = await screen.findByRole("table", { name: en.inspectReport });
    const row = (label: string) => within(report).getByRole("rowheader", { name: label }).closest("tr")!;
    expect(row(en.trusted).textContent).toContain(en.no);
    expect(row(en.valid).textContent).toContain(en.yes);
    expect(within(row(en.signedVerdict)).getByText("TESTED_PASS").dataset.tone).toBe("unknown");
    expect(screen.getByText("signing key k-ext is not trusted")).toBeTruthy();
    const post = calls.find((c) => c.method === "POST")!;
    expect(post.path).toBe("/projects/demo/bundles:inspect");
    expect(post.headers["content-type"]).toBe("application/zip");
    expect(post.body).toBeInstanceOf(File);
  });

  it("starts a replay from an uploaded bundle and links the new campaign", async () => {
    const calls = installFakeApi({ "POST /projects/demo/bundles:replay": () => ({ status: 201, body: { id: "cmp-r1", state: "QUEUED", verdict: "PENDING" } }) });
    const user = userEvent.setup();
    render(wrap(<Bundles project="demo" />));
    await user.upload(screen.getByLabelText(en.bundleFile), zip());
    await tabTo(user, named("button", en.replay));
    await user.keyboard("{Enter}");
    expect((await screen.findByRole("link", { name: "cmp-r1" })).getAttribute("href")).toBe("/projects/demo/campaigns/cmp-r1");
    expect(calls.map((c) => `${c.method} ${c.path}`)).toEqual(["POST /projects/demo/bundles:replay"]);
  });

  it("shows the report of a bundle refused for replay and the reason of a revoked bundle", async () => {
    let n = 0;
    installFakeApi({
      "POST /projects/demo/bundles:replay": () => (n++ === 0
        ? { status: 422, body: { code: "INVALID_INPUT", report: { valid: false, signatureValid: false, trusted: false, expired: false, digest: "sha256:d", problems: ["checksum mismatch: result.json"] } } }
        : { status: 409, body: { code: "CONFLICT", detail: "bundle bdl_1 is revoked: verdict changed", fields: { revoked: "verdict changed" } } }),
    });
    const user = userEvent.setup();
    render(wrap(<Bundles project="demo" />));
    await user.upload(screen.getByLabelText(en.bundleFile), zip());
    await user.click(screen.getByRole("button", { name: en.replay }));
    expect(await screen.findByText("checksum mismatch: result.json")).toBeTruthy();
    expect(screen.queryByRole("link")).toBeNull();
    await user.click(screen.getByRole("button", { name: en.replay }));
    expect((await screen.findByRole("alert")).textContent).toBe(`${en.bundleRevoked}: verdict changed`);
  });

  it("asks for a file before uploading anything", async () => {
    const calls = installFakeApi({});
    const user = userEvent.setup();
    render(wrap(<Bundles project="demo" />));
    await user.click(screen.getByRole("button", { name: en.inspect }));
    expect((await screen.findByRole("alert")).textContent).toBe(en.chooseFile);
    expect(calls).toHaveLength(0);
  });
});

const planCandidates: PlanCandidate[] = [
  {
    id: "cand-01",
    steps: [
      { index: 0, action: "migrate:expand_orders", guards: [] },
      { index: 1, action: "deploy:api@v2", guards: [{ kind: "featurePresent", feature: "orders.contact_email", reason: "v2 reads contact_email" }] },
      { index: 2, action: "migrate:drop_email", guards: [{ kind: "versionDrained", service: "api", version: "v1", reason: "v1 reads email" }] },
    ],
  },
  {
    id: "cand-02",
    steps: [
      { index: 0, action: "deploy:api@v2", guards: [{ kind: "featurePresent", feature: "orders.contact_email", reason: "v2 reads contact_email" }] },
      { index: 1, action: "drain:worker", guards: [{ kind: "channelClean", channel: "jobs", allowed: ["v2"], reason: "worker v1 cannot read v2 jobs" }] },
    ],
  },
];

describe("Service dependency graph (RL-FR-31)", () => {
  it("derives dependencies from step guards and merges candidates", () => {
    const g = dependencyGraph(planCandidates);
    expect(g.edges).toEqual([
      { from: "migration:drop_email", to: "service:api", relation: "versionDrained (v1)", reason: "v1 reads email", candidates: ["cand-01"] },
      { from: "service:api", to: "feature:orders.contact_email", relation: "featurePresent", reason: "v2 reads contact_email", candidates: ["cand-01", "cand-02"] },
      { from: "service:worker", to: "channel:jobs", relation: "channelClean [v2]", reason: "worker v1 cannot read v2 jobs", candidates: ["cand-02"] },
    ]);
    expect(g.nodes.map((n) => n.id)).toContain("migration:expand_orders");
  });

  it("renders components and dependencies as captioned tables with row headers, labelled model-only", () => {
    render(wrap(<ServiceGraph candidates={planCandidates} />));
    const section = screen.getByRole("heading", { name: new RegExp(en.serviceGraph) }).closest("section")!;
    expect(within(section).getByText("model only")).toBeTruthy();
    expect(within(section).queryByText("observed in lab")).toBeNull();
    const comps = screen.getByRole("table", { name: en.components });
    const api = within(comps).getByRole("rowheader", { name: "service:api" }).closest("tr")!;
    expect(api.textContent).toContain("feature:orders.contact_email");
    expect(api.textContent).toContain("migration:drop_email");
    const deps = screen.getByRole("table", { name: en.dependencies });
    expect(within(deps).getAllByRole("rowheader").map((h) => h.textContent)).toEqual(["migration:drop_email", "service:api", "service:worker"]);
    expect(within(deps).getByText("cand-01, cand-02")).toBeTruthy();
  });

  it("says so when no step has guards", () => {
    render(wrap(<ServiceGraph candidates={[{ id: "c", steps: [{ index: 0, action: "deploy:api", guards: [] }] }]} />, "ru"));
    expect(screen.getByText(ru.noDependencies)).toBeTruthy();
    expect(screen.queryByRole("table")).toBeNull();
  });

  it("is shown next to the planner state graph in the campaign view", async () => {
    installFakeApi({
      "GET /projects/demo/campaigns/cmp-1": { id: "cmp-1", project: "demo", release: "rel-1", state: "PLANNING", verdict: "PENDING", mode: "model", attempt: 1 },
      "GET /projects/demo/campaigns/cmp-1/events": { items: [] },
      "GET /projects/demo/campaigns/cmp-1/graph": {
        verdict: "MODEL_CANDIDATES", candidates: planCandidates,
        stats: { statesExplored: 1, edges: 0, unsafeStates: 0, unknownStates: 0 }, stateGraph: null,
      },
    });
    const user = userEvent.setup();
    render(wrap(<CampaignView project="demo" campaign="cmp-1" />));
    await tabTo(user, named("button", en.showGraph));
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("table", { name: en.dependencies })).toBeTruthy();
    expect(screen.getByText(en.graphNone)).toBeTruthy();
  });
});

describe("Settings: tokens, policies, integrations, retention (RL-FR-01, RL-FR-31, RL-FR-34)", () => {
  it("lists service and user tokens without values and revokes only after confirmation", async () => {
    const calls = installFakeApi({
      "GET /projects/demo/tokens": { items: [
        { id: "prn_s1", kind: "service", subject: "service:ci", name: "ci", project: "demo", scopes: ["read", "start"], revoked: false, createdAt: "2026-12-01T00:00:00Z" },
        { id: "prn_s2", kind: "service", subject: "service:old", name: "old", project: "demo", revoked: true, createdAt: "2026-11-01T00:00:00Z" },
      ] },
      "GET /tokens": { items: [{ id: "prn_u1", kind: "user", subject: "user:alice", name: "alice-cli", revoked: false, createdAt: "2026-12-01T00:00:00Z" }] },
      "DELETE /projects/demo/tokens/prn_s1": () => ({ status: 204 }),
      "DELETE /tokens/prn_u1": () => ({ status: 204 }),
    });
    const confirm = vi.fn().mockReturnValueOnce(false).mockReturnValue(true);
    vi.stubGlobal("confirm", confirm);
    const user = userEvent.setup();
    render(wrap(<Tokens project="demo" />));
    const svc = await screen.findByRole("table", { name: en.serviceTokens });
    await screen.findByRole("table", { name: en.userTokens });
    expect(within(svc).getAllByRole("rowheader")).toHaveLength(2);
    expect(within(svc).getByRole("rowheader", { name: /old/ }).closest("tr")!.textContent).toContain(en.revoked);
    expect(within(svc).queryByRole("button", { name: `${en.revoke} old` })).toBeNull();
    expect(document.body.textContent).not.toMatch(/rlt_/);
    await tabTo(user, named("button", `${en.revoke} ci`));
    await user.keyboard("{Enter}");
    expect(confirm).toHaveBeenCalledWith(t("en", "confirmRevoke", { s: "ci" }));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    await user.keyboard("{Enter}");
    await tabTo(user, named("button", `${en.revoke} alice-cli`));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual(["/projects/demo/tokens/prn_s1", "/tokens/prn_u1"]));
  });

  it("lists policies read-only with gate mode and evidence retention", async () => {
    installFakeApi({
      "GET /projects/demo/policies": { items: [
        { id: "default", source: "registry", path: "policies/default.yaml", digest: "sha256:p1", policy: { gate: { mode: "enforce" }, retention: { evidenceDays: 14 } } },
        { id: "builtin", source: "builtin", policy: { gate: { mode: "advisory" } } },
      ] },
    });
    render(wrap(<Policies project="demo" />));
    const table = await screen.findByRole("table", { name: en.policies });
    const row = within(table).getByRole("rowheader", { name: "default" }).closest("tr")!;
    expect(row.textContent).toContain("enforce");
    expect(row.textContent).toContain("14");
    expect(row.textContent).toContain("policies/default.yaml");
    expect(within(table).queryByRole("button")).toBeNull();
  });

  it("registers a webhook integration with only an env var name for the secret", async () => {
    const calls = installFakeApi({ "POST /projects/demo/integrations": () => ({ status: 201, body: { id: "int-1" } }) });
    const user = userEvent.setup();
    render(wrap(<Integrations project="demo" />));
    const secret = await tabTo(user, named("textbox", en.secretEnv));
    await user.type(secret, "GH");
    await tabTo(user, named("textbox", en.repo));
    await user.keyboard("acme/shop");
    await tabTo(user, named("button", en.register));
    await user.keyboard("{Enter}");
    expect((await screen.findByRole("status")).textContent).toBe(en.integrationCreated);
    expect(calls[0]!.body).toEqual({ provider: "github", secretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_GH", spec: "release.yaml", mode: "full", repo: "acme/shop" });
  });

  it("places a legal hold with a reason and deletes artifacts only after confirmation", async () => {
    let held = false;
    const calls = installFakeApi({
      "GET /projects/demo/campaigns": () => ({ body: { items: [
        { id: "cmp-1", state: "COMPLETED", verdict: "INCONCLUSIVE", retainUntil: "2027-01-18T00:00:00Z", legalHold: held ? { by: "user:alice", reason: "audit 42", at: "2026-12-19T00:00:00Z" } : null },
      ] } }),
      "PUT /projects/demo/campaigns/cmp-1/legal-hold": (c: Call) => { held = (c.body as { hold: boolean }).hold; return { body: { id: "cmp-1" } }; },
      "POST /projects/demo/campaigns/cmp-1/artifacts:delete": { id: "cmp-1" },
    });
    const confirm = vi.fn().mockReturnValueOnce(false).mockReturnValue(true);
    vi.stubGlobal("confirm", confirm);
    const user = userEvent.setup();
    render(wrap(<Retention project="demo" />));
    const table = await screen.findByRole("table", { name: en.retention });
    expect(within(table).getByText("INCONCLUSIVE").dataset.tone).toBe("unknown");
    const reason = await tabTo(user, named("textbox", en.reason));
    await user.type(reason, "audit 42");
    await tabTo(user, named("button", en.placeHold));
    await user.keyboard("{Enter}");
    await screen.findByRole("button", { name: en.releaseHold });
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ hold: true, reason: "audit 42" });
    expect(within(table).getByRole("rowheader", { name: "cmp-1" }).closest("tr")!.textContent).toContain("audit 42");
    // Deletion is disabled while the hold is in place.
    expect((screen.getByRole("button", { name: en.deleteArtifacts }) as HTMLButtonElement).disabled).toBe(true);
    await user.type(screen.getByLabelText(en.reason), "release hold");
    await user.click(screen.getByRole("button", { name: en.releaseHold }));
    await screen.findByRole("button", { name: en.placeHold });
    await user.type(screen.getByLabelText(en.reason), "gdpr request");
    await user.click(screen.getByRole("button", { name: en.deleteArtifacts }));
    expect(confirm).toHaveBeenCalledWith(t("en", "confirmDeleteArtifacts", { s: "cmp-1" }));
    expect(calls.some((c) => c.path.endsWith("artifacts:delete"))).toBe(false);
    await user.click(screen.getByRole("button", { name: en.deleteArtifacts }));
    await waitFor(() => expect(calls.find((c) => c.path.endsWith("artifacts:delete"))?.body).toEqual({ reason: "gdpr request" }));
  });
});

describe("Ops queue and worker view (RL-FR-31, RL-FR-34)", () => {
  const now = () => Date.parse("2026-12-19T12:00:00Z");
  it("groups campaigns by state with the lease holder and marks an expired lease", async () => {
    installFakeApi({
      "GET /worker-pools": { items: [{ id: "local", runtime: "docker", available: false }] },
      "GET /projects/demo/campaigns": { items: [
        { id: "cmp-q", release: "r", state: "QUEUED", verdict: "PENDING", mode: "full", attempt: 1 },
        { id: "cmp-r", release: "r", state: "REHEARSING", verdict: "PENDING", mode: "full", attempt: 2, crashes: 1, lease: { worker: "w-1", until: "2026-12-19T11:00:00Z" } },
        { id: "cmp-w", release: "r", state: "WAITING_APPROVAL", verdict: "PENDING", mode: "full", attempt: 1 },
        { id: "cmp-d", release: "r", state: "COMPLETED", verdict: "NO_TESTED_PLAN", mode: "full", attempt: 1 },
      ] },
    });
    render(wrap(<Ops project="demo" now={now} />));
    const pools = await screen.findByRole("table", { name: en.workerPools });
    expect(within(pools).getByRole("rowheader", { name: "local" }).closest("tr")!.textContent).toContain(en.unavailable);
    const running = await screen.findByRole("table", { name: `${en.groupRunning} (1)` });
    const row = within(running).getByRole("rowheader", { name: "cmp-r" }).closest("tr")!;
    expect(row.textContent).toContain("w-1");
    expect(row.textContent).toContain(en.leaseExpired);
    expect(screen.getByRole("table", { name: `${en.groupQueued} (1)` }).textContent).toContain(en.noLease);
    expect(screen.getByRole("table", { name: `${en.groupWaiting} (1)` })).toBeTruthy();
    const done = screen.getByRole("table", { name: `${en.groupFinished} (1)` });
    expect(within(done).getByText("NO_TESTED_PLAN").dataset.tone).toBe("unknown");
  });

  it("filters by state with the API state parameter, using the keyboard", async () => {
    const calls = installFakeApi({
      "GET /worker-pools": { items: [] },
      "GET /projects/demo/campaigns": { items: [] },
      "GET /projects/demo/campaigns?state=QUEUED": { items: [{ id: "cmp-q", release: "r", state: "QUEUED", verdict: "PENDING", mode: "full", attempt: 1 }] },
    });
    const user = userEvent.setup();
    render(wrap(<Ops project="demo" now={now} />));
    await screen.findByText(en.noCampaigns);
    const select = await tabTo(user, named("combobox", en.filterState));
    await user.selectOptions(select, "QUEUED");
    await tabTo(user, named("button", en.apply));
    await user.keyboard("{Enter}");
    await screen.findByRole("table", { name: `${en.groupQueued} (1)` });
    expect(calls.map((c) => c.path)).toContain("/projects/demo/campaigns?state=QUEUED");
  });
});
