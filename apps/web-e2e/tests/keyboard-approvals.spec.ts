// SF-T-31 / SF-FR-33 / SF-NFR-20: the review and approval flows that the REST API and CLI
// offer are also done keyboard-only in the web UI, against the real API and engine, with
// axe-core checks: the identity review queue (accept and reject match candidates), schedule
// approval and revocation, a source spec revision, and a four-eyes accepted-loss attestation
// of a gap (the requester's own approval is refused and shown as such). Setup without a UI
// goes through the REST API. Data is the synthetic examples/ambiguous set.

import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { test, expect } from "@playwright/test";
import { en as t } from "../../web/lib/dict.ts";
import { ADMIN, api, apiJob, confirmDialog, expectAccessible, nav, openDialog, openProject, press, signIn, signOut, tabTo, waitReady, watchCSP } from "./keyboard.ts";

const CUTOFF = "2026-12-19T12:00:00Z";
const base = JSON.parse(readFileSync(fileURLToPath(new URL("../../../examples/ambiguous/rules.json", import.meta.url)), "utf8"));
// Warehouse records are identified through the crosswalk only and the crosswalk is empty, so
// none of them matches; fuzzy matching (blocked by line) proposes the ERP order lines as
// candidates for review, never as a decision.
const rules = {
  ...base,
  name: "identity-review",
  entityTypes: {
    order_line: {
      ...base.entityTypes.order_line,
      sources: {
        erp: base.entityTypes.order_line.sources.erp,
        warehouse: { entityType: "reservation", fieldMap: { order_no: "external_order_id", line: "line_no", reserved: "reserved_qty" }, useCrosswalk: true },
      },
    },
  },
  matching: { fuzzy: { enabled: true, blockingKeys: ["line"], features: [{ field: "order_no", kind: "jaro_winkler", param: "raw" }], threshold: 0.9, margin: 0.05, maxCandidates: 5 } },
};

const erp = {
  sourceId: "erp",
  adapter: "jsonl-v1",
  location: "ambiguous/erp.jsonl",
  schemaVersion: "erp-v1",
  scope: { entityType: "order_line" },
  keys: { order_line: ["order_no", "line"] },
  fields: { order_no: { type: "id" }, line: { type: "id" }, qty: { type: "integer" }, status: { type: "string" } },
  eventId: { field: "event_id" },
  time: { observedZone: "UTC", eventTimeField: "ts" },
  completeness: "declared-complete",
};
const warehouse = {
  sourceId: "warehouse",
  adapter: "jsonl-v1",
  location: "ambiguous/wms.jsonl",
  schemaVersion: "wms-v1",
  scope: { entityType: "reservation" },
  keys: { reservation: ["external_order_id", "line_no"] },
  fields: { external_order_id: { type: "id" }, line_no: { type: "id" }, reserved_qty: { type: "integer" } },
  eventId: { field: "event_id" },
  time: { observedZone: "UTC", eventTimeField: "ts" },
  completeness: "declared-complete",
};
// The same file read with a wrong declared type: every record is quarantined, which opens a
// quarantine gap for the attestation flow.
const strict = { ...warehouse, sourceId: "wms-strict", fields: { ...warehouse.fields, reserved_qty: { type: "timestamp" } } };

