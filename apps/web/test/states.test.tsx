// RL-FR-01, RL-FR-31, RL-FR-34, RL-NFR-17, RL-NFR-18: loading, empty and error states of the
// screens and views, sign-in / sign-out, approvals, the evidence explorer, the service dependency
// graph and the Ops queue. Verdicts UNKNOWN, INCONCLUSIVE and NO_TESTED_PLAN are never pass-toned.
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Suspense } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import Home from "@/app/page";
import Login from "@/app/login/page";
import ProjectPage from "@/app/projects/[project]/page";
import { Approvals } from "@/components/Approvals";
import { EvidenceView } from "@/components/EvidenceView";
import { I18nProvider } from "@/components/I18n";
import { Ops, groupOf } from "@/components/Ops";
import { ReleaseBuilder } from "@/components/ReleaseBuilder";
import { dependencyGraph, ServiceGraph } from "@/components/ServiceGraph";
import { Integrations, Policies, Retention, Tokens } from "@/components/Settings";
import { api, ApiError, uploadZip } from "@/lib/client";
import { en, ru, t } from "@/lib/i18n";
import { installFakeApi } from "./fakeApi";

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});
// jsdom does not implement navigation, so the location is replaced to observe where a view sends the user.
function stubLocation(): { href: string } {
  const loc = { href: "http://localhost:3000/" };
  vi.spyOn(window, "location", "get").mockReturnValue(loc as unknown as Location);
  return loc;
}
const wrap = (ui: React.ReactNode, lang: "en" | "ru" = "en") => <I18nProvider lang={lang}>{ui}</I18nProvider>;
const never = () => new Promise<Response>(() => undefined);

describe("Home (project list)", () => {
  it("shows a busy indicator while loading, then the projects with name or id", async () => {
    let release!: () => void;
    const gate = new Promise<void>((r) => { release = r; });
    vi.stubGlobal("fetch", vi.fn(async () => {
      await gate;
      return new Response(JSON.stringify({ items: [{ id: "demo", name: "Demo shop", registryPath: "r" }, { id: "x y", name: "", registryPath: "r" }] }), { status: 200 });
    }));
    render(wrap(<Home />));
    expect(screen.getByText(en.loading).getAttribute("aria-busy")).toBe("true");
    release();
    const named = await screen.findByRole("link", { name: "Demo shop" });
    expect(named.getAttribute("href")).toBe("/projects/demo");
    expect(screen.getByRole("link", { name: "x y" }).getAttribute("href")).toBe("/projects/x%20y");
    expect(screen.queryByText(en.loading)).toBeNull();
    expect(screen.queryByText(en.noProjects)).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("says there are no projects when the list is empty", async () => {
    installFakeApi({ "GET /projects": { items: [] } });
    render(wrap(<Home />, "ru"));
    expect(await screen.findByText(ru.noProjects)).toBeTruthy();
    expect(screen.queryByText(ru.loading)).toBeNull();
  });

  it("shows the problem code and detail instead of the loading state on an API error", async () => {
    installFakeApi({ "GET /projects": () => ({ status: 403, body: { code: "POLICY_DENIED", detail: "no project access" } }) });
    render(wrap(<Home />));
    expect((await screen.findByRole("alert")).textContent).toBe("POLICY_DENIED: no project access");
    expect(screen.queryByText(en.loading)).toBeNull();
    expect(screen.queryByText(en.noProjects)).toBeNull();
  });

  it("signs out by deleting the session and leaving for the login page", async () => {
    const calls = installFakeApi({ "GET /projects": { items: [] } });
    const raw = vi.mocked(fetch);
    const loc = stubLocation();
    render(wrap(<Home />));
    await screen.findByText(en.noProjects);
    await userEvent.setup().click(screen.getByRole("button", { name: en.signOut }));
    await waitFor(() => expect(raw).toHaveBeenCalledWith("/api/session", { method: "DELETE" }));
    expect(calls.map((c) => c.method)).toEqual(["GET", "DELETE"]);
    await waitFor(() => expect(loc.href).toBe("/login"));
  });
});

describe("Login", () => {
  it("posts the token to the session endpoint and shows no error when it is accepted", async () => {
    const f = vi.fn(async () => new Response('{"ok":true}', { status: 200 }));
    vi.stubGlobal("fetch", f);
    const loc = stubLocation();
    const user = userEvent.setup();
    render(wrap(<Login />));
    const input = screen.getByLabelText(en.tokenLabel) as HTMLInputElement;
    expect(input.type).toBe("password");
    await user.type(input, "rlt_abc");
    await user.click(screen.getByRole("button", { name: en.signIn }));
    await waitFor(() => expect(f).toHaveBeenCalledTimes(1));
    const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit];
    expect(url).toBe("/api/session");
    expect(JSON.parse(String(init.body))).toEqual({ token: "rlt_abc" });
    await waitFor(() => expect(loc.href).toBe("/"));
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("shows the status of a refused sign-in and clears it on the next attempt", async () => {
    let status = 401;
    vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status })));
    const loc = stubLocation();
    const user = userEvent.setup();
    render(wrap(<Login />));
    await user.type(screen.getByLabelText(en.tokenLabel), "rlt_bad");
    await user.click(screen.getByRole("button", { name: en.signIn }));
    expect((await screen.findByRole("alert")).textContent).toBe(`${en.error}: 401`);
    status = 422;
    await user.click(screen.getByRole("button", { name: en.signIn }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(`${en.error}: 422`));
    expect(loc.href).toBe("http://localhost:3000/");
  });
});

