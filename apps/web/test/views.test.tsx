// RL-FR-31, RL-T-27, RL-NFR-18: release builder, state graph, roles, audit and evidence views are
// usable with the keyboard alone, in English and Russian, and keep observed / modeled /
// hypothesized evidence visibly distinct.
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { Suspense, useState } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { AuditLog } from "@/components/AuditLog";
import ProjectPage from "@/app/projects/[project]/page";
import { CampaignView } from "@/components/CampaignView";
import { EvidenceView } from "@/components/EvidenceView";
import { I18nProvider } from "@/components/I18n";
import { Members } from "@/components/Members";
import { Provenance } from "@/components/Provenance";
import { ReleaseBuilder } from "@/components/ReleaseBuilder";
import { StateGraph, type PlanGraph } from "@/components/StateGraph";
import { en, ru, t } from "@/lib/i18n";
import { installFakeApi } from "./fakeApi";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
});

const D = (c: string) => `sha256:${c.repeat(64)}`;

/** Presses Tab (at most `max` times) until the focused element matches; fails if it never does. */
async function tabTo(user: UserEvent, match: (el: Element) => boolean, max = 60): Promise<HTMLElement> {
  for (let i = 0; i < max; i++) {
    await user.tab();
    const el = document.activeElement;
    if (el && el !== document.body && match(el)) return el as HTMLElement;
  }
  throw new Error("element not reachable with the Tab key");
}
const named = (role: string, name: RegExp | string) => (el: Element) => {
  const r = el.getAttribute("role") ?? ({ BUTTON: "button", A: "link", SELECT: "combobox", INPUT: "textbox" } as Record<string, string>)[el.tagName];
  if (r !== role) return false;
  const text = el.getAttribute("aria-label") ?? el.textContent ?? "";
  return typeof name === "string" ? text.includes(name) : name.test(text);
};

const graph: PlanGraph = {
  verdict: "MODEL_CANDIDATES",
  stats: { statesExplored: 3, edges: 2, unsafeStates: 1, unknownStates: 0, goalStates: 1, truncated: false },
  proofScope: { exhaustiveWithinBounds: true, statement: "Exhaustive within 10000 states." },
  counterexamples: [{ id: "cx-1", actions: ["migrate:m3"], violation: { invariant: "no-server-errors-v1", detail: "old api reads dropped column" } }],
  stateGraph: {
    nodes: [
      { id: 0, hash: "h0", status: "safe", goal: false },
      { id: 1, hash: "h1", status: "unsafe", goal: false },
      { id: 2, hash: "h2", status: "safe", goal: true },
    ],
    edges: [
      { from: 0, to: 1, action: "migrate:m3" },
      { from: 0, to: 2, action: "deploy:api" },
    ],
    truncatedForExport: false,
  },
};

