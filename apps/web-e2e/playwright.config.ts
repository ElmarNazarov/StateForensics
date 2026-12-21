import { defineConfig, devices } from "@playwright/test";

// Runs inside mcr.microsoft.com/playwright on a throwaway Docker network next to the real
// API (see scripts/dev/web-e2e.sh). SF_E2E_BASE_URL points at that API, which also serves
// the exported web UI on the same origin.
export default defineConfig({
  testDir: "./tests",
  timeout: 180_000,
  expect: { timeout: 30_000 },
  fullyParallel: false,
  workers: 1,
  retries: 0,
  forbidOnly: true,
  reporter: [["list"], ["html", { open: "never", outputFolder: "playwright-report" }]],
  use: {
    baseURL: process.env.SF_E2E_BASE_URL ?? "http://api:8080",
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
    locale: "en-GB",
    timezoneId: "UTC",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"] } }],
});