describe("Project page errors", () => {
  it("shows the release list problem and lists the inputs a release waits for", async () => {
    installFakeApi({
      "GET /projects/demo/releases": () => ({ status: 500, body: { code: "INTERNAL", detail: "registry unreadable" } }),
      "GET /projects/demo/campaigns": () => ({ status: 500, body: { code: "INTERNAL", detail: "x" } }),
    });
    await act(async () => {
      render(wrap(<Suspense fallback={null}><ProjectPage params={Promise.resolve({ project: "demo" })} /></Suspense>));
    });
    expect((await screen.findByRole("alert")).textContent).toBe("INTERNAL: registry unreadable");
  });

  it("names missing inputs of a release and shows campaign verdicts without a pass tone unless TESTED_PASS", async () => {
    installFakeApi({
      "GET /projects/demo/releases": { items: [{ id: "rel-1", specFile: "release.yaml", resolved: { digest: "sha256:1" }, missing: [{ kind: "contract", ref: "billing", need: "x" }, { kind: "secret", ref: "db", need: "y" }], createdAt: "" }] },
      "GET /projects/demo/campaigns": { items: [
        { id: "cmp-1", release: "rel-1", state: "COMPLETED", verdict: "INCONCLUSIVE", mode: "full", createdAt: "" },
        { id: "cmp-2", release: "rel-1", state: "COMPLETED", verdict: "NO_TESTED_PLAN", mode: "full", createdAt: "" },
        { id: "cmp-3", release: "rel-1", state: "FAILED", verdict: "UNKNOWN", mode: "full", createdAt: "" },
      ] },
    });
    await act(async () => {
      render(wrap(<Suspense fallback={null}><ProjectPage params={Promise.resolve({ project: "demo" })} /></Suspense>));
    });
    const rel = (await screen.findByRole("rowheader", { name: "rel-1" })).closest("tr")!;
    expect(rel.textContent).toContain("contract billing, secret db");
    const camps = screen.getByRole("table", { name: en.campaigns });
    for (const v of ["INCONCLUSIVE", "NO_TESTED_PLAN", "UNKNOWN"]) expect(within(camps).getByText(v).dataset.tone).toBe("unknown");
    expect(camps.querySelectorAll('[data-tone="pass"]')).toHaveLength(0);
  });
});

