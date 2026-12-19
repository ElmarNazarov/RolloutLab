// Browser keyboard tests (RL-FR-31, RL-T-27, RL-NFR-18): native <select> arrow-key navigation, which
// jsdom does not implement. The tests run against `next dev` with every /api/rl call intercepted
// by page.route, so no RolloutLab API is needed. Run: npm run e2e (or npx playwright test).
// PLAYWRIGHT_CHROMIUM_EXECUTABLE may point at an already installed Chromium; nothing is downloaded here.
import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.E2E_PORT ?? 3100);
const executablePath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE || undefined;

export default defineConfig({
  testDir: "./e2e",
  timeout: 180_000,
  // next dev compiles each page on first visit; hydration can take a while on a cold start.
  expect: { timeout: 60_000 },
  fullyParallel: false,
  workers: 1,
  reporter: [["list"]],
  use: {
    baseURL: `http://127.0.0.1:${port}`,
    trace: "off",
    launchOptions: executablePath ? { executablePath } : {},
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
  webServer: {
    command: `npx next dev -H 127.0.0.1 -p ${port}`,
    url: `http://127.0.0.1:${port}/login`,
    reuseExistingServer: true,
    timeout: 180_000,
    env: { NEXT_TELEMETRY_DISABLED: "1", ROLLOUTLAB_API_URL: "http://127.0.0.1:9" },
  },
});
