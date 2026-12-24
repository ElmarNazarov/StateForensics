// Captures the README screenshots: the same review as tests/keyboard-review.spec.ts (synthetic
// erp-demo data, real API, engine and lab fixture), driven with the mouse, with a screenshot
// after each step. Run through docs/assets/readme/capture/run.sh; it is not part of the e2e suite.

import { readFileSync, mkdirSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { test, expect, type APIRequestContext, type Page } from "@playwright/test";
import { en as t, ru } from "../../web/lib/dict.ts";

const ADMIN = process.env.SF_E2E_ADMIN_TOKEN ?? "";
const OUT = process.env.SF_SHOTS_DIR ?? "test-results/readme";
const CUTOFF = "2026-12-19T12:00:00Z";
const rules = JSON.parse(readFileSync(fileURLToPath(new URL("../../../examples/erp-demo/rules.json", import.meta.url)), "utf8"));

const erpSource = {
  sourceId: "erp", adapter: "csv-v1", location: "erp_order_lines.csv", schemaVersion: "erp-v1",
  scope: { entityType: "order_line" }, keys: { order_line: ["order_no", "line"] },
  fields: { order_no: { type: "id" }, line: { type: "id" }, qty: { type: "integer" }, status: { type: "string" } },
  time: { observedZone: "UTC", eventTimeField: "updated_at" }, completeness: "declared-complete",
};
const warehouseSource = {
  sourceId: "warehouse", adapter: "jsonl-v1", location: "wms_reservations.jsonl", schemaVersion: "wms-v1",
  scope: { entityType: "reservation" }, keys: { reservation: ["external_order_id", "line_no"] },
  fields: { external_order_id: { type: "id" }, line_no: { type: "id" }, reserved_qty: { type: "integer" } },
  eventId: { field: "event_id" }, time: { observedZone: "UTC", eventTimeField: "ts" }, completeness: "declared-complete",
};

async function api<T>(rq: APIRequestContext, token: string, method: string, path: string, data?: unknown): Promise<T> {
  const res = await rq.fetch(path, { method, data, headers: { Authorization: "Bearer " + token } });
  expect(res.ok(), method + " " + path + ": " + res.status() + " " + (await res.text())).toBeTruthy();
  return (await res.json()) as T;
}

type Dict = typeof t;
type View = { name: string; url: string; scrollTo?: keyof Dict };
const views: View[] = [];

/** Viewport screenshot; with scrollTo, the heading of that name is scrolled to just below the sticky header. */
async function snap(page: Page, dict: Dict, prefix: string, v: Omit<View, "url">) {
  await page.waitForLoadState("networkidle").catch(() => {});
  await page.evaluate(() => window.scrollTo(0, 0));
  if (v.scrollTo) {
    const h = page.getByRole("heading", { name: dict[v.scrollTo] as string, exact: true }).first();
    await expect(h).toBeVisible();
    const y = await h.evaluate((el) => el.getBoundingClientRect().top + window.scrollY);
    await page.evaluate((top) => window.scrollTo(0, top - 80), y);
  }
  await page.waitForTimeout(500);
  await page.screenshot({ path: OUT + "/" + prefix + v.name + ".png" });
}
async function shot(page: Page, name: string, scrollTo?: keyof Dict) {
  await snap(page, t, "en-", { name, scrollTo });
  views.push({ name, url: page.url(), scrollTo });
}

async function signIn(page: Page, token: string) {
  await page.goto("/");
  await page.getByLabel(t.tokenLabel).fill(token);
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { level: 1, name: t.projects })).toBeVisible();
}
async function signOut(page: Page) {
  await page.getByRole("button", { name: t.signOut }).click();
  await expect(page.getByRole("link", { name: t.signIn }).or(page.getByLabel(t.tokenLabel))).toBeVisible();
}
async function openProject(page: Page, name: string) {
  await page.getByRole("link", { name }).click();
  await expect(page.getByRole("navigation", { name: "Project" })).toBeVisible();
}
async function nav(page: Page, section: string) {
  const link = page.getByRole("navigation", { name: "Project" }).getByRole("link", { name: section, exact: true });
  await link.click();
  await expect(link).toHaveAttribute("aria-current", "page");
}
async function confirmDialog(page: Page, trigger: ReturnType<Page["getByRole"]>, label: string, fill?: (page: Page) => Promise<void>, name?: string) {
  await trigger.click();
  const dlg = page.getByRole("dialog", { name: label });
  await expect(dlg).toBeVisible();
  if (fill) await fill(page);
  if (name) await snap(page, t, "en-", { name });
  await dlg.getByRole("button", { name: t.confirm }).click();
  await expect(dlg).toBeHidden();
}