function flowRoutes() {
  return {
    "POST /projects/demo/releases": () => ({ status: 201, body: { id: "rel-1", specFile: "release.yaml", resolved: { digest: D("a") }, createdAt: "2026-12-08T00:00:00Z" } }),
    "POST /projects/demo/releases/rel-1/validate": {
      release: "rel-1", digest: D("a"), ready: false, drift: [],
      missing: [{ kind: "contract", ref: "billing-api", need: "consumer contract for billing" }],
      excluded: [{ kind: "queue", ref: "audit-q", need: "consumer inventory" }],
      approvables: [
        { resource: "recipe:migration-01", class: "recipes", digest: D("b"), approved: false },
        { resource: "release:release.yaml", class: "releaseSpec", digest: D("c"), approved: true },
      ],
    },
    "POST /projects/demo/releases/rel-1/campaigns": () => ({ status: 202, body: { id: "cmp-1", release: "rel-1", state: "QUEUED", verdict: "PENDING", mode: "full" } }),
    "GET /projects/demo/campaigns/cmp-1": {
      id: "cmp-1", project: "demo", release: "rel-1", state: "COMPLETED", verdict: "TESTED_PASS", mode: "full", attempt: 1, bundleId: "bnd-1",
    },
    "GET /projects/demo/campaigns/cmp-1/events": { items: [] },
    "GET /projects/demo/campaigns/cmp-1/results": {
      verdict: "TESTED_PASS", selectedCandidate: "cand-01", negativeControl: "DETECTED",
      gate: { passed: true, exitCode: 0, mode: "enforce", outcome: "TESTED_PASS", reason: "" },
      digests: { result: D("d") },
      coverage: { model: "bounded", proofScope: { statement: "Exhaustive within 10000 states." }, excluded: [{ kind: "queue", ref: "audit-q", need: "consumer inventory" }] },
      candidates: [
        { id: "cand-01", origin: "model", actions: ["deploy:api"], modelVerdict: "MODEL_PASS", labVerdict: "TESTED_PASS", recovery: [{ afterSteps: 1, verdict: "ROLLBACK_TESTED" }] },
        { id: "pr-author", origin: "supplied", actions: ["migrate:m3"], modelVerdict: "MODEL_UNSAFE", labVerdict: "" },
      ],
    },
    "GET /projects/demo/campaigns/cmp-1/candidates/cand-01/evidence": {
      id: "cand-01",
      runs: [{ purpose: "primary", lab: "lab-7", status: "PASS", traceRef: D("e"), actions: 1 }],
      counterexample: null,
    },
    [`GET /projects/demo/campaigns/cmp-1/evidence/${encodeURIComponent(D("e"))}`]: { events: [{ seq: 1, kind: "step", action: "deploy:api" }] },
    "GET /projects/demo/campaigns/cmp-1/graph": graph,
  };
}

function Flow() {
  const [campaign, setCampaign] = useState<string | null>(null);
  return campaign ? <CampaignView project="demo" campaign={campaign} /> : <ReleaseBuilder project="demo" onStarted={setCampaign} />;
}

describe("keyboard flow: builder -> matrix -> evidence -> export (RL-T-27)", () => {
  it("creates a release, reviews inputs, starts a rehearsal and reaches evidence and export with the keyboard only", async () => {
    const calls = installFakeApi(flowRoutes());
    const user = userEvent.setup();
    render(<I18nProvider lang="en"><Flow /></I18nProvider>);

    // Builder: the spec input is the first tab stop; Enter submits.
    const spec = await tabTo(user, (el) => el.tagName === "INPUT");
    expect(spec.getAttribute("name")).toBe("specFile");
    await user.clear(spec);
    await user.keyboard("release.yaml{Enter}");
    const review = await screen.findByRole("region", { name: /Release rel-1/ });
    expect(calls.find((c) => c.method === "POST" && c.path === "/projects/demo/releases")?.body).toEqual({ specFile: "release.yaml" });

    // Missing inputs and approvables are shown before anything starts.
    expect(within(review).getByText(/billing-api/)).toBeTruthy();
    const ap = within(review).getByRole("table", { name: en.approvables });
    expect(within(ap).getAllByRole("rowheader").map((h) => h.textContent)).toEqual(["recipe:migration-01", "release:release.yaml"]);
    expect(within(ap).getByText(en.approvalPending)).toBeTruthy();
    expect(within(ap).getByText(en.approvalDone)).toBeTruthy();
    expect(within(review).getByText(/audit-q/).closest("li")!.querySelector("[data-provenance]")!.getAttribute("data-provenance")).toBe("hypothesized");

    // Start the rehearsal with Enter on the focused button.
    await tabTo(user, named("button", en.startRehearsal));
    await user.keyboard("{Enter}");
    const start = await waitFor(() => {
      const c = calls.find((x) => x.path === "/projects/demo/releases/rel-1/campaigns");
      if (!c) throw new Error("not started");
      return c;
    });
    expect(start.body).toEqual({ mode: "full" });
    expect(start.headers["idempotency-key"]).toMatch(/^web-/);

    // Matrix is a focusable, labelled region.
    await screen.findByRole("table", { name: en.matrix });
    const matrix = await tabTo(user, named("region", en.matrix));
    expect(matrix.getAttribute("tabindex")).toBe("0");

    // Evidence: choose the candidate, load its runs, open the trace.
    await tabTo(user, named("button", en.showEvidence));
    await user.keyboard("{Enter}");
    const runs = await screen.findByRole("table", { name: en.runs });
    expect(within(runs).getByText("primary")).toBeTruthy();
    expect(within(runs).getByText(en.observed)).toBeTruthy();
    await tabTo(user, named("button", en.viewTrace));
    await user.keyboard("{Enter}");
    const trace = await screen.findByRole("region", { name: new RegExp(en.trace) });
    expect(trace.textContent).toContain("deploy:api");

    // Export: both the signed bundle and the result document are reachable links.
    const bundle = await tabTo(user, named("link", en.download));
    expect(bundle.getAttribute("href")).toBe("/api/rl/projects/demo/bundles/bnd-1/download");
    const result = await tabTo(user, named("link", en.exportResult));
    expect(result.getAttribute("href")).toBe("/api/rl/projects/demo/campaigns/cmp-1/results");

    // State graph is loaded on demand from the keyboard as well.
    await tabTo(user, named("button", en.showGraph));
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("table", { name: en.graphStates })).toBeTruthy();
  });
});

