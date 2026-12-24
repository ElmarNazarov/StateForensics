import { test } from "node:test";
import assert from "node:assert/strict";
import { APIError, Client } from "../src/index.js";

type Call = { url: string; init: RequestInit };

function fake(routes: Record<string, (c: Call) => Response>) {
  const calls: Call[] = [];
  const f = (async (url: string | URL, init: RequestInit = {}) => {
    const c = { url: String(url), init };
    calls.push(c);
    const key = `${init.method} ${String(url).replace("http://sf", "")}`;
    const h = routes[key];
    return h ? h(c) : new Response(JSON.stringify({ code: "NOT_FOUND", detail: "nope" }), { status: 404, headers: { "content-type": "application/problem+json" } });
  }) as typeof fetch;
  return { f, calls };
}
const json = (v: unknown, status = 200) => new Response(JSON.stringify(v), { status, headers: { "content-type": "application/json" } });

test("reconcile sends idempotency key, waits and paginates", async () => {
  const { f, calls } = fake({
    "POST /v1/projects/p%2F1/reconciliations": () => json({ id: "job_1", state: "QUEUED", kind: "reconcile" }, 202),
    "GET /v1/jobs/job_1": () => json({ id: "job_1", state: "SUCCEEDED", kind: "reconcile", result: { reconciliation_id: "rec_1" } }),
    "GET /v1/projects/p%2F1/findings?category=CONFIRMED_MISMATCH": () => json({ items: [{ id: "f1" }], next: "c2" }),
    "GET /v1/projects/p%2F1/findings?category=CONFIRMED_MISMATCH&cursor=c2": () => json({ items: [{ id: "f2" }] }),
  });
  const c = new Client("http://sf/", "sf_t", { fetch: f });
  const job = await c.reconcile("p/1", "rs_1", "", "k1");
  assert.equal((await c.wait(job, { pollMs: 1 })).result?.reconciliation_id, "rec_1");
  const ids: string[] = [];
  for await (const x of c.findings("p/1", "CONFIRMED_MISMATCH")) ids.push(x.id);
  assert.deepEqual(ids, ["f1", "f2"]);
  const h = calls[0].init.headers as Record<string, string>;
  assert.equal(h["Idempotency-Key"], "k1");
  assert.equal(h.Authorization, "Bearer sf_t");
});

