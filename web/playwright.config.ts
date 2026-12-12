// Browser test of the workspace page. The global setup starts the
// development server of internal/devserver and stops it after the run.
// PLAYWRIGHT_CHROMIUM_PATH points at a Chromium of the system when
// Playwright's own is not installed.
import { defineConfig, devices } from "@playwright/test";

const executablePath = process.env.PLAYWRIGHT_CHROMIUM_PATH || undefined;

export default defineConfig({
  testDir: "e2e",
  globalSetup: "./e2e/server.ts",
  timeout: 60_000,
  expect: { timeout: 15_000 },
  workers: 1,
  reporter: [["list"]],
  use: {
    ...devices["Desktop Chrome"],
    launchOptions: executablePath ? { executablePath } : {},
    trace: "retain-on-failure",
  },
});
