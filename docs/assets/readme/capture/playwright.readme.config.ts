import { defineConfig, devices } from "@playwright/test";

// Config for docs/assets/readme/capture/run.sh only.
export default defineConfig({
  testDir: "./readme-capture",
  timeout: 300_000,
  expect: { timeout: 30_000 },
  workers: 1,
  retries: 0,
  reporter: [["list"]],
  use: {
    baseURL: process.env.SF_E2E_BASE_URL ?? "http://api:8080",
    locale: "en-GB",
    timezoneId: "UTC",
    colorScheme: "light",
  },
  projects: [{ name: "chromium", use: { ...devices["Desktop Chrome"], viewport: { width: 1280, height: 800 }, deviceScaleFactor: 1 } }],
});