describe("Approvals", () => {
  const pending = [{ resource: "recipe:migration-01", class: "recipes", digest: "sha256:b" }];

  it("renders nothing when no resource waits for approval", () => {
    const { container } = render(wrap(<Approvals project="demo" campaign="cmp-1" pending={[]} onChange={() => undefined} />));
    expect(container.textContent).toBe("");
  });

  it("approves the exact digest and reports back on success", async () => {
    const calls = installFakeApi({ "POST /projects/demo/campaigns/cmp-1/approvals": { id: "cmp-1" } });
    const onChange = vi.fn();
    render(wrap(<Approvals project="demo" campaign="cmp-1" pending={pending} onChange={onChange} />));
    await userEvent.setup().click(screen.getByRole("button", { name: en.approve }));
    await waitFor(() => expect(onChange).toHaveBeenCalledTimes(1));
    expect(calls[0]!.body).toEqual({ resource: "recipe:migration-01", digest: "sha256:b", comment: "approved in web UI" });
    expect(screen.queryByRole("alert")).toBeNull();
    expect((screen.getByRole("button", { name: en.approve }) as HTMLButtonElement).disabled).toBe(false);
  });

  it("shows a refused approval (service tokens are refused) and does not report success", async () => {
    installFakeApi({ "POST /projects/demo/campaigns/cmp-1/approvals": () => ({ status: 403, body: { code: "POLICY_DENIED", detail: "approvals require a human reviewer" } }) });
    const onChange = vi.fn();
    render(wrap(<Approvals project="demo" campaign="cmp-1" pending={pending} onChange={onChange} />));
    await userEvent.setup().click(screen.getByRole("button", { name: en.approve }));
    expect((await screen.findByRole("alert")).textContent).toBe("POLICY_DENIED: approvals require a human reviewer");
    expect(onChange).not.toHaveBeenCalled();
  });

  it("shows a network failure that is not a problem response", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("network down"); }));
    render(wrap(<Approvals project="demo" campaign="cmp-1" pending={pending} onChange={() => undefined} />));
    await userEvent.setup().click(screen.getByRole("button", { name: en.approve }));
    expect((await screen.findByRole("alert")).textContent).toBe("TypeError: network down");
  });

  it("disables the button of the resource being approved while the request runs", async () => {
    vi.stubGlobal("fetch", vi.fn(never));
    render(wrap(<Approvals project="demo" campaign="cmp-1" pending={pending} onChange={() => undefined} />));
    await userEvent.setup().click(screen.getByRole("button", { name: en.approve }));
    await waitFor(() => expect((screen.getByRole("button", { name: en.approve }) as HTMLButtonElement).disabled).toBe(true));
  });
});

describe("EvidenceView states (RL-FR-31)", () => {
  const base = "/projects/demo/campaigns/cmp-1";
  const show = async () => userEvent.setup().click(screen.getByRole("button", { name: en.showEvidence }));

  it("renders nothing without candidates", () => {
    const { container } = render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={[]} selected={null} />));
    expect(container.textContent).toBe("");
  });

  it("defaults to the first candidate without a selection and says when it has no lab runs", async () => {
    const calls = installFakeApi({ [`GET ${base}/candidates/cand-01/evidence`]: { id: "cand-01", runs: null, counterexample: null } });
    render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01", "cand-02"]} selected={null} />));
    expect(screen.queryByText(new RegExp(en.selected))).toBeNull();
    await show();
    expect(await screen.findByText(en.noRuns)).toBeTruthy();
    expect(calls.map((c) => c.path)).toEqual([`${base}/candidates/cand-01/evidence`]);
    expect(screen.queryByRole("heading", { name: new RegExp(en.counterexample) })).toBeNull();
  });

  it("shows the first failure, infra errors, missing lab and trace, and keeps the model counterexample separate", async () => {
    installFakeApi({
      [`GET ${base}/candidates/pr-author/evidence`]: {
        id: "pr-author",
        runs: [
          { purpose: "primary", lab: "lab-1", status: "FAIL", firstFailure: { afterSteps: 2, phase: "verify", invariant: "no-5xx", detail: "old api 500" } },
          { purpose: "negative-control", status: "INFRA_ERROR", infraError: "lab image pull failed" },
        ],
        counterexample: { id: "cx-1", actions: ["migrate:m3", "deploy:api"], violation: { invariant: "no-server-errors-v1", detail: "dropped column" } },
      },
    });
    render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01", "pr-author"]} selected="pr-author" />));
    expect(screen.getByRole("option", { name: `pr-author (${en.selected})` })).toBeTruthy();
    await show();
    const runs = await screen.findByRole("table", { name: en.runs });
    const primary = within(runs).getByRole("rowheader", { name: "primary" }).closest("tr")!;
    expect(primary.textContent).toContain(t("en", "afterSteps", { n: 2 }));
    expect(primary.textContent).toContain("no-5xx");
    expect(primary.textContent).toContain("old api 500");
    expect(primary.textContent).toContain("observed in lab");
    const infra = within(runs).getByRole("rowheader", { name: "negative-control" }).closest("tr")!;
    expect(infra.textContent).toContain("lab image pull failed");
    expect(infra.textContent).toContain("—");
    expect(within(runs).queryByRole("button", { name: new RegExp(en.viewTrace) })).toBeNull();
    const cx = screen.getByRole("heading", { name: new RegExp(en.counterexample) }).closest("section")!;
    expect(cx.textContent).toContain("model only");
    expect(cx.textContent).toContain("no-server-errors-v1 — dropped column (migrate:m3 → deploy:api)");
    expect(cx.textContent).not.toContain("observed in lab");
  });

  it("shows a bare counterexample invariant without detail or actions", async () => {
    installFakeApi({ [`GET ${base}/candidates/cand-01/evidence`]: { id: "cand-01", runs: [], counterexample: { invariant: "drained-before-contract" } } });
    render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01"]} selected="cand-01" />));
    await show();
    const cx = (await screen.findByRole("heading", { name: new RegExp(en.counterexample) })).closest("section")!;
    expect(cx.querySelector("p")!.textContent).toBe("drained-before-contract");
  });

  it("shows an empty invariant when the counterexample names none", async () => {
    installFakeApi({ [`GET ${base}/candidates/cand-01/evidence`]: { id: "cand-01", counterexample: { actions: [] } } });
    render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01"]} selected={null} />));
    await show();
    const cx = (await screen.findByRole("heading", { name: new RegExp(en.counterexample) })).closest("section")!;
    expect(cx.querySelector("p")!.textContent).toBe("");
    expect(screen.getByText(en.noRuns)).toBeTruthy();
  });

  it("shows evidence and trace problems as alerts", async () => {
    const ref = "sha256:gone";
    installFakeApi({
      [`GET ${base}/candidates/cand-01/evidence`]: { id: "cand-01", runs: [{ purpose: "primary", lab: "lab-1", status: "PASS", traceRef: ref }] },
      [`GET ${base}/candidates/cand-02/evidence`]: () => ({ status: 404, body: { code: "NOT_FOUND", detail: "no evidence for cand-02" } }),
      [`GET ${base}/evidence/${encodeURIComponent(ref)}`]: () => ({ status: 410, body: { code: "GONE", detail: "evidence deleted by retention" } }),
    });
    const user = userEvent.setup();
    render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01", "cand-02"]} selected="cand-01" />));
    await show();
    await user.click(await screen.findByRole("button", { name: `${en.viewTrace} primary` }));
    expect((await screen.findByRole("alert")).textContent).toBe("GONE: evidence deleted by retention");
    expect(screen.queryByRole("region", { name: new RegExp(en.trace) })).toBeNull();
    await user.selectOptions(screen.getByRole("combobox"), "cand-02");
    await user.click(screen.getByRole("button", { name: en.showEvidence }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe("NOT_FOUND: no evidence for cand-02"));
  });

  it("shows a failure that is not a problem response as text", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("offline"); }));
    render(wrap(<EvidenceView project="demo" campaign="cmp-1" candidates={["cand-01"]} selected={null} />));
    await show();
    expect((await screen.findByRole("alert")).textContent).toBe("TypeError: offline");
  });
});

