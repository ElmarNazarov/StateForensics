import { expect, type APIRequestContext, type Locator, type Page } from "@playwright/test";
import AxeBuilder from "@axe-core/playwright";
import { en as t } from "../../web/lib/dict.ts";

/**
 * Moves focus with the Tab key until `target` has it. Every interaction in the review spec
 * goes through this helper or page.keyboard, never through the mouse, so a control that
 * cannot be reached or operated from the keyboard fails the test.
 */
export async function tabTo(page: Page, target: Locator, max = 200): Promise<void> {
  await expect(target).toBeVisible();
  for (let i = 0; i < max; i++) {
    if (await target.evaluate((el) => el === document.activeElement)) return;
    await page.keyboard.press("Tab");
  }
  throw new Error(`not reachable with Tab within ${max} presses: ${target}`);
}

/** Tab to a control and press Enter on it. */
export async function press(page: Page, target: Locator, key = "Enter"): Promise<void> {
  await tabTo(page, target);
  await page.keyboard.press(key);
}

/** WCAG 2.1 A/AA checks on the current page state (axe-core). */
export async function expectAccessible(page: Page, label: string): Promise<void> {
  const r = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  const found = r.violations.map((v) => `${v.id} (${v.impact}): ${v.nodes.map((n) => n.target.join(" ")).join(", ")}`);
  expect(found, `accessibility violations on ${label}`).toEqual([]);
}

/** Admin token of the throwaway deployment (it only issues personal tokens). */
export const ADMIN = process.env.SF_E2E_ADMIN_TOKEN ?? "";

/** REST call used for setup that has no UI; fails the test on a non-2xx status. */
export async function api<T>(rq: APIRequestContext, token: string, method: string, path: string, data?: unknown): Promise<T> {
  const res = await rq.fetch(path, { method, data, headers: { Authorization: `Bearer ${token}` } });
  expect(res.ok(), `${method} ${path}: ${res.status()} ${await res.text()}`).toBeTruthy();
  return (await res.json()) as T;
}

/** Follows a job submitted through the API to a terminal state and expects SUCCEEDED. */
export async function apiJob(rq: APIRequestContext, token: string, job: { id: string; state: string }): Promise<{ id: string; state: string; result?: Record<string, unknown> }> {
  let j: { id: string; state: string; result?: Record<string, unknown>; error?: string } = job;
  for (let i = 0; i < 240 && !["SUCCEEDED", "FAILED", "CANCELLED", "BLOCKED"].includes(j.state); i++) {
    await new Promise((r) => setTimeout(r, 500));
    j = await api(rq, token, "GET", `/v1/jobs/${encodeURIComponent(job.id)}`);
  }
  expect(j.state, `job ${job.id}: ${j.error ?? ""}`).toBe("SUCCEEDED");
  return j;
}

/** Waits until the API answers /readyz. */
export async function waitReady(page: Page, rq: APIRequestContext): Promise<void> {
  expect(ADMIN, "SF_E2E_ADMIN_TOKEN must hold the bootstrap admin token").toMatch(/^sf_/);
  for (let i = 0; i < 60; i++) {
    const r = await rq.get("/readyz").catch(() => null);
    if (r?.ok()) return;
    await page.waitForTimeout(1000);
  }
}

export async function signIn(page: Page, token: string): Promise<void> {
  await page.goto("/");
  await tabTo(page, page.getByLabel(t.tokenLabel));
  await page.keyboard.type(token);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: t.projects })).toBeVisible();
}

export async function signOut(page: Page): Promise<void> {
  await press(page, page.getByRole("button", { name: t.signOut }));
  // Project pages fall back to a sign-in link; nothing of the project stays on screen.
  await expect(page.getByRole("link", { name: t.signIn }).or(page.getByLabel(t.tokenLabel))).toBeVisible();
  await expect(page.getByRole("navigation", { name: "Project" })).toBeHidden();
}

export async function openProject(page: Page, name: string): Promise<void> {
  await press(page, page.getByRole("link", { name }));
  await expect(page.getByRole("navigation", { name: "Project" })).toBeVisible();
}

export async function nav(page: Page, section: string): Promise<void> {
  const link = page.getByRole("navigation", { name: "Project" }).getByRole("link", { name: section, exact: true });
  await press(page, link);
  await expect(link).toHaveAttribute("aria-current", "page");
}

/** Opens a ConfirmAction dialog from `trigger` and confirms it with the keyboard. */
export async function confirmDialog(page: Page, trigger: Locator, label: string, fill?: (page: Page) => Promise<void>): Promise<void> {
  const dlg = await openDialog(page, trigger, label);
  if (fill) await fill(page);
  await press(page, dlg.getByRole("button", { name: t.confirm }));
  await expect(dlg).toBeHidden();
}

/** Opens a ConfirmAction dialog from `trigger` with the keyboard and checks it with axe-core. */
export async function openDialog(page: Page, trigger: Locator, label: string): Promise<Locator> {
  await press(page, trigger);
  const dlg = page.getByRole("dialog", { name: label });
  await expect(dlg).toBeVisible();
  await expectAccessible(page, `dialog ${label}`);
  return dlg;
}

/**
 * Collects Content-Security-Policy violations of the page (blocked inline scripts or styles,
 * blocked loads). The listener is installed by the test runner, outside the page's policy.
 */
export function watchCSP(page: Page): string[] {
  const found: string[] = [];
  void page.addInitScript(() => {
    document.addEventListener("securitypolicyviolation", (e) => {
      console.error(`CSP violation: ${e.violatedDirective} ${e.blockedURI} ${e.sourceFile}:${e.lineNumber}`);
    });
  });
  page.on("console", (m) => {
    const s = m.text();
    if (/CSP violation|Content Security Policy/i.test(s)) found.push(s);
  });
  return found;
}
