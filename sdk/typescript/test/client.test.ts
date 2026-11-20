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