describe("dependencyGraph (RL-FR-31)", () => {
  it("maps actions to components by verb and guards to the component they name", () => {
    const g = dependencyGraph([
      { id: "cand-01", steps: [
        { index: 0, action: "drain:api@v1", guards: [{ kind: "versionDrained", service: "web", version: "v1", reason: "web calls api v1" }] },
        { index: 1, action: "scale:worker", guards: [{ kind: "featureAbsent", feature: "new-checkout", reason: "flag off first" }] },
        { index: 2, action: "migrate:m3", guards: [{ kind: "channelClean", channel: "orders", allowed: ["v2", "v3"] }, { kind: "channelClean", channel: "audit" }] },
        { index: 3, action: "flag:new-checkout", guards: [{ kind: "versionDrained", service: "api" }] },
        { index: 4, action: "verify", guards: [{ kind: "opaque" }] },
        { index: 5, action: ":odd", guards: null },
      ] },
      { id: "cand-02", steps: null },
    ]);
    expect(g.nodes.map((n) => [n.id, n.kind])).toEqual([
      ["channel:audit", "channel"],
      ["channel:orders", "channel"],
      ["feature:new-checkout", "feature"],
      ["flag:new-checkout", "flag"],
      ["migration:m3", "migration"],
      ["service:api", "service"],
      ["service:web", "service"],
      ["service:worker", "service"],
      ["step:odd", "step"],
      ["verify:verify", "verify"],
    ]);
    expect(g.edges.map((e) => [e.from, e.relation, e.to, e.reason])).toEqual([
      ["flag:new-checkout", "versionDrained", "service:api", ""],
      ["migration:m3", "channelClean", "channel:audit", ""],
      ["migration:m3", "channelClean [v2, v3]", "channel:orders", ""],
      ["service:api", "versionDrained (v1)", "service:web", "web calls api v1"],
      ["service:worker", "featureAbsent", "feature:new-checkout", "flag off first"],
    ]);
  });

  it("skips self-dependencies, merges the same edge across candidates once each, and orders relations", () => {
    const step = (action: string, guards: { kind: string; service?: string; version?: string }[]) => ({ index: 0, action, guards });
    const g = dependencyGraph([
      { id: "a", steps: [step("deploy:api@v2", [{ kind: "versionDrained", service: "api" }, { kind: "versionPresent", service: "db" }, { kind: "versionDrained", service: "db" }])] },
      { id: "b", steps: [step("deploy:api@v3", [{ kind: "versionPresent", service: "db" }, { kind: "versionPresent", service: "db" }])] },
    ]);
    expect(g.edges.map((e) => [e.relation, e.candidates])).toEqual([["versionDrained", ["a"]], ["versionPresent", ["a", "b"]]]);
    expect(g.nodes.map((n) => n.id)).toEqual(["service:api", "service:db"]);
  });

  it("renders components with dependsOn / neededBy and labels the graph model-only", () => {
    render(wrap(<ServiceGraph candidates={[{ id: "cand-01", steps: [{ index: 0, action: "deploy:web", guards: [{ kind: "versionPresent", service: "api", version: "v2" }] }] }]} />));
    const comps = screen.getByRole("table", { name: en.components });
    const web = within(comps).getByRole("rowheader", { name: "service:web" }).closest("tr")!;
    const api2 = within(comps).getByRole("rowheader", { name: "service:api" }).closest("tr")!;
    expect(web.querySelectorAll("td")[1]!.textContent?.trim()).toBe("service:api");
    expect(web.querySelectorAll("td")[2]!.textContent).toBe("—");
    expect(api2.querySelectorAll("td")[1]!.textContent).toBe("—");
    expect(api2.querySelectorAll("td")[2]!.textContent?.trim()).toBe("service:web");
    expect(screen.getByRole("heading", { name: new RegExp(en.serviceGraph) }).textContent).toContain("model only");
    expect(screen.queryByText(en.noDependencies)).toBeNull();
  });

  it("says so when the plan has no guards", () => {
    render(wrap(<ServiceGraph candidates={[{ id: "c", actions: ["deploy:api"] }]} />));
    expect(screen.getByText(en.noDependencies)).toBeTruthy();
    expect(screen.queryByRole("table")).toBeNull();
  });
});