test("keyboard-only approvals: identity queue, schedule, spec revision, accepted-loss attestation", async ({ page, request }) => {
  const csp = watchCSP(page);
  await waitReady(page, request);

  // --- setup without a UI ---
  const personal = ["read", "write", "ingest", "reconcile", "lab", "export"];
  const mint = async (subject: string, projects?: string[]) =>
    (await api<{ token: string }>(request, ADMIN, "POST", "/v1/tokens", { subject, scopes: personal, projects, ttl_hours: 1 })).token;
  // Subjects are unique to this run: the specs share one server, and a subject that is already
  // a member of any project can only get an administrator-issued token as break-glass
  // impersonation. For the same reason every personal token is issued before its subject joins.
  const run = Date.now().toString(36);
  const who = (s: string) => `${s}-${run}`;
  const owner = await mint(who("owner"));
  const name = `keyboard-approvals-${run}`;
  const project = await api<{ id: string }>(request, owner, "POST", "/v1/projects", { name });
  const P = `/v1/projects/${encodeURIComponent(project.id)}`;
  const reviewer = await mint(who("reviewer"), [project.id]);
  const developer = await mint(who("developer"), [project.id]);
  const approver = await mint(who("approver"), [project.id]);
  for (const [subject, role] of [
    [who("reviewer"), "reviewer"],
    [who("developer"), "developer"],
    [who("approver"), "admin"],
  ]) {
    await api(request, owner, "POST", `${P}/members`, { subject, role });
  }
  const ids: Record<string, string> = {};
  for (const spec of [erp, warehouse, strict]) {
    ids[spec.sourceId] = (await api<{ id: string }>(request, developer, "POST", `${P}/sources`, spec)).id;
    await api(request, owner, "POST", `${P}/sources/${ids[spec.sourceId]}/approve`);
    await apiJob(request, owner, await api(request, owner, "POST", `${P}/sources/${ids[spec.sourceId]}/snapshot`, {}));
  }
  const rs = await api<{ id: string }>(request, developer, "POST", `${P}/rulesets`, rules);
  await api(request, reviewer, "POST", `${P}/rulesets/${rs.id}/approve`);
  await apiJob(request, owner, await api(request, owner, "POST", `${P}/reconciliations`, { ruleset_id: rs.id, cutoff: CUTOFF }));
  const cands = await api<{ items: { logical_id: string; external_id: string }[] }>(request, owner, "GET", `${P}/match-candidates?decision=pending`);
  expect(cands.items.length, "the fuzzy rule must queue candidates for review").toBeGreaterThanOrEqual(2);
  const gaps = await api<{ items: { source: string }[] }>(request, owner, "GET", `${P}/gaps`);
  expect(gaps.items.map((g) => g.source)).toContain("wms-strict");
  await api(request, developer, "POST", `${P}/schedules`, { ruleset_id: rs.id, interval_seconds: 3600, budget_runs: 2 });
  await api(request, developer, "POST", `${P}/sources/${ids.erp}/revisions`, { spec: { ...erp, schemaVersion: "erp-v2" }, reason: "producer renamed its schema" });

  // --- Identity: the reviewer accepts the exact candidate and rejects the other ---
  await signIn(page, reviewer);
  await openProject(page, name);
  await nav(page, t.rules);
  const queue = page.getByRole("region", { name: t.identityReview });
  // The lower-case record that no key matched (case-sensitive: "SO-501" is another record).
  const group = queue.getByRole("table").filter({ has: page.locator("caption code", { hasText: /^so-501/ }) });
  await expect(group).toBeVisible();
  await expectAccessible(page, "identity review queue");
  const right = group.getByRole("row").filter({ hasText: /SO-501\|/ });
  const wrong = group.getByRole("row").filter({ hasText: /SO-502\|/ });
  await confirmDialog(page, right.getByRole("button", { name: t.acceptCandidate }), t.acceptCandidate);
  await confirmDialog(page, wrong.getByRole("button", { name: t.rejectCandidate }), t.rejectCandidate);
  const decided = queue.getByRole("table", { name: t.decidedCandidates });
  await expect(decided.getByRole("row").filter({ hasText: /SO-501\|/ })).toContainText("accepted");
  await expect(decided.getByRole("row").filter({ hasText: /SO-502\|/ })).toContainText("rejected");
  await expect(decided).toContainText("reviewer");
  await expect(group).toBeHidden();
  await expectAccessible(page, "identity review decided");

  // --- Schedule: the reviewer approves the developer's schedule ---
  await nav(page, t.reconciliations);
  const schedules = page.getByRole("region", { name: t.schedules });
  const sched = schedules.getByRole("row").filter({ hasText: "identity-review" });
  await expect(sched).toContainText(t.sched_pending);
  await confirmDialog(page, sched.getByRole("button", { name: t.approveSchedule }), t.approveSchedule);
  await expect(sched).toContainText(t.sched_approved);
  await expect(sched).toContainText("reviewer");
  await expectAccessible(page, "schedules");
  await signOut(page);

  // --- Owner: request an accepted-loss attestation, see four eyes refuse their own approval,
  //     approve the developer's spec revision and revoke the schedule ---
  await signIn(page, owner);
  await openProject(page, name);
  await nav(page, t.sources);
  const gapsRegion = page.getByRole("region", { name: t.gaps });
  const gap = gapsRegion.getByRole("row").filter({ hasText: "wms-strict" });
  await confirmDialog(page, gap.getByRole("button", { name: t.requestAttestation }), t.requestAttestation, async (pg) => {
    await tabTo(pg, pg.getByLabel(t.attestEvidence));
    await pg.keyboard.type("Records quarantined in batch; producer confirms they cannot be re-sent");
    await tabTo(pg, pg.getByLabel(t.lossFrom));
    await pg.keyboard.type("2026-12-19T00:00:00Z");
  });
  await expect(gap).toContainText(t.gap_attestation_requested);
  const self = await openDialog(page, gap.getByRole("button", { name: t.approveAttestation }), t.approveAttestation);
  await expect(self).toContainText(t.selfReviewHint);
  await press(page, self.getByRole("button", { name: t.confirm }));
  await expect(self.getByRole("alert")).toContainText("APPROVAL_REQUIRED");
  await expect(self.getByRole("alert")).toContainText(t.fourEyesRefusal);
  await expectAccessible(page, "four-eyes refusal");
  await page.keyboard.press("Escape");
  await expect(self).toBeHidden();
  await expect(gap).toContainText(t.gap_attestation_requested);

  const erpRow = page.getByRole("row").filter({ has: page.getByText("erp", { exact: true }) }).first();
  await press(page, erpRow.getByRole("button", { name: `${t.specRevisions} (1)` }));
  const revs = page.getByRole("table", { name: t.specRevisions });
  await expect(revs).toContainText("schemaVersion");
  await confirmDialog(page, revs.getByRole("button", { name: t.approveRevision }), t.approveRevision);
  await expect(revs.getByRole("row").filter({ hasText: "erp-v2" })).toContainText("approved");
  await expectAccessible(page, "sources with revisions and gaps");

  await nav(page, t.reconciliations);
  const sched2 = page.getByRole("region", { name: t.schedules }).getByRole("row").filter({ hasText: "identity-review" });
  await confirmDialog(page, sched2.getByRole("button", { name: t.revokeSchedule }), t.revokeSchedule);
  await expect(sched2).toContainText(t.sched_revoked);
  await expect(sched2.getByRole("button", { name: t.approveSchedule })).toHaveCount(0);
  await signOut(page);

  // --- A second person approves the attestation; the loss is accepted, never shown as complete ---
  await signIn(page, approver);
  await openProject(page, name);
  await nav(page, t.sources);
  const gap2 = page.getByRole("region", { name: t.gaps }).getByRole("row").filter({ hasText: "wms-strict" });
  await confirmDialog(page, gap2.getByRole("button", { name: t.approveAttestation }), t.approveAttestation, async (pg) => {
    await tabTo(pg, pg.getByRole("dialog", { name: t.approveAttestation }).getByLabel(t.note));
    await pg.keyboard.type("checked with the producer");
  });
  const accepted = page.getByRole("table", { name: t.acceptedLosses });
  await expect(accepted).toContainText(t.gap_accepted_loss);
  await expect(accepted).toContainText("approver");
  await expect(accepted).not.toContainText(t.gap_closed);
  await expectAccessible(page, "accepted losses");
  await signOut(page);
  expect(csp, "Content-Security-Policy violations").toEqual([]);
});