test("pages carry limit and the opaque cursor unchanged; list helpers follow every page", async () => {
  const { f, calls } = fake({
    "GET /v1/projects/p/sources?limit=1": () => json({ items: [{ id: "src_1" }], next: "c1_a+b/" }),
    "GET /v1/projects/p/sources?limit=1&cursor=c1_a%2Bb%2F": () => json({ items: [{ id: "src_2" }] }),
    "GET /v1/projects": () => json({ items: [{ id: "prj_1" }], next: "c1_x" }),
    "GET /v1/projects?cursor=c1_x": () => json({ items: [{ id: "prj_2" }] }),
    "POST /v1/tokens/tok_1/revoke": () => json({ id: "tok_1", subject: "s", revoked: true }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const p1 = await c.sourcesPage("p", { limit: 1 });
  assert.deepEqual(p1.items.map((x) => x.id), ["src_1"]);
  const p2 = await c.sourcesPage("p", { limit: 1, cursor: p1.next });
  assert.deepEqual(p2.items.map((x) => x.id), ["src_2"]);
  assert.equal(p2.next, undefined);
  assert.deepEqual((await c.projects()).map((x) => x.id), ["prj_1", "prj_2"]);
  assert.equal((await c.revokeToken("tok_1")).revoked, true);
  assert.ok(calls.every((x) => !x.url.includes("cursor=c1_a+b")), "cursor must be URL-encoded");
});

test("problem+json becomes APIError with stable code", async () => {
  const { f } = fake({
    "POST /v1/projects/p/recovery-plans/plan_1/approvals": () =>
      new Response(JSON.stringify({ code: "POLICY_DENIED", detail: "author cannot approve", request_id: "req_2" }), { status: 403 }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  await assert.rejects(c.approvePlan("p", "plan_1"), (e: unknown) => e instanceof APIError && e.code === "POLICY_DENIED" && e.requestId === "req_2");
  await assert.rejects(c.finding("p", "x"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
});

test("experiments and plan manifest use the lab-only experiment endpoints", async () => {
  const { f, calls } = fake({
    "POST /v1/projects/p/findings/f1/experiments/approvals": () =>
      json({ id: "apr_1", subject_kind: "experiment", scope: "lab_experiment", decision: "approve" }, 201),
    "POST /v1/projects/p/findings/f1/experiments": () => json({ id: "job_9", state: "QUEUED", kind: "experiment" }, 202),
    "GET /v1/projects/p/findings/f1/experiments": () =>
      json({ items: [{ id: "exp_1", finding_id: "f1", hypothesis_kind: "downstream_processing_failure", fault: "handler_failure",
        profile: "compose-demo@1", fixture_version: "1", status: "COMPLETED", reproduced: true, checks: [], note: "lab only" }] }),
    "GET /v1/projects/p/recovery-plans/plan_1/manifest": () => json({ schema: "stateforensics.validated-plan.v1", plan_id: "plan_1" }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const apr = await c.approveExperiment("p", "f1", { hypothesis: "downstream_processing_failure", fault: "handler_failure", comment: "lab only" });
  assert.equal(apr.scope, "lab_experiment");
  assert.deepEqual(JSON.parse(String(calls[0].init.body)),
    { hypothesis_kind: "downstream_processing_failure", fault: "handler_failure", decision: "approve", comment: "lab only" });
  const job = await c.runExperiment("p", "f1", { hypothesis: "downstream_processing_failure", profile: "compose-demo@1" }, "k9");
  assert.equal(job.kind, "experiment");
  assert.deepEqual(JSON.parse(String(calls[1].init.body)), { hypothesis_kind: "downstream_processing_failure", profile: "compose-demo@1" });
  assert.equal((calls[1].init.headers as Record<string, string>)["Idempotency-Key"], "k9");
  const exps = await c.experiments("p", "f1");
  assert.equal(exps[0].reproduced, true);
  assert.equal(exps[0].status, "COMPLETED");
  const m = await c.planManifest("p", "plan_1");
  assert.equal(m.plan_id, "plan_1");
  await c.approveExperiment("p", "f1", { hypothesis: "h", reject: true });
  assert.equal(JSON.parse(String(calls[4].init.body)).decision, "reject");
});

test("no live execution surface", () => {
  const names = Object.getOwnPropertyNames(Client.prototype);
  assert.ok(!names.some((n) => /execute|apply/i.test(n)));
});

test("plan and verification types match the API (finding_ids, UNKNOWN status)", async () => {
  const { f } = fake({
    "POST /v1/projects/p/findings/f1/recovery-plans": () =>
      json({ id: "plan_1", project_id: "p", finding_ids: ["f1", "f2"], verdict: "NEEDS_REVIEW", state: "PROPOSED", selected: "" }, 201),
    "POST /v1/projects/p/recovery-plans/plan_1/verify-current-state": () =>
      json({ id: "ver_1", plan_id: "plan_1", status: "UNKNOWN", reason: "NOT_EVALUATED", details: [], note: "read-only" }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const plan = await c.proposePlan("p", "f1");
  assert.deepEqual(plan.finding_ids, ["f1", "f2"]);
  const v = await c.verifyCurrentState("p", "plan_1");
  // Exhaustive over the statuses the API can return; UNKNOWN with reason NOT_EVALUATED means
  // no target was evaluated.
  const label = (s: typeof v.status): string => {
    switch (s) {
      case "VERIFIED_CURRENT_STATE": return "verified";
      case "PARTIAL": return "partial";
      case "UNKNOWN": return "unknown";
    }
  };
  assert.equal(label(v.status), "unknown");
  assert.equal(v.reason, "NOT_EVALUATED");
});

test("replay, verification, finding, plan, job and project types match the API", async () => {
  const { f } = fake({
    "POST /v1/bundles/replay?trusted_key=pk%2B1": () =>
      json({ valid: true, signer: "pk+1", trusted: false, signer_matches_supplied_key: true, case_id: "case_1", finding_reproduced: true,
        reproduced_category: "CONFIRMED_MISMATCH", graph_digest_match: true, files: ["manifest.json"], notes: null }),
    "POST /v1/projects/p/recovery-plans/plan_1/verify-current-state": () =>
      json({ id: "ver_1", project_id: "p", plan_id: "plan_1", status: "VERIFIED_CURRENT_STATE", details: [], snapshot_digest: "sha256:x",
        source_batches: { erp: "batch_1", warehouse: "batch_2" }, created_at: "2026-12-19T11:00:00Z", note: "read-only" }),
    "GET /v1/projects/p/findings/f1": () =>
      json({ id: "f1", project_id: "p", reconciliation_id: "rec_1", category: "CONFIRMED_MISMATCH", status: "OPEN", logical_id: "o:1",
        entity_type: "order", rule_id: "r", rule_version: 2, revision: 1, signature: "sig", severity: "high", superseded: false, finding: {}, created_at: "2026-12-19T11:00:00Z" }),
    "POST /v1/projects/p/findings/f1/recovery-plans": () =>
      json({ id: "plan_1", project_id: "p", finding_ids: ["f1"], case_digest: "sha256:c", precondition_hash: "h", candidates: [], rejected: [], selected: "",
        verdict: "MODEL_ONLY", state: "PROPOSED", expires_at: "2026-12-20T11:00:00Z", created_by: "alice", created_at: "2026-12-19T11:00:00Z",
        live_state_warning: "lab only" }, 201),
    "GET /v1/jobs/job_1": () =>
      json({ id: "job_1", project_id: "p", kind: "ingest", state: "FAILED", attempts: 3, error: "secret env://X is no longer accepted", error_code: "INVALID_INPUT",
        cancel_requested: false, created_by: "alice", created_at: "2026-12-19T11:00:00Z", updated_at: "2026-12-19T11:00:01Z" }),
    "POST /v1/projects": () => json({ id: "p", name: "n", ai_enabled: true, ai_provider: "local", created_by: "alice", created_at: "2026-12-19T11:00:00Z" }, 201),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const r = await c.replay(new Uint8Array([1]), "pk+1");
  // A caller-supplied key is a claim: trusted stays false, the match is reported separately.
  assert.equal(r.trusted, false);
  assert.equal(r.signer_matches_supplied_key, true);
  assert.equal(r.signer, "pk+1");
  assert.equal(r.reproduced_category, "CONFIRMED_MISMATCH");
  assert.deepEqual(r.files, ["manifest.json"]);
  const notes: string[] | null | undefined = r.notes; // Go encodes an empty list as null
  assert.equal(notes, null);
  const v = await c.verifyCurrentState("p", "plan_1");
  const batches: Record<string, string> | undefined = v.source_batches;
  assert.equal(batches?.warehouse, "batch_2");
  const fd = await c.finding("p", "f1");
  const fields: [string, string, number, string, boolean] = [fd.status, fd.entity_type, fd.rule_version, fd.signature, fd.superseded];
  assert.deepEqual(fields, ["OPEN", "order", 2, "sig", false]);
  const plan = await c.proposePlan("p", "f1");
  const planFields: (string | undefined)[] = [plan.case_digest, plan.precondition_hash, plan.live_state_warning, plan.created_by];
  assert.deepEqual(planFields, ["sha256:c", "h", "lab only", "alice"]);
  const j = await c.job("job_1");
  const jobFields: (string | number | boolean | undefined)[] = [j.project_id, j.attempts, j.cancel_requested];
  assert.deepEqual(jobFields, ["p", 3, false]);
  const p = await c.createProject("n");
  assert.equal(p.ai_provider, "local");
});

test("tokens: list, issue narrowed and revoke", async () => {
  const { f, calls } = fake({
    "GET /v1/tokens": () => json({ items: [{ id: "tok_1", subject: "alice", expires_at: "2026-12-27T00:00:00Z", created_at: "2026-12-20T00:00:00Z" }] }),
    "GET /v1/tokens?subject=*": () => json({ items: [{ id: "tok_1", subject: "alice" }, { id: "ses_2", subject: "bob", kind: "session" }] }),
    "POST /v1/tokens": (c) => json({ token: "sf_new", id: "tok_3", expires_at: "2026-12-27T00:00:00Z", ...JSON.parse(String(c.init.body)) }, 201),
    "POST /v1/tokens/tok_1/revoke": () => json({ id: "tok_1", subject: "alice", revoked_at: "2026-12-20T01:00:00Z", revoked_by: "alice" }),
  });
  const c = new Client("http://sf", "sf_t", { fetch: f });
  assert.deepEqual((await c.tokens()).map((t) => t.id), ["tok_1"]);
  assert.deepEqual((await c.tokens("*")).map((t) => t.kind ?? ""), ["", "session"]);
  const issued = await c.issueToken({ scopes: ["read", "ingest"], projects: ["prj_1"], sources: ["src_erp"], ttl_hours: 24 });
  assert.equal(issued.token, "sf_new");
  assert.deepEqual(issued.sources, ["src_erp"]);
  assert.deepEqual(JSON.parse(String(calls[2].init.body)), { scopes: ["read", "ingest"], projects: ["prj_1"], sources: ["src_erp"], ttl_hours: 24 });
  // SF-FR-01: an administrator's token for a project member carries a break-glass reason.
  await c.issueToken({ subject: "alice", reason: "support case SC-12: reproduce a view", ttl_hours: 2 });
  assert.equal(JSON.parse(String(calls[3].init.body)).reason, "support case SC-12: reproduce a view");
  const r = await c.revokeToken("tok_1");
  assert.equal(r.revoked_by, "alice");
  await assert.rejects(c.revokeToken("tok_other"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
});

test("finding export approval, Parquet replay fields and detokenize", async () => {
  const { f, calls } = fake({
    "POST /v1/projects/p/findings/f1/approvals": () => json({ id: "apr_1", decision: "approve", scope: "export" }, 201),
    "POST /v1/projects/p/bundles/detokenize": () => json({ identifiers: { idt_abc: "10482|1" }, unresolved: ["idt_x"] }),
    "POST /v1/bundles/replay": () =>
      json({ valid: true, signer: "pk", trusted: true, case_id: "c", finding_reproduced: true, reproduced_category: "SOURCE_GAP", graph_digest_match: true,
        tables_read: ["events.parquet", "views.parquet"], table_digest_match: true, files: [], notes: null }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  await c.approveFindingExport("p", "f1", { comment: "ok" });
  assert.deepEqual(JSON.parse(String(calls[0].init.body)), { decision: "approve", scope: "export", comment: "ok" });
  const d = await c.detokenize("p", ["idt_abc", "idt_x"]);
  assert.equal(d.identifiers.idt_abc, "10482|1");
  assert.deepEqual(d.unresolved, ["idt_x"]);
  const r = await c.replay(new Uint8Array([1]));
  assert.equal(r.table_digest_match, true);
  assert.deepEqual(r.tables_read, ["events.parquet", "views.parquet"]);
});

test("entity views escape the logical id; resume and review reconciliations", async () => {
  const { f, calls } = fake({
    "GET /v1/projects/p/entities/order_line%3A10482%2F1/views?reconciliation=rec_1": () =>
      json({ logical_id: "order_line:10482/1", entity_type: "order_line", identity: "resolved", reconciliation_id: "rec_1", cutoff: "c", ruleset_id: "rs_1",
        rule_hash: "h", crosswalk_revision: 0, views: [{ source: "erp", present: true, fields: { qty: 2 }, evidence: [] }] }),
    "POST /v1/projects/p/reconciliations/rec_f/resume": () => json({ id: "job_r", state: "QUEUED", kind: "reconcile" }, 202),
    "POST /v1/projects/p/reconciliations/rec_1/review": () => json({ code: "POLICY_DENIED", detail: "reviewer must differ" }, 403),
    "POST /v1/projects/p/reconciliations/rec_2/review": (c) => json({ id: "rec_2", state: "COMPLETED", review: JSON.parse(String(c.init.body)).decision + "ed" }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const v = await c.entityViews("p", "order_line:10482/1", "rec_1");
  assert.equal(v.views[0].source, "erp");
  await assert.rejects(c.entityViews("p", "order_line:missing"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
  assert.ok(calls[1].url.endsWith("/v1/projects/p/entities/order_line%3Amissing/views"));
  const job = await c.resumeReconciliation("p", "rec_f", "k-resume");
  assert.equal(job.id, "job_r");
  assert.equal((calls[2].init.headers as Record<string, string>)["Idempotency-Key"], "k-resume");
  await assert.rejects(c.resumeReconciliation("p", "rec_missing"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
  await assert.rejects(c.reviewReconciliation("p", "rec_1", "accept"), (e: unknown) => e instanceof APIError && e.code === "POLICY_DENIED");
  const r = await c.reviewReconciliation("p", "rec_2", "reject", "totals differ");
  assert.equal(r.review, "rejected");
  assert.deepEqual(JSON.parse(String(calls.at(-1)!.init.body)), { decision: "reject", comment: "totals differ" });
  assert.throws(() => c.reviewReconciliation("p", "rec_2", "approve" as "accept"));
});

test("rule components page with the opaque cursor; propose, approve; plans can be cancelled", async () => {
  const { f, calls } = fake({
    "GET /v1/projects/p/mappings?ruleset=erp%20rules&limit=1": () => json({ items: [{ id: "rs_1", component: "mappings" }], next: "c1_m+/" }),
    "GET /v1/projects/p/mappings?ruleset=erp%20rules&limit=1&cursor=c1_m%2B%2F": () => json({ items: [{ id: "rs_2", component: "mappings" }] }),
    "GET /v1/projects/p/invariants": () => json({ items: [{ id: "rs_1" }], next: "c1_i" }),
    "GET /v1/projects/p/invariants?cursor=c1_i": () => json({ items: [{ id: "rs_2" }] }),
    "GET /v1/projects/p/authorities/rs_1": () => json({ id: "rs_1", component: "authorities", spec: {} }),
    "POST /v1/projects/p/invariants": () => json({ id: "rs_3", component: "invariants", status: "draft" }, 201),
    "POST /v1/projects/p/mappings/rs_3/approve": () => json({ id: "rs_3", component: "mappings", status: "approved" }),
    "POST /v1/projects/p/recovery-plans/plan_1/cancel": (c) => json({ id: "plan_1", state: "CANCELLED", cancel_reason: JSON.parse(String(c.init.body)).reason ?? "" }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const p1 = await c.ruleComponentsPage("p", "mappings", { ruleset: "erp rules", limit: 1 });
  assert.deepEqual(p1.items.map((x) => x.id), ["rs_1"]);
  const p2 = await c.ruleComponentsPage("p", "mappings", { ruleset: "erp rules", limit: 1, cursor: p1.next });
  assert.deepEqual(p2.items.map((x) => x.id), ["rs_2"]);
  assert.equal(p2.next, undefined);
  const inv: string[] = [];
  for await (const x of c.invariants("p")) inv.push(x.id);
  assert.deepEqual(inv, ["rs_1", "rs_2"]);
  assert.equal((await c.ruleComponent("p", "authorities", "rs_1")).component, "authorities");
  const draft = await c.proposeRuleComponent("p", "invariants", { ruleset: "erp", spec: [{ id: "qty" }], base_version: 2 });
  assert.equal(draft.status, "draft");
  assert.deepEqual(JSON.parse(String(calls.at(-1)!.init.body)), { ruleset: "erp", spec: [{ id: "qty" }], base_version: 2 });
  await assert.rejects(c.proposeRuleComponent("p", "mappings", { ruleset: "nope", spec: {} }), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
  assert.equal((await c.approveRuleComponent("p", "mappings", "rs_3")).status, "approved");
  assert.throws(() => c.ruleComponentsPage("p", "rulesets" as "mappings"));
  const plan = await c.cancelPlan("p", "plan_1", "superseded");
  assert.equal(plan.state, "CANCELLED");
  assert.equal(plan.cancel_reason, "superseded");
  await assert.rejects(c.cancelPlan("p", "plan_missing"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
});