describe("provenance labels (RL-FR-31)", () => {
  it("observed, modeled and hypothesized labels are distinct in English and Russian", () => {
    for (const d of [en, ru]) {
      const labels = [d.observed, d.modeled, d.hypothesized];
      expect(new Set(labels).size).toBe(3);
      for (const l of labels) expect(l.length).toBeGreaterThan(0);
    }
    for (const lang of ["en", "ru"] as const) {
      const { container, unmount } = render(
        <I18nProvider lang={lang}>
          <Provenance kind="observed" />
          <Provenance kind="modeled" />
          <Provenance kind="hypothesized" />
        </I18nProvider>,
      );
      const tags = [...container.querySelectorAll("[data-provenance]")];
      expect(tags.map((e) => e.getAttribute("data-provenance"))).toEqual(["observed", "modeled", "hypothesized"]);
      expect(new Set(tags.map((e) => e.textContent)).size).toBe(3);
      expect(new Set(tags.map((e) => e.className)).size).toBe(3);
      expect(tags.map((e) => e.textContent)).toEqual([t(lang, "observed"), t(lang, "modeled"), t(lang, "hypothesized")]);
      unmount();
    }
  });

  it("the state graph is labelled model-only and never observed", () => {
    render(<I18nProvider lang="en"><StateGraph graph={graph} /></I18nProvider>);
    const kinds = [...document.querySelectorAll("[data-provenance]")].map((e) => e.getAttribute("data-provenance"));
    expect(kinds.length).toBeGreaterThan(0);
    expect(new Set(kinds)).toEqual(new Set(["modeled"]));
  });
});

describe("StateGraph (RL-FR-31)", () => {
  it("renders the graph as captioned tables with row headers and never calls a state safe", () => {
    render(<I18nProvider lang="ru"><StateGraph graph={graph} /></I18nProvider>);
    const states = screen.getByRole("table", { name: ru.graphStates });
    expect(within(states).getAllByRole("rowheader")).toHaveLength(3);
    expect(within(states).getByText(ru.graphUnsafe)).toBeTruthy();
    expect(within(states).getAllByText(ru.graphOk)).toHaveLength(2);
    const edges = screen.getByRole("table", { name: ru.graphEdges });
    expect(within(edges).getByText("migrate:m3")).toBeTruthy();
    expect(screen.getByText(/no-server-errors-v1/)).toBeTruthy();
    expect(document.body.textContent!.toLowerCase()).not.toMatch(/\bsafe\b/);
  });

  it("says so when the plan has no exported graph and marks truncation", () => {
    const { unmount } = render(<I18nProvider lang="en"><StateGraph graph={{ ...graph, stateGraph: undefined }} /></I18nProvider>);
    expect(screen.getByText(en.graphNone)).toBeTruthy();
    unmount();
    render(<I18nProvider lang="en"><StateGraph graph={{ ...graph, stats: { ...graph.stats, statesExplored: 900 }, stateGraph: { ...graph.stateGraph!, truncatedForExport: true } }} /></I18nProvider>);
    expect(screen.getByText(t("en", "graphTruncated", { n: 3, total: 900 }))).toBeTruthy();
  });
});