describe("Ops queue states (RL-FR-31, RL-FR-34)", () => {
  it("groups states as the scheduler does", () => {
    expect(["DRAFT", "VALIDATING", "QUEUED", "RETRYING"].map(groupOf)).toEqual(Array(4).fill("groupQueued"));
    expect(["WAITING_APPROVAL", "WAITING_INPUT"].map(groupOf)).toEqual(["groupWaiting", "groupWaiting"]);
    expect(["COMPLETED", "BUDGET_EXHAUSTED", "POLICY_DENIED", "FAILED", "CANCELLED"].map(groupOf)).toEqual(Array(5).fill("groupFinished"));
    expect(["REHEARSING", "CANCELLING", "SOMETHING_NEW"].map(groupOf)).toEqual(Array(3).fill("groupRunning"));
  });

  it("loads more with the cursor and appends, never marks a released lease expired, and shows available pools", async () => {
    const calls = installFakeApi({
      "GET /worker-pools": { items: [{ id: "kube", runtime: "kubernetes", available: true }] },
      "GET /projects/demo/campaigns": { items: [
        { id: "cmp-a", release: "r", state: "REHEARSING", verdict: "PENDING", mode: "full", attempt: 1, lease: { worker: "w-1", until: "2000-01-01T00:00:00Z", released: true } },
        { id: "cmp-b", release: "r", state: "VERIFYING", verdict: "PENDING", mode: "full", attempt: 1, lease: { worker: "w-2", until: "not a date" } },
      ], nextCursor: "c2" },
      "GET /projects/demo/campaigns?cursor=c2": { items: [{ id: "cmp-c", release: "r", state: "FAILED", verdict: "INCONCLUSIVE", mode: "full", attempt: 3, crashes: 2 }] },
    });
    render(wrap(<Ops project="demo" />));
    const pools = await screen.findByRole("table", { name: en.workerPools });
    expect(within(pools).getByRole("rowheader", { name: "kube" }).closest("tr")!.textContent).toContain(en.available);
    const running = await screen.findByRole("table", { name: `${en.groupRunning} (2)` });
    expect(running.textContent).not.toContain(en.leaseExpired);
    expect(within(running).getByRole("rowheader", { name: "cmp-a" }).closest("tr")!.textContent).toContain("w-1");
    await userEvent.setup().click(screen.getByRole("button", { name: en.loadMore }));
    const done = await screen.findByRole("table", { name: `${en.groupFinished} (1)` });
    const row = within(done).getByRole("rowheader", { name: "cmp-c" }).closest("tr")!;
    expect(row.textContent).toContain(en.noLease);
    expect(within(row).getByText("INCONCLUSIVE").dataset.tone).toBe("unknown");
    expect(screen.getByRole("table", { name: `${en.groupRunning} (2)` })).toBeTruthy();
    expect(screen.queryByRole("button", { name: en.loadMore })).toBeNull();
    expect(calls.map((c) => c.path)).toContain("/projects/demo/campaigns?cursor=c2");
  });

  it("treats missing item lists as empty", async () => {
    installFakeApi({ "GET /worker-pools": {}, "GET /projects/demo/campaigns": {} });
    render(wrap(<Ops project="demo" />));
    expect(await screen.findByText(en.noCampaigns)).toBeTruthy();
    const pools = await screen.findByRole("table", { name: en.workerPools });
    expect(within(pools).queryAllByRole("rowheader")).toHaveLength(0);
  });

  it("shows queue and pool problems instead of the loading state", async () => {
    installFakeApi({
      "GET /worker-pools": () => ({ status: 403, body: { code: "POLICY_DENIED", detail: "admin only" } }),
      "GET /projects/demo/campaigns": () => ({ status: 403, body: { code: "POLICY_DENIED", detail: "admin only" } }),
    });
    render(wrap(<Ops project="demo" />));
    expect((await screen.findByRole("alert")).textContent).toBe("POLICY_DENIED: admin only");
    expect(screen.queryByText(en.loading)).toBeNull();
    expect(screen.queryByText(en.noCampaigns)).toBeNull();
  });
});

