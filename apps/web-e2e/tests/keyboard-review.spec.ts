// SF-T-31 / SF-FR-33 / SF-NFR-20: a keyboard-only review from source to recovery, through
// the real web UI, against the real API, engine and lab fixture. Setup that has no UI
// (project, members, source specs, rule set) goes through the REST API; every review step
// (approve scopes, pull snapshots, check the mapping, approve rules, reconcile, open the
// case, walk the evidence graph, propose, approve, rehearse, verify) is done with the
// keyboard, and each screen is checked with axe-core. Data is the synthetic erp-demo. The
// reviewer also accepts the owner's reconciliation run, records a disposition of the case, reads
// the entity across sources and decides on a cause-injection experiment; the owner finally
// cancels the plan, which is then terminal;
// no page may violate its Content-Security-Policy (no inline script runs unless hashed).

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { test, expect } from "@playwright/test";
import { en as t } from "../../web/lib/dict.ts";
import { ADMIN, api, confirmDialog, expectAccessible, nav, openDialog, openProject, press, signIn, signOut, tabTo, waitReady, watchCSP } from "./keyboard.ts";

const CUTOFF = "2026-12-19T12:00:00Z";
const rules = JSON.parse(readFileSync(fileURLToPath(new URL("../../../examples/erp-demo/rules.json", import.meta.url)), "utf8"));

const erpSource = {
  sourceId: "erp",
  adapter: "csv-v1",
  location: "erp-demo/erp_order_lines.csv",
  schemaVersion: "erp-v1",
  scope: { entityType: "order_line" },
  keys: { order_line: ["order_no", "line"] },
  fields: { order_no: { type: "id" }, line: { type: "id" }, qty: { type: "integer" }, status: { type: "string" } },
  time: { observedZone: "UTC", eventTimeField: "updated_at" },
  completeness: "declared-complete",
};
const warehouseSource = {
  sourceId: "warehouse",
  adapter: "jsonl-v1",
  location: "erp-demo/wms_reservations.jsonl",
  schemaVersion: "wms-v1",
  scope: { entityType: "reservation" },
  keys: { reservation: ["external_order_id", "line_no"] },
  fields: { external_order_id: { type: "id" }, line_no: { type: "id" }, reserved_qty: { type: "integer" } },
  eventId: { field: "event_id" },
  time: { observedZone: "UTC", eventTimeField: "ts" },
  completeness: "declared-complete",
};