describe("Members (RL-FR-31)", () => {
  it("lists members and sets a role with the keyboard", async () => {
    const calls = installFakeApi({
      "GET /projects/demo/members": { items: [{ project: "demo", subject: "user:alice", role: "owner", addedBy: "bootstrap", addedAt: "2026-12-01T00:00:00Z" }], nextCursor: "" },
      "PUT /projects/demo/members/user%3Abob": { subject: "user:bob", role: "reviewer" },
    });
    const user = userEvent.setup();
    render(<I18nProvider lang="en"><Members project="demo" /></I18nProvider>);
    const table = await screen.findByRole("table", { name: en.members });
    expect(within(table).getByRole("rowheader").textContent).toBe("user:alice");
    const subject = await tabTo(user, (el) => el.getAttribute("name") === "subject");
    await user.type(subject, "user:bob");
    const role = await tabTo(user, (el) => el.tagName === "SELECT");
    role.focus();
    await user.selectOptions(role, "reviewer");
    await tabTo(user, named("button", en.setRole));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(calls.some((c) => c.method === "PUT")).toBe(true));
    expect(calls.find((c) => c.method === "PUT")!.body).toEqual({ role: "reviewer" });
  });
});

describe("Members removal (RL-FR-31)", () => {
  it("asks for confirmation and only sends DELETE when confirmed", async () => {
    const calls = installFakeApi({
      "GET /projects/demo/members": { items: [{ project: "demo", subject: "user:a+b@example.com", role: "developer" }], nextCursor: "" },
      "DELETE /projects/demo/members/user%3Aa%2Bb%40example.com": () => ({ status: 204 }),
    });
    const confirm = vi.fn().mockReturnValueOnce(false).mockReturnValueOnce(true);
    vi.stubGlobal("confirm", confirm);
    const user = userEvent.setup();
    render(<I18nProvider lang="en"><Members project="demo" /></I18nProvider>);
    await screen.findByRole("table", { name: en.members });
    await tabTo(user, named("button", `${en.remove} user:a+b@example.com`));
    await user.keyboard("{Enter}");
    expect(confirm).toHaveBeenCalledWith(t("en", "confirmRemove", { s: "user:a+b@example.com" }));
    expect(calls.some((c) => c.method === "DELETE")).toBe(false);
    await user.keyboard("{Enter}");
    await waitFor(() => expect(calls.filter((c) => c.method === "DELETE").map((c) => c.path)).toEqual(["/projects/demo/members/user%3Aa%2Bb%40example.com"]));
  });

  it("the role select is reached with Tab and keeps focus while the role changes", async () => {
    // Native <select> option navigation (arrow keys) is provided by the browser and is not
    // emulated by jsdom/user-event; the test drives focus with Tab only and changes the value
    // on the focused control without any programmatic focus() call.
    const calls = installFakeApi({
      "GET /projects/demo/members": { items: [], nextCursor: "" },
      "PUT /projects/demo/members/user%3Abob": { subject: "user:bob", role: "operator" },
    });
    const user = userEvent.setup();
    render(<I18nProvider lang="en"><Members project="demo" /></I18nProvider>);
    await screen.findByText(en.noMembers);
    await user.type(await tabTo(user, (el) => el.getAttribute("name") === "subject"), "user:bob");
    const role = await tabTo(user, (el) => el.tagName === "SELECT");
    await user.selectOptions(role, "operator");
    expect(document.activeElement).toBe(role);
    await tabTo(user, named("button", en.setRole));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(calls.find((c) => c.method === "PUT")?.body).toEqual({ role: "operator" }));
  });
});