// Frames of the animated overview: a screenshot with a caption bar, per language.
const frames: { name: string; en: string; ru: string }[] = [
  { name: "03-sources", en: "1. Connect two systems read-only: the ERP and the warehouse", ru: "1. Подключаем две системы только на чтение: ERP и склад" },
  { name: "04-rules", en: "2. A second person approves the rule: warehouse reserved = ERP quantity", ru: "2. Второй человек одобряет правило: резерв на складе = количеству в ERP" },
  { name: "05-reconciliation", en: "3. Reconcile both systems at a fixed cutoff", ru: "3. Сверяем обе системы на фиксированный момент" },
  { name: "06-findings", en: "4. One confirmed mismatch: order 10482", ru: "4. Одно подтверждённое расхождение: заказ 10482" },
  { name: "07-finding", en: "5. ERP says 10, the warehouse reserved 8, with the records as evidence", ru: "5. В ERP 10, на складе в резерве 8, записи приложены как доказательства" },
  { name: "08-investigate", en: "6. Evidence graph and hypotheses: timing alone is not called a cause", ru: "6. Граф доказательств и гипотезы: совпадение по времени не выдаётся за причину" },
  { name: "09-plan", en: "7. A typed recovery plan; a direct edit of the data is rejected", ru: "7. Типизированный план восстановления; прямая правка данных отклонена" },
  { name: "11-rehearsed", en: "8. LAB_VERIFIED in the lab, and production is honestly still mismatched", ru: "8. LAB_VERIFIED в лаборатории, а в боевой системе честно: всё ещё расходится" },
];

async function composeFrames(page: Page, lang: "en" | "ru") {
  await page.setViewportSize({ width: 960, height: 664 });
  for (const f of frames) {
    const png = readFileSync(OUT + "/" + lang + "-" + f.name + ".png").toString("base64");
    const caption = f[lang].replace(/&/g, "&amp;").replace(/</g, "&lt;");
    await page.setContent(
      '<html><body style="margin:0;background:#0f172a">' +
        '<img src="data:image/png;base64,' + png + '" style="display:block;width:960px;height:600px">' +
        '<div style="height:64px;display:flex;align-items:center;padding:0 24px;color:#f8fafc;font:600 21px/1.2 \'DejaVu Sans\',\'Noto Sans\',sans-serif">' +
        caption + "</div></body></html>",
    );
    await page.screenshot({ path: OUT + "/frame-" + lang + "-" + f.name + ".png" });
  }
}