describe("Settings states (RL-FR-01, RL-FR-34)", () => {
  it("shows loading, then empty token lists, and a list error", async () => {
    installFakeApi({
      "GET /projects/demo/tokens": {},
      "GET /tokens": () => ({ status: 403, body: { code: "POLICY_DENIED", detail: "no user tokens" } }),
    });
    render(wrap(<Tokens project="demo" />));
    expect(screen.getAllByText(en.loading).length).toBeGreaterThan(0);
    expect(await screen.findByText(en.noTokens)).toBeTruthy();
    expect((await screen.findByRole("alert")).textContent).toBe("POLICY_DENIED: no user tokens");
    await waitFor(() => expect(screen.queryByText(en.loading)).toBeNull());
  });

  it("names an unnamed token by id, shows its expiry, and reports a failed revoke", async () => {
    installFakeApi({
      "GET /projects/demo/tokens": { items: [{ id: "prn_9", kind: "service", subject: "service:x", name: "", scopes: [], revoked: false, createdAt: "", expiresAt: "2027-01-01T00:00:00Z" }] },
      "GET /tokens": { items: [] },
      "DELETE /projects/demo/tokens/prn_9": () => ({ status: 409, body: { code: "CONFLICT", detail: "bootstrap token" } }),
    });
    const confirm = vi.fn(() => true);
    vi.stubGlobal("confirm", confirm);
    render(wrap(<Tokens project="demo" />));
    const table = await screen.findByRole("table", { name: en.serviceTokens });
    const row = within(table).getByRole("rowheader", { name: /prn_9/ }).closest("tr")!;
    expect(row.querySelector("time")!.getAttribute("dateTime")).toBe("2027-01-01T00:00:00Z");
    expect(row.querySelectorAll("td")[1]!.textContent).toBe("—");
    await userEvent.setup().click(within(row).getByRole("button", { name: `${en.revoke} prn_9` }));
    expect(confirm).toHaveBeenCalledWith(t("en", "confirmRevoke", { s: "prn_9" }));
    expect((await screen.findByRole("alert")).textContent).toBe("CONFLICT: bootstrap token");
  });

  it("shows policy defaults as dashes and a policy list error", async () => {
    installFakeApi({ "GET /projects/demo/policies": { items: [{ id: "builtin", source: "builtin", policy: {} }] } });
    render(wrap(<Policies project="demo" />));
    const row = (await screen.findByRole("rowheader", { name: "builtin" })).closest("tr")!;
    expect([...row.querySelectorAll("td")].map((td) => td.textContent)).toEqual(["builtin", "—", "—", "—"]);
    cleanup();
    installFakeApi({ "GET /projects/demo/policies": () => ({ status: 500, body: { code: "INTERNAL", detail: "bad policy" } }) });
    render(wrap(<Policies project="demo" />));
    expect((await screen.findByRole("alert")).textContent).toBe("INTERNAL: bad policy");
    expect(screen.queryByRole("table")).toBeNull();
  });

  it("sends the notification URL when given and shows a refused registration", async () => {
    const calls = installFakeApi({ "POST /projects/demo/integrations": () => ({ status: 422, body: { code: "INVALID_INPUT", detail: "repo already registered" } }) });
    const user = userEvent.setup();
    render(wrap(<Integrations project="demo" />));
    await user.type(screen.getByLabelText(en.secretEnv), "GL");
    await user.selectOptions(screen.getByLabelText(en.provider), "gitlab");
    await user.type(screen.getByLabelText(en.repo), "acme/shop");
    await user.type(screen.getByLabelText(en.notifyUrl), "https://hooks.example.com/rl");
    await user.click(screen.getByRole("button", { name: en.register }));
    expect((await screen.findByRole("alert")).textContent).toBe("INVALID_INPUT: repo already registered");
    expect(screen.queryByRole("status")).toBeNull();
    expect(calls[0]!.body).toMatchObject({ provider: "gitlab", notifyUrl: "https://hooks.example.com/rl", secretEnv: "ROLLOUTLAB_WEBHOOK_SECRET_GL" });
  });

  it("shows retention list errors, deleted artifacts, and campaigns without retention dates", async () => {
    installFakeApi({ "GET /projects/demo/campaigns": () => ({ status: 500, body: { code: "INTERNAL", detail: "db down" } }) });
    render(wrap(<Retention project="demo" />));
    expect((await screen.findByRole("alert")).textContent).toBe("INTERNAL: db down");
    cleanup();
    installFakeApi({ "GET /projects/demo/campaigns": { items: [
      { id: "cmp-x", state: "COMPLETED", verdict: "NO_TESTED_PLAN", artifactsDeleted: { by: "user:alice", reason: "gdpr", at: "" } },
    ] } });
    render(wrap(<Retention project="demo" />));
    const row = (await screen.findByRole("rowheader", { name: "cmp-x" })).closest("tr")!;
    expect(row.textContent).toContain("gdpr (user:alice)");
    expect(within(row).getByText("NO_TESTED_PLAN").dataset.tone).toBe("unknown");
    expect(row.querySelectorAll("td")[1]!.textContent).toBe("—");
  });

  it("reports a failed legal hold", async () => {
    installFakeApi({
      "GET /projects/demo/campaigns": { items: [{ id: "cmp-1", state: "COMPLETED", verdict: "UNKNOWN" }] },
      "PUT /projects/demo/campaigns/cmp-1/legal-hold": () => ({ status: 403, body: { code: "POLICY_DENIED", detail: "owner only" } }),
    });
    const user = userEvent.setup();
    render(wrap(<Retention project="demo" />));
    await user.type(await screen.findByLabelText(en.reason), "audit");
    await user.click(screen.getByRole("button", { name: en.placeHold }));
    expect((await screen.findByRole("alert")).textContent).toBe("POLICY_DENIED: owner only");
  });
});