test("keyboard-only review: Source → Mapping → Case → Recovery", async ({ page, request }) => {
  const csp = watchCSP(page);
  await waitReady(page, request);

  // --- setup without a UI: personal tokens, project, members, source specs, a draft rule set ---
  // The administrator token only issues personal tokens: the console refuses administrator
  // tokens and an administrator sees no project it is not a member of.
  const personal = ["read", "write", "ingest", "reconcile", "lab", "export"];
  // Subjects are unique to this run: the specs share one server, and a subject that is already
  // a member of any project can only get an administrator-issued token as break-glass impersonation.
  const run = Date.now().toString(36);
  const who = (s: string) => `${s}-${run}`;
  const owner = (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject: who("owner"), scopes: personal, ttl_hours: 1 })).token;
  const name = `keyboard-review-${run}`;
  const project = await api<{ id: string }>(request, owner, "POST", "/v1/projects", { name });
  const P = `/v1/projects/${encodeURIComponent(project.id)}`;
  // Personal tokens are provisioned before the subjects become members: once a subject holds
  // a membership, an administrator-issued token for it is break-glass impersonation (reason
  // required, read-only scopes, no console session), which is not what a reviewer signs in with.
  const reviewer = (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject: who("reviewer"), scopes: personal, projects: [project.id], ttl_hours: 1 })).token;
  const developer = (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject: who("developer"), scopes: personal, projects: [project.id], ttl_hours: 1 })).token;
  await api(request, owner, "POST", `${P}/members`, { subject: who("reviewer"), role: "reviewer" });
  await api(request, owner, "POST", `${P}/members`, { subject: who("developer"), role: "developer" });
  // A developer registers the sources and drafts the rules: source approval is four-eyes, so
  // the owner who approves them in the console is not their registrant.
  await api(request, developer, "POST", `${P}/sources`, erpSource);
  await api(request, developer, "POST", `${P}/sources`, warehouseSource);
  await api(request, developer, "POST", `${P}/rulesets`, rules);

  // --- Source: approve read scopes and pull snapshots (owner) ---
  await signIn(page, owner);
  await expectAccessible(page, "projects");
  await openProject(page, name);
  await expectAccessible(page, "overview");
  await nav(page, t.sources);
  for (const src of ["erp", "warehouse"]) {
    const row = page.getByRole("row").filter({ has: page.getByText(src, { exact: true }) });
    await confirmDialog(page, row.getByRole("button", { name: t.approveSource }), t.approveSource);
    await expect(row).toContainText(t.approved);
    await press(page, row.getByRole("button", { name: t.pullSnapshot }));
    await expect(row.getByRole("status")).toContainText("SUCCEEDED", { timeout: 60_000 });
  }
  await expectAccessible(page, "sources");
  await signOut(page);

  // --- Mapping: a second person reviews the field mapping and approves the rule set ---
  await signIn(page, reviewer);
  await openProject(page, name);
  await nav(page, t.rules);
  const mapping = page.getByRole("table", { name: `${t.mapping}: erp-warehouse v1` });
  await expect(mapping).toBeVisible();
  await expect(mapping.getByRole("row").filter({ hasText: "external_order_id" })).toContainText("order_no");
  await expect(mapping.getByRole("row").filter({ hasText: "reserved_qty" })).toContainText("reserved");
  await expectAccessible(page, "rules and mapping");
  await confirmDialog(page, page.getByRole("button", { name: t.approveRules }), t.approveRules);
  await expect(page.getByRole("table").first()).toContainText("approved");
  await signOut(page);

  // --- Case: reconcile, open the confirmed mismatch, walk the evidence graph (owner) ---
  await signIn(page, owner);
  await openProject(page, name);
  await nav(page, t.reconciliations);
  await tabTo(page, page.getByLabel(/Cutoff/));
  await page.keyboard.type(CUTOFF);
  await press(page, page.getByRole("button", { name: t.startReconciliation }));
  await expect(page.locator(".jobstate")).toContainText("SUCCEEDED", { timeout: 90_000 });
  await expectAccessible(page, "reconciliations");

  await nav(page, t.findings);
  await press(page, page.getByRole("button", { name: /CONFIRMED_MISMATCH/ }));
  const rows = page.locator("tbody tr");
  await expect(rows).toHaveCount(1);
  await expect(rows.first()).toContainText("10482");
  await expectAccessible(page, "findings");
  await press(page, rows.first().getByRole("link"));

  await expect(page.getByRole("heading", { level: 1 })).toContainText("10482");
  await press(page, page.getByRole("button", { name: t.investigate, exact: true }));
  const graph = page.getByRole("group", { name: t.timeline });
  const nodes = graph.locator("button.tnode");
  await expect(nodes.first()).toBeVisible();
  expect(await nodes.count()).toBeGreaterThanOrEqual(2);
  await expect(graph.locator(".react-flow__edge").first()).toBeAttached();
  // Evidence is announced in text, not only by a filled marker.
  await expect(graph.getByRole("button", { name: new RegExp(t.legendEvidence) }).first()).toBeVisible();
  const first = nodes.first();
  await press(page, first);
  await expect(first).toHaveAttribute("aria-pressed", "true");
  // Focusing a node re-renders the graph; its edges must stay drawn.
  await expect(graph.locator(".react-flow__edge").first()).toBeAttached();
  await page.keyboard.press("Escape");
  await expect(first).toHaveAttribute("aria-pressed", "false");
  await expect(graph.locator(".react-flow__edge").first()).toBeAttached();
  await expectAccessible(page, "case with evidence graph");
  await graph.screenshot({ path: test.info().outputPath("evidence-graph.png") });

  await press(page, page.getByRole("button", { name: t.proposePlan }));
  await expect(page).toHaveURL(/\/plan\?/);
  await expect(page.getByRole("heading", { level: 1, name: t.plan })).toBeVisible();
  // No false green: a proposed plan is a model result, not a lab-verified fix.
  await expect(page.locator(".page-head")).not.toContainText("LAB_VERIFIED");
  await expect(page.getByRole("heading", { name: t.rejectedCandidates })).toBeVisible();
  await expectAccessible(page, "recovery plan");
  await signOut(page);

  // --- Recovery: the reviewer approves the plan for the lab only ---
  await signIn(page, reviewer);
  await openProject(page, name);
  await nav(page, t.recovery);
  await press(page, page.locator("tbody tr").first().getByRole("link"));
  await confirmDialog(page, page.getByRole("button", { name: t.approveForLab }), t.approveForLab, async (pg) => {
    await tabTo(pg, pg.getByLabel(t.comment));
    await pg.keyboard.type("lab rehearsal only");
  });
  await expect(page.locator(".page-head")).toContainText("APPROVED_FOR_LAB");

  // --- Run review: a second person accepts the reconciliation the owner ran ---
  await nav(page, t.reconciliations);
  await press(page, page.getByRole("region", { name: t.reconciliations }).locator("tbody tr").first().getByRole("link"));
  const runReview = page.getByRole("region", { name: t.reviewRun });
  await expect(runReview.getByRole("status")).toContainText(t.runNotReviewed);
  await confirmDialog(page, runReview.getByRole("button", { name: t.acceptRun }), t.acceptRun, async (pg) => {
    await tabTo(pg, pg.getByRole("dialog", { name: t.acceptRun }).getByLabel(t.comment));
    await pg.keyboard.type("totals checked against the ERP report");
  });
  await expect(runReview.getByRole("status")).toContainText(t.run_accepted);
  await expect(runReview.getByRole("status")).toContainText("reviewer");
  // A review is final: no second decision is offered.
  await expect(runReview.getByRole("button", { name: t.rejectRun })).toHaveCount(0);
  await expectAccessible(page, "run review");

  // --- Case review: the reviewer records a disposition and decides on a lab experiment ---
  await nav(page, t.findings);
  await press(page, page.getByRole("button", { name: /CONFIRMED_MISMATCH/ }));
  await press(page, page.locator("tbody tr").first().getByRole("link"));
  await expect(page.getByRole("heading", { level: 1 })).toContainText("10482");
  const review = page.getByRole("region", { name: t.findingReview });
  await expect(review).toContainText(t.notReviewed);
  await confirmDialog(page, review.getByRole("button", { name: t.recordReview }), t.recordReview, async (pg) => {
    await tabTo(pg, pg.getByLabel(t.disposition));
    await pg.keyboard.press("Home"); // first option: confirmed
  });
  await expect(review.getByRole("status")).toContainText(t.disp_confirmed);
  await expect(review.getByRole("status")).toContainText("reviewer");
  await expectAccessible(page, "case review");
  // The entity as each source sees it at the run's cutoff, with the events it comes from.
  const entity = page.getByRole("region", { name: t.entityAcrossSources });
  await expect(entity.getByRole("row", { name: /warehouse/ })).toContainText("W-1");
  await expect(entity.getByRole("row", { name: /warehouse/ })).toContainText(t.present);
  await expect(entity.getByRole("row", { name: /erp/ })).toBeVisible();
  await expectAccessible(page, "entity across sources");
  // The example's hypotheses are rule hypotheses; the lab may have no fault that tests them.
  // Either the decision is recorded, or the refusal is shown and nothing claims an approval.
  const hyp = page.getByRole("region", { name: t.hypotheses });
  const dlg = await openDialog(page, hyp.getByRole("button", { name: t.approveExperiment }).first(), t.approveExperiment);
  await tabTo(page, dlg.getByLabel(t.comment));
  await page.keyboard.type("lab only");
  await press(page, dlg.getByRole("button", { name: t.confirm }));
  const recorded = hyp.getByRole("status").filter({ hasText: t.decisionRecorded });
  await expect(dlg.getByRole("alert").or(recorded)).toBeVisible();
  if (await dlg.getByRole("alert").isVisible()) {
    await expect(dlg.getByRole("alert")).toContainText(/UNSUPPORTED|INVALID_INPUT/);
    await expectAccessible(page, "experiment refusal");
    await page.keyboard.press("Escape");
    await expect(dlg).toBeHidden();
    await expect(recorded).toHaveCount(0);
  } else {
    await expect(recorded).toContainText("approve");
  }
  await signOut(page);

  // --- Recovery: rehearse in the lab and check the live state is still not fixed (owner) ---
  await signIn(page, owner);
  await openProject(page, name);
  await nav(page, t.recovery);
  await press(page, page.locator("tbody tr").first().getByRole("link"));
  await press(page, page.getByRole("button", { name: t.rehearse }));
  await expect(page.locator(".jobstate")).toContainText("SUCCEEDED", { timeout: 120_000 });
  await expect(page.getByRole("region", { name: t.trials })).toContainText("LAB_VERIFIED");
  await press(page, page.getByRole("button", { name: t.verifyCurrent }));
  // The rehearsal ran in the lab only, so production still disagrees: never shown as fixed.
  await expect(page.getByRole("status").filter({ hasText: "MISMATCH" })).toContainText("STILL_MISMATCHED");
  await expectAccessible(page, "recovery after rehearsal");

  // --- Withdraw the plan: cancelled is terminal, nothing can be rehearsed or approved ---
  await confirmDialog(page, page.getByRole("button", { name: t.cancelPlan }), t.cancelPlan, async (pg) => {
    await tabTo(pg, pg.getByRole("dialog", { name: t.cancelPlan }).getByLabel(t.reason));
    await pg.keyboard.type("superseded by a corrected ERP order");
  });
  await expect(page.locator(".page-head")).toContainText("CANCELLED");
  await expect(page.getByRole("status").filter({ hasText: t.planCancelled })).toContainText("owner");
  await expect(page.getByRole("button", { name: t.rehearse })).toHaveCount(0);
  await expect(page.getByRole("button", { name: t.approveForLab })).toHaveCount(0);
  await expect(page.getByRole("button", { name: t.cancelPlan })).toHaveCount(0);
  await expectAccessible(page, "cancelled plan");
  expect(csp, "Content-Security-Policy violations").toEqual([]);
});
