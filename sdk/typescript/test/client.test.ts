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

test("problem+json becomes APIError with stable code", async () => {
  const { f } = fake({
    "POST /v1/projects/p/recovery-plans/plan_1/approvals": () =>
      new Response(JSON.stringify({ code: "POLICY_DENIED", detail: "author cannot approve", request_id: "req_2" }), { status: 403 }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  await assert.rejects(c.approvePlan("p", "plan_1"), (e: unknown) => e instanceof APIError && e.code === "POLICY_DENIED" && e.requestId === "req_2");
  await assert.rejects(c.finding("p", "x"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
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
      json({ id: "ver_1", plan_id: "plan_1", status: "UNKNOWN", details: [], note: "read-only" }),
  });
  const c = new Client("http://sf", "t", { fetch: f });
  const plan = await c.proposePlan("p", "f1");
  assert.deepEqual(plan.finding_ids, ["f1", "f2"]);
  const v = await c.verifyCurrentState("p", "plan_1");
  // Exhaustive over the statuses the API can return; UNKNOWN means no target was evaluated.
  const label = (s: typeof v.status): string => {
    switch (s) {
      case "RESOLVED": return "resolved";
      case "STILL_MISMATCHED": return "still";
      case "INCONCLUSIVE": return "inconclusive";
      case "UNKNOWN": return "unknown";
    }
  };
  assert.equal(label(v.status), "unknown");
});

test("replay, verification, finding, plan, job and project types match the API", async () => {
  const { f } = fake({
    "POST /v1/bundles/replay?trusted_key=pk%2B1": () =>
      json({ valid: true, signer: "pk+1", trusted: false, signer_matches_supplied_key: true, case_id: "case_1", finding_reproduced: true,
        reproduced_category: "CONFIRMED_MISMATCH", graph_digest_match: true, files: ["manifest.json"], notes: null }),
    "POST /v1/projects/p/recovery-plans/plan_1/verify-current-state": () =>
      json({ id: "ver_1", project_id: "p", plan_id: "plan_1", status: "RESOLVED", details: [], snapshot_digest: "sha256:x",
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
  const r = await c.revokeToken("tok_1");
  assert.equal(r.revoked_by, "alice");
  await assert.rejects(c.revokeToken("tok_other"), (e: unknown) => e instanceof APIError && e.code === "NOT_FOUND");
});