describe("ReleaseBuilder problems", () => {
  it("shows a refused release creation and a refused start without leaving the page", async () => {
    installFakeApi({
      "POST /projects/demo/releases": () => ({ status: 422, body: { code: "INVALID_INPUT", detail: "spec not in registry" } }),
      "POST /projects/demo/releases/rel-1/validate": { release: "rel-1", digest: "sha256:a", ready: true, missing: [], excluded: [], approvables: null, drift: ["recipes/m3.yaml changed"] },
      "POST /projects/demo/releases/rel-1/campaigns": () => ({ status: 429, body: { code: "RESOURCE_LIMIT", detail: "queue full" } }),
    });
    const onStarted = vi.fn();
    const user = userEvent.setup();
    render(wrap(<ReleaseBuilder project="demo" reviewRequest={{ id: "rel-1", n: 1 }} onStarted={onStarted} />));
    const review = await screen.findByRole("region", { name: /rel-1/ });
    expect(review.textContent).toContain("recipes/m3.yaml changed");
    expect(review.textContent).toContain(`${en.approvables}: ${en.noneItem}`);
    expect(review.textContent).not.toContain(en.spec);
    await user.click(screen.getByRole("button", { name: en.startPlan }));
    expect((await screen.findByRole("alert")).textContent).toBe("RESOURCE_LIMIT: queue full");
    expect(onStarted).not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: en.create }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe("INVALID_INPUT: spec not in registry"));
  });

  it("shows a failure that is not a problem response, and an approvable without class", async () => {
    installFakeApi({
      "POST /projects/demo/releases/rel-1/validate": { release: "rel-1", digest: "sha256:a", ready: false, missing: [], excluded: [], approvables: [{ resource: "release:r", digest: "sha256:c", approved: false }], drift: [] },
    });
    const user = userEvent.setup();
    render(wrap(<ReleaseBuilder project="demo" reviewRequest={{ id: "rel-1", n: 1 }} onStarted={() => undefined} />));
    const table = await screen.findByRole("table", { name: en.approvables });
    const row = within(table).getByRole("rowheader", { name: "release:r" }).closest("tr")!;
    expect(row.querySelectorAll("td")[0]!.textContent).toBe("");
    expect(row.textContent).toContain(en.approvalPending);
    vi.stubGlobal("fetch", vi.fn(async () => { throw new TypeError("offline"); }));
    await user.click(screen.getByRole("button", { name: en.startRehearsal }));
    expect((await screen.findByRole("alert")).textContent).toBe("TypeError: offline");
  });
});

