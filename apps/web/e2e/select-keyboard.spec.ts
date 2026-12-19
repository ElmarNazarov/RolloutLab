// RL-FR-31, RL-T-27, RL-NFR-18: native <select> elements are operated with the arrow keys in a real
// browser (jsdom cannot do this). Every /api/rl request is answered by page.route, so the tests need
// only `next dev`.
import { expect, test, type Page, type Route } from "@playwright/test";

interface Sent { method: string; path: string; body: unknown }

async function mockApi(page: Page, routes: Record<string, unknown>): Promise<Sent[]> {
  const sent: Sent[] = [];
  await page.route("**/api/rl/**", async (route: Route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.replace(/^\/api\/rl/, "") + url.search;
    const raw = req.postData();
    sent.push({ method: req.method(), path, body: raw ? JSON.parse(raw) : undefined });
    const key = `${req.method()} ${path}`;
    if (!(key in routes)) {
      await route.fulfill({ status: 404, contentType: "application/json", body: JSON.stringify({ code: "NOT_FOUND", detail: key }) });
      return;
    }
    await route.fulfill({ status: 200, contentType: "application/json", body: JSON.stringify(routes[key]) });
  });
  return sent;
}

/** Presses Tab until the focused element matches the selector (fails if it never does). */
async function tabTo(page: Page, selector: string, max = 60) {
  for (let i = 0; i < max; i++) {
    await page.keyboard.press("Tab");
    if (await page.evaluate((s) => document.activeElement?.matches(s) ?? false, selector)) return;
  }
  throw new Error(`${selector} not reachable with the Tab key`);
}

test("the member role select changes with ArrowDown/ArrowUp and the chosen role is sent", async ({ page }) => {
  const sent = await mockApi(page, {
    "GET /projects/demo/members": { items: [{ project: "demo", subject: "user:alice", role: "owner" }], nextCursor: "" },
    "PUT /projects/demo/members/user%3Abob": { project: "demo", subject: "user:bob", role: "admin" },
  });
  await page.goto("/projects/demo/members");
  await expect(page.getByRole("table", { name: "Members and roles" })).toBeVisible();
  await tabTo(page, 'input[name="subject"]');
  await page.keyboard.type("user:bob");
  await tabTo(page, 'select[name="role"]');
  const role = page.locator('select[name="role"]');
  await expect(role).toHaveValue("developer");
  // ROLES: owner, admin, reviewer, developer, operator
  await page.keyboard.press("ArrowDown");
  await expect(role).toHaveValue("operator");
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("ArrowUp");
  await page.keyboard.press("ArrowUp");
  await expect(role).toHaveValue("admin");
  await expect(role).toBeFocused();
  await tabTo(page, 'button[type="submit"]');
  await page.keyboard.press("Enter");
  await expect.poll(() => sent.find((s) => s.method === "PUT")?.body).toEqual({ role: "admin" });
  expect(sent.find((s) => s.method === "PUT")?.path).toBe("/projects/demo/members/user%3Abob");
});

test("the Ops state filter is chosen with the arrow keys and sent as ?state=", async ({ page }) => {
  const sent = await mockApi(page, {
    "GET /worker-pools": { items: [{ id: "local", runtime: "docker", available: true }] },
    "GET /projects/demo/campaigns": { items: [] },
    "GET /projects/demo/campaigns?state=VALIDATING": {
      items: [{ id: "cmp-v", release: "r", state: "VALIDATING", verdict: "PENDING", mode: "full", attempt: 1 }],
    },
  });
  await page.goto("/projects/demo/ops");
  await expect(page.getByText("No campaigns.")).toBeVisible();
  await tabTo(page, 'select[name="state"]');
  const state = page.locator('select[name="state"]');
  await expect(state).toHaveValue("");
  await page.keyboard.press("ArrowDown"); // DRAFT
  await page.keyboard.press("ArrowDown"); // VALIDATING
  await expect(state).toHaveValue("VALIDATING");
  await tabTo(page, 'button[type="submit"]');
  await page.keyboard.press("Enter");
  await expect(page.getByRole("table", { name: "Queued (1)" })).toBeVisible();
  expect(sent.map((s) => s.path)).toContain("/projects/demo/campaigns?state=VALIDATING");
});