test("README screenshots of the erp-demo review", async ({ page, request }) => {
  mkdirSync(OUT, { recursive: true });
  for (let i = 0; i < 60; i++) {
    const r = await request.get("/readyz").catch(() => null);
    if (r?.ok()) break;
    await page.waitForTimeout(1000);
  }
  const personal = ["read", "write", "ingest", "reconcile", "lab", "export"];
  const owner = (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject: "owner", scopes: personal, ttl_hours: 1 })).token;
  const name = "erp-demo (synthetic)";
  const project = await api<{ id: string }>(request, owner, "POST", "/v1/projects", { name });
  const P = "/v1/projects/" + encodeURIComponent(project.id);
  await api(request, owner, "POST", P + "/members", { subject: "reviewer", role: "reviewer" });
  await api(request, owner, "POST", P + "/members", { subject: "developer", role: "developer" });
  const reviewer = (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject: "reviewer", scopes: personal, projects: [project.id], ttl_hours: 1 })).token;
  const developer = (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject: "developer", scopes: personal, projects: [project.id], ttl_hours: 1 })).token;
  await api(request, developer, "POST", P + "/sources", erpSource);
  await api(request, developer, "POST", P + "/sources", warehouseSource);
  await api(request, developer, "POST", P + "/rulesets", rules);

  // Sources: the owner approves read-only scopes and pulls snapshots.
  await signIn(page, owner);
  await openProject(page, name);
  await nav(page, t.sources);
  for (const src of ["erp", "warehouse"]) {
    const row = page.getByRole("row").filter({ has: page.getByText(src, { exact: true }) });
    await confirmDialog(page, row.getByRole("button", { name: t.approveSource }), t.approveSource, undefined, src === "erp" ? "02-source-approve" : undefined);
    await expect(row).toContainText(t.approved);
    await row.getByRole("button", { name: t.pullSnapshot }).click();
    await expect(row.getByRole("status")).toContainText("SUCCEEDED", { timeout: 60_000 });
  }
  await shot(page, "03-sources");
  await signOut(page);

  // Rules: a second person reviews the mapping and approves the rule set.
  await signIn(page, reviewer);
  await openProject(page, name);
  await nav(page, t.rules);
  await expect(page.getByRole("table", { name: t.mapping + ": erp-warehouse v1" })).toBeVisible();
  await shot(page, "04-rules");
  await confirmDialog(page, page.getByRole("button", { name: t.approveRules }), t.approveRules);
  await expect(page.getByRole("table").first()).toContainText("approved");
  await signOut(page);

  // Reconcile and open the case.
  await signIn(page, owner);
  await openProject(page, name);
  await nav(page, t.reconciliations);
  await page.getByLabel(/Cutoff/).fill(CUTOFF);
  await page.getByRole("button", { name: t.startReconciliation }).click();
  await expect(page.locator(".jobstate")).toContainText("SUCCEEDED", { timeout: 90_000 });
  await shot(page, "05-reconciliation");
  await nav(page, t.findings);
  await page.getByRole("button", { name: /CONFIRMED_MISMATCH/ }).click();
  const rows = page.locator("tbody tr");
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText("10482");
  await shot(page, "06-findings");
  await rows.first().getByRole("link").click();
  await expect(page.getByRole("heading", { level: 1 })).toContainText("10482");
  await page.getByRole("button", { name: t.investigate, exact: true }).click();
  const graph = page.getByRole("group", { name: t.timeline });
  await expect(graph.locator("button.tnode").first()).toBeVisible();
  await page.waitForTimeout(1200);
  await shot(page, "07-finding");
  await shot(page, "08-investigate", "timeline");

  await page.getByRole("button", { name: t.proposePlan }).click();
  await expect(page).toHaveURL(/\/plan\?/);
  await expect(page.getByRole("heading", { name: t.rejectedCandidates })).toBeVisible();
  await snap(page, t, "en-", { name: "09-plan", scrollTo: "rejectedCandidates" });
  await signOut(page);

  await signIn(page, reviewer);
  await openProject(page, name);
  await nav(page, t.recovery);
  await page.locator("tbody tr").first().getByRole("link").click();
  await confirmDialog(page, page.getByRole("button", { name: t.approveForLab }), t.approveForLab, async (pg) => {
    await pg.getByLabel(t.comment).fill("lab rehearsal only");
  }, "10-approve-for-lab");
  await expect(page.locator(".page-head")).toContainText("APPROVED_FOR_LAB");
  await signOut(page);

  await signIn(page, owner);
  await openProject(page, name);
  await nav(page, t.recovery);
  await page.locator("tbody tr").first().getByRole("link").click();
  await page.getByRole("button", { name: t.rehearse }).click();
  await expect(page.locator(".jobstate")).toContainText("SUCCEEDED", { timeout: 120_000 });
  await expect(page.getByRole("region", { name: t.trials })).toContainText("LAB_VERIFIED");
  await page.getByRole("button", { name: t.verifyCurrent }).click();
  await expect(page.getByRole("status").filter({ hasText: "MISMATCH" })).toContainText("STILL_MISMATCHED");
  await shot(page, "11-rehearsed", "actions");
  // The plan as proposed is shown in Russian from its rehearsed page (same URL).
  views.push({ name: "09-plan", url: page.url(), scrollTo: "rejectedCandidates" });
  await nav(page, t.audit);
  await shot(page, "12-audit");

  // The same screens in Russian (the UI keeps the language in localStorage).
  await page.evaluate(() => window.localStorage.setItem("sf_lang", "ru"));
  for (const v of views) {
    await page.goto(v.url);
    await expect(page.getByRole("button", { name: ru.signOut })).toBeVisible();
    if (v.name === "07-finding" || v.name === "08-investigate") {
      await expect(page.getByRole("group", { name: ru.timeline }).locator("button.tnode").first()).toBeVisible();
      await page.waitForTimeout(1200);
    }
    if (v.name === "11-rehearsed") await expect(page.getByRole("status").filter({ hasText: "MISMATCH" })).toBeVisible().catch(() => {});
    await snap(page, ru as Dict, "ru-", v);
  }

  await composeFrames(page, "en");
  await composeFrames(page, "ru");
  writeFileSync(OUT + "/views.json", JSON.stringify(views, null, 2));
});