describe("lib/client edge cases", () => {
  it("sends the user to sign in on 401 and rejects with UNAUTHENTICATED", async () => {
    installFakeApi({ "GET /projects": () => ({ status: 401, body: { code: "UNAUTHENTICATED" } }) });
    const loc = stubLocation();
    const e = await api("/projects").catch((x: unknown) => x);
    expect(e).toBeInstanceOf(ApiError);
    expect(e).toMatchObject({ status: 401, code: "UNAUTHENTICATED" });
    expect(loc.href).toBe("/login");
  });

  it("keeps caller headers and falls back to UNKNOWN and the status text for a non-JSON problem", async () => {
    const f = vi.fn(async () => new Response("<html>", { status: 502, statusText: "Bad Gateway" }));
    vi.stubGlobal("fetch", f);
    const e = (await api("/x", { headers: { "Idempotency-Key": "k" } }).catch((x: unknown) => x)) as ApiError;
    expect(e).toMatchObject({ status: 502, code: "UNKNOWN", detail: "Bad Gateway", requestId: "", fields: {} });
    const init = (f.mock.calls[0] as unknown as [string, RequestInit])[1];
    expect(init.headers).toEqual({ "Content-Type": "application/json", "Idempotency-Key": "k" });
    expect(init.credentials).toBe("same-origin");
  });

  it("treats a JSON null problem body and array fields as empty", async () => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("null", { status: 500, statusText: "Internal" })));
    expect(await api("/x").catch((x: unknown) => x)).toMatchObject({ code: "UNKNOWN", detail: "Internal" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ code: "C", detail: "d", fields: ["a"] }), { status: 409 })));
    expect(((await api("/x").catch((x: unknown) => x)) as ApiError).fields).toEqual({});
  });

  it("uploadZip returns a 422 replay report, throws other problems and redirects on 401", async () => {
    const blob = new Blob([new Uint8Array([0x50, 0x4b])]);
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ report: { valid: false } }), { status: 422 })));
    expect(await uploadZip("/projects/demo/bundles:replay", blob)).toEqual({ status: 422, body: { report: { valid: false } } });
    vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ code: "INVALID_INPUT", detail: "not a zip", request_id: "r1", fields: { entry: "x" } }), { status: 422 })));
    expect(await uploadZip("/p", blob).catch((x: unknown) => x)).toMatchObject({ status: 422, code: "INVALID_INPUT", detail: "not a zip", requestId: "r1", fields: { entry: "x" } });
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 413, statusText: "Payload Too Large" })));
    expect(await uploadZip("/p", blob).catch((x: unknown) => x)).toMatchObject({ status: 413, code: "UNKNOWN", detail: "Payload Too Large", requestId: "" });
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 401 })));
    const loc = stubLocation();
    expect(await uploadZip("/p", blob).catch((x: unknown) => x)).toMatchObject({ status: 401, code: "UNAUTHENTICATED" });
    expect(loc.href).toBe("/login");
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 200 })));
    expect(await uploadZip("/p", blob)).toEqual({ status: 200, body: {} });
  });
});