describe("EvidenceView candidate choice (RL-FR-31, RL-T-27)", () => {
  it("loads the evidence of the candidate chosen on the focused select, not the default", async () => {
    const calls = installFakeApi({
      "GET /projects/demo/campaigns/cmp-1/candidates/pr-author/evidence": {
        id: "pr-author", runs: [{ purpose: "replay", lab: "lab-9", status: "FAIL", traceRef: D("f"), actions: 1 }], counterexample: null,
      },
    });
    const user = userEvent.setup();
    render(<I18nProvider lang="en"><EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01", "pr-author"]} selected="cand-01" /></I18nProvider>);
    const sel = await tabTo(user, (el) => el.tagName === "SELECT");
    await user.selectOptions(sel, "pr-author");
    await tabTo(user, named("button", en.showEvidence));
    await user.keyboard("{Enter}");
    const runs = await screen.findByRole("table", { name: en.runs });
    expect(within(runs).getByText("replay")).toBeTruthy();
    expect(calls.map((c) => c.path)).toEqual(["/projects/demo/campaigns/cmp-1/candidates/pr-author/evidence"]);
  });
});

describe("Project page review button (RL-FR-31)", () => {
  it("re-runs validation every time Review is pressed, even for the same release", async () => {
    const rel = (id: string) => ({ id, specFile: `${id}.yaml`, resolved: { digest: D("a") }, createdAt: "2026-12-08T00:00:00Z" });
    const val = (id: string) => ({ release: id, digest: D("a"), ready: true, drift: [], missing: [], excluded: [], approvables: [] });
    const calls = installFakeApi({
      "GET /projects/demo/releases": { items: [rel("rel-1")] },
      "GET /projects/demo/campaigns": { items: [] },
      "POST /projects/demo/releases": () => ({ status: 201, body: rel("rel-2") }),
      "POST /projects/demo/releases/rel-1/validate": val("rel-1"),
      "POST /projects/demo/releases/rel-2/validate": val("rel-2"),
    });
    const user = userEvent.setup();
    const params = Promise.resolve({ project: "demo" });
    // `use(params)` suspends on the first render; the awaited act lets the promise settle.
    await act(async () => {
      render(<I18nProvider lang="en"><Suspense fallback={null}><ProjectPage params={params} /></Suspense></I18nProvider>);
    });
    const reviewRel1 = await screen.findByRole("button", { name: `${en.review} rel-1` });
    await user.click(reviewRel1);
    await screen.findByRole("region", { name: /Release rel-1/ });
    // Creating another release replaces the review with rel-2.
    await user.click(screen.getByRole("button", { name: en.create }));
    await screen.findByRole("region", { name: /Release rel-2/ });
    // Pressing Review on rel-1 again must bring rel-1 back.
    await user.click(reviewRel1);
    await screen.findByRole("region", { name: /Release rel-1/ });
    // And pressing it once more re-validates (refreshes drift and approvals).
    await user.click(reviewRel1);
    await waitFor(() => expect(calls.filter((c) => c.path === "/projects/demo/releases/rel-1/validate")).toHaveLength(3));
  });
});

describe("AuditLog (RL-FR-31)", () => {
  it("renders audit events and pages with the cursor", async () => {
    const calls = installFakeApi({
      "GET /projects/demo/audit": { items: [{ actor: "user:alice", action: "release.create", detail: "rel-1", at: "2026-12-08T10:00:00Z" }], nextCursor: "c2" },
      "GET /projects/demo/audit?cursor=c2": { items: [{ actor: "user:bob", action: "approval.create", detail: "recipe:m1", at: "2026-12-08T11:00:00Z" }], nextCursor: "" },
    });
    const user = userEvent.setup();
    render(<I18nProvider lang="ru"><AuditLog project="demo" /></I18nProvider>);
    const table = await screen.findByRole("table", { name: ru.audit });
    expect(within(table).getByText("release.create")).toBeTruthy();
    await tabTo(user, named("button", ru.loadMore));
    await user.keyboard("{Enter}");
    await screen.findByText("approval.create");
    expect(calls.map((c) => c.path)).toContain("/projects/demo/audit?cursor=c2");
    expect(screen.queryByRole("button", { name: ru.loadMore })).toBeNull();
  });
});

function completedCampaign(extra: Record<string, unknown> = {}) {
  const base = flowRoutes() as Record<string, unknown>;
  return {
    "GET /projects/demo/campaigns/cmp-1": base["GET /projects/demo/campaigns/cmp-1"],
    "GET /projects/demo/campaigns/cmp-1/events": { items: [] },
    "GET /projects/demo/campaigns/cmp-1/results": base["GET /projects/demo/campaigns/cmp-1/results"],
    "GET /projects/demo/bundles/bnd-1": { id: "bnd-1" },
    ...extra,
  };
}

describe("CampaignView coverage gaps (RL-FR-10, RL-FR-31, RL-T-09)", () => {
  it("shows UNKNOWN lab components and inventory from coverage.gaps as unknown, not as tested", async () => {
    const results = (flowRoutes() as Record<string, { coverage: Record<string, unknown> }>)["GET /projects/demo/campaigns/cmp-1/results"]!;
    installFakeApi(completedCampaign({
      "GET /projects/demo/campaigns/cmp-1/results": {
        ...results,
        coverage: {
          ...results.coverage,
          untested: ["cron:nightly"],
          gaps: [
            { kind: "unmodeledLabComponent", subject: "sidecar:metrics", detail: "UNKNOWN: lab component sidecar:metrics has no model" },
            { kind: "unmodeledInventory", subject: "queue:audit-q", detail: "UNKNOWN: no consumer inventory" },
            { kind: "modelGap", subject: "db:orders", detail: "lock behaviour approximated" },
          ],
        },
      },
    }));
    render(<I18nProvider lang="en"><CampaignView project="demo" campaign="cmp-1" /></I18nProvider>);
    const cov = await screen.findByRole("region", { name: en.coverage });
    const gaps = await within(cov).findByRole("list", { name: en.coverageGaps });
    const items = within(gaps).getAllByRole("listitem");
    expect(items).toHaveLength(3);
    const lab = items.find((li) => li.textContent!.includes("sidecar:metrics"))!;
    expect(lab.textContent).toContain(en.gapUnmodeledLabComponent);
    expect(lab.textContent).toContain("UNKNOWN: lab component sidecar:metrics has no model");
    expect(lab.querySelector("[data-tone]")!.getAttribute("data-tone")).toBe("unknown");
    const inv = items.find((li) => li.textContent!.includes("queue:audit-q"))!;
    expect(inv.textContent).toContain(en.gapUnmodeledInventory);
    expect(inv.querySelector("[data-tone]")!.getAttribute("data-tone")).toBe("unknown");
    // An unrecognised kind is still shown, with its raw kind.
    expect(items.find((li) => li.textContent!.includes("db:orders"))!.textContent).toContain("modelGap");
    // Untested stays a separate list.
    expect(within(cov).getByText(new RegExp(`${en.untested}: cron:nightly`))).toBeTruthy();
  });

  it("renders no gap list when coverage.gaps is empty or absent", async () => {
    installFakeApi(completedCampaign());
    render(<I18nProvider lang="ru"><CampaignView project="demo" campaign="cmp-1" /></I18nProvider>);
    await screen.findByRole("region", { name: ru.coverage });
    expect(screen.queryByRole("list", { name: ru.coverageGaps })).toBeNull();
  });
});

describe("CampaignView revoked bundle (RL-FR-26, RL-FR-31)", () => {
  it("shows the revocation reason from problem fields and offers no download link", async () => {
    installFakeApi(completedCampaign({
      "GET /projects/demo/bundles/bnd-1": () => ({
        status: 409,
        body: { code: "CONFLICT", detail: "bundle bnd-1 is revoked: signing key rotated", request_id: "r1", fields: { revoked: "signing key rotated" } },
      }),
    }));
    render(<I18nProvider lang="en"><CampaignView project="demo" campaign="cmp-1" /></I18nProvider>);
    const exp = await screen.findByRole("region", { name: en.export });
    const note = await within(exp).findByText(new RegExp(en.bundleRevoked));
    expect(note.textContent).toContain("signing key rotated");
    expect(within(exp).queryByRole("link", { name: en.download })).toBeNull();
    expect(within(exp).getByRole("link", { name: en.exportResult })).toBeTruthy();
  });

  it("keeps the download link when the bundle is not revoked", async () => {
    installFakeApi(completedCampaign());
    render(<I18nProvider lang="en"><CampaignView project="demo" campaign="cmp-1" /></I18nProvider>);
    const exp = await screen.findByRole("region", { name: en.export });
    expect(await within(exp).findByRole("link", { name: en.download })).toBeTruthy();
    expect(within(exp).queryByText(new RegExp(en.bundleRevoked))).toBeNull();
  });
});
