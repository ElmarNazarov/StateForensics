import { test } from "node:test";
import assert from "node:assert/strict";
import { en, ru } from "./dict.ts";
import { CATEGORIES, meta, typedValue, short, findingExportable } from "./status.ts";
import { layout, edgeStrength } from "./timeline.ts";
import { divergenceNodes, linkedRows, type LinkedRow } from "./evidence.ts";
import { ApiError, CSRF_HEADER, closeSession, currentSession, fetchBlob, idempotencyKey, openSession, queryKeyOf, sessionInit } from "./http.ts";
import { toFlow, EDGE_STYLE, MARK } from "./flow.ts";
import { mappingRows } from "./mapping.ts";
import { chainCheck } from "./audit.ts";
import { aiToggleBody } from "./ai.ts";
import {
  attestBody,
  candidateGroups,
  componentChanges,
  entityViewProblem,
  entityViewsPath,
  planActions,
  runActions,
  externalIdText,
  DISPOSITIONS,
  experimentAllowed,
  experimentApprovalBody,
  gapActions,
  gapReview,
  isRFC3339,
  refusal,
  revisionApprovable,
  scheduleActions,
  scheduleBody,
  scheduleState,
  selfReview,
} from "./review.ts";

test("Russian dictionary has exactly the English keys, none empty", () => {
  assert.deepEqual(Object.keys(ru).sort(), Object.keys(en).sort());
  for (const [k, v] of Object.entries(ru)) assert.ok(v.trim().length > 0, k);
});

test("only CONFIRMED_MISMATCH and MATCHED are verdicts; every status has a non-colour glyph", () => {
  const verdicts = Object.entries(CATEGORIES).filter(([, m]) => m.verdict).map(([k]) => k).sort();
  assert.deepEqual(verdicts, ["CONFIRMED_MISMATCH", "MATCHED"]);
  const glyphs = Object.values(CATEGORIES).map((m) => m.glyph);
  assert.equal(new Set(glyphs).size, glyphs.length, "glyphs distinguish categories without colour");
  assert.equal(meta("category", "SOMETHING_NEW").verdict, false, "unknown values are never verdicts");
});

test("typed values", () => {
  assert.equal(typedValue({ t: "dec", v: "9" }), "9");
  assert.equal(typedValue({ t: "dec", v: "19.5", u: "EUR" }), "19.5 EUR");
  assert.equal(typedValue({ t: "absent" }), "absent");
  assert.equal(short("sha256:0123456789abcdef0123"), "0123456789ab…");
});

// Shapes captured from the events-demo example through the real API.
const timeline = [
  { node: "ev:erp:chg-101", source: "erp", layer: 1, kind: "event" },
  { node: "ev:erp:chg-102", source: "erp", layer: 2, kind: "event" },
  { node: "ev:warehouse:res-2", source: "warehouse", layer: 2, kind: "event" },
  { node: "ev:warehouse:res-3", source: "warehouse", layer: 3, kind: "event" },
];
const graph = {
  nodes: [{ id: "miss:warehouse:1", kind: "missing_event", source: "warehouse", label: "expected reservation" }],
  edges: [
    { src: "ev:erp:chg-101", dst: "ev:erp:chg-102", edge_kind: "offset_contiguous", confidence: "observed" },
    { src: "ev:erp:chg-101", dst: "ev:warehouse:res-2", edge_kind: "explicit_causation", confidence: "observed" },
    { src: "ev:erp:chg-101", dst: "ev:warehouse:res-2", edge_kind: "observed_precedes", confidence: "inferred" },
    { src: "ev:erp:chg-102", dst: "ev:warehouse:res-3", edge_kind: "observed_precedes", confidence: "inferred" },
    { src: "ent:x", dst: "ev:erp:chg-101", edge_kind: "identity", confidence: "observed" },
  ],
};

test("layout keeps the strongest edge per pair and never downgrades causation to 'before'", () => {
  const l = layout(timeline, graph);
  assert.deepEqual(l.lanes.map((x) => x.source), ["erp", "warehouse"]);
  const pair = l.edges.filter((e) => e.src === "ev:erp:chg-101" && e.dst === "ev:warehouse:res-2");
  assert.equal(pair.length, 1);
  assert.equal(pair[0].strength, "causal");
  assert.equal(l.edges.find((e) => e.dst === "ev:warehouse:res-3")?.strength, "temporal");
  assert.ok(!l.edges.some((e) => e.kind === "identity"), "edges to non-timeline nodes are dropped");
});

test("missing events become hollow nodes after the last observed layer", () => {
  const l = layout(timeline, graph);
  const m = l.nodes.find((n) => n.node === "miss:warehouse:1");
  assert.ok(m?.missing);
  const maxObserved = Math.max(...l.nodes.filter((n) => !n.missing).map((n) => n.x));
  assert.ok(m!.x > maxObserved);
  assert.equal(edgeStrength("identity"), null);
});

// SF-FR-20: cycle members have no position in the partial order and flagged entries are marked.
test("layout marks cycle members as unordered and keeps conflict flags of entries", () => {
  const l = layout(
    [
      { node: "ev:a:1", source: "a", layer: 0, kind: "event", ordered: false, conflict_flags: ["cycle"] },
      { node: "ev:a:2", source: "a", layer: 0, kind: "event", ordered: false, conflict_flags: ["cycle"] },
      { node: "ev:b:1", source: "b", layer: 1, kind: "event", conflict_flags: ["clock_conflict"] },
      { node: "ev:b:2", source: "b", layer: 2, kind: "event" },
    ],
    { edges: [{ src: "ev:a:1", dst: "ev:b:1", edge_kind: "explicit_causation", confidence: "observed", conflict_flags: ["clock_conflict"] }] },
  );
  const n = (id: string) => l.nodes.find((x) => x.node === id)!;
  assert.equal(n("ev:a:1").unordered, true);
  assert.equal(n("ev:b:1").unordered, false);
  assert.deepEqual(n("ev:b:1").flags, ["clock_conflict"]);
  assert.deepEqual(n("ev:b:2").flags, []);
  assert.equal(l.edges[0].conflict, true);
});

// SF-FR-21: the divergence point (and what it is incomparable with) is what the timeline marks.
test("divergence nodes: the point plus incomparable candidates; nothing for unknown or none", () => {
  assert.deepEqual(divergenceNodes({ kind: "failure_event", node: "ev:a:1", order: "incomparable", incomparable_with: ["ev:b:1"] }), ["ev:a:1", "ev:b:1"]);
  assert.deepEqual(divergenceNodes({ kind: "failure_event", node: "ev:a:1", order: "single" }), ["ev:a:1"]);
  assert.deepEqual(divergenceNodes({ kind: "unknown", node: null, order: "single" }), []);
  assert.deepEqual(divergenceNodes(null), []);
  assert.deepEqual(divergenceNodes(undefined), []);
});

// SF-FR-24: linked impact counts are a lower bound unless the engine says the linkage is complete.
test("linked impact rows never present an incomplete linkage as a total", () => {
  const inc = linkedRows({ anchors: [], linked_count: 3, affected_count: 1, uncertain_count: 2, complete: false, statement: "" });
  assert.deepEqual(inc.map((r: LinkedRow) => [r.status, r.count]), [["linked", 3], ["affected", 1], ["uncertain", 2]]);
  assert.ok(inc.every((r: LinkedRow) => r.atLeast), "incomplete linkage is a lower bound");
  const done = linkedRows({ anchors: [], linked_count: 2, affected_count: 2, unaffected_count: 0, complete: true, statement: "" });
  assert.deepEqual(done.map((r: LinkedRow) => [r.status, r.count]), [["linked", 2], ["affected", 2], ["unaffected", 0]]);
  assert.ok(done.every((r: LinkedRow) => !r.atLeast));
  assert.deepEqual(linkedRows(undefined), []);
});

// SF-FR-19: producer -> consumer and business change -> outbox links are explicit causation;
// membership in a correlation group, trace or handler orders nothing and is not drawn.
test("producer/consumer and outbox edges are causal; membership edges are not drawn", () => {
  assert.equal(edgeStrength("producer_consumer"), "causal");
  assert.equal(edgeStrength("outbox"), "causal");
  for (const k of ["correlation", "trace_member", "handled_by"]) assert.equal(edgeStrength(k), null, k);
});

// The audit hash chain is global (all projects share one sequence); a project view only
// sees its own entries, so a link can be checked only where the sequence is contiguous.
test("audit chain: only globally consecutive entries are checked; gaps are not called breaks", () => {
  const items = [
    { seq: 3, hash: "h3", prev_hash: "h2" },
    { seq: 4, hash: "h4", prev_hash: "h3" },
    { seq: 7, hash: "h7", prev_hash: "h6" }, // seq 5-6 belong to another project or _global
    { seq: 8, hash: "h8", prev_hash: "tampered" },
  ];
  const c = chainCheck(items);
  assert.deepEqual([...c.broken], [8]);
  assert.deepEqual([...c.unverifiable], [7]);
  assert.equal(c.broken.has(7), false, "a gap from another project's entries is not a tamper alarm");
});

test("AI toggle always sends a provider the API accepts", () => {
  assert.deepEqual(aiToggleBody({ ai_enabled: false }), { enabled: true, provider: "local" });
  assert.deepEqual(aiToggleBody({ ai_enabled: false, ai_provider: "off" }), { enabled: true, provider: "local" });
  assert.deepEqual(aiToggleBody({ ai_enabled: false, ai_provider: "anthropic" }), { enabled: true, provider: "anthropic" });
  assert.deepEqual(aiToggleBody({ ai_enabled: true, ai_provider: "openai" }), { enabled: false, provider: "off" });
  assert.deepEqual(aiToggleBody({ ai_enabled: false, ai_provider: "bogus" }), { enabled: true, provider: "local" });
});

test("bundle download uses the API base, sends the token and surfaces HTTP errors", async () => {
  const seen: { url: string; init: RequestInit }[] = [];
  const ok = (async (url: string | URL, init: RequestInit = {}) => {
    seen.push({ url: String(url), init });
    return new Response(new Uint8Array([80, 75, 3, 4]), { status: 200, headers: { "content-type": "application/zip" } });
  }) as typeof fetch;
  const blob = await fetchBlob("/v1/projects/p/bundles/b1/download", "sf_t", ok, "http://api:8080");
  assert.equal(blob.size, 4);
  assert.equal(seen[0].url, "http://api:8080/v1/projects/p/bundles/b1/download");
  assert.equal((seen[0].init.headers as Record<string, string>).Authorization, "Bearer sf_t");
  const gone = (async () =>
    new Response(JSON.stringify({ code: "NOT_FOUND", detail: "bundle expired", request_id: "req_9" }), {
      status: 404,
      headers: { "content-type": "application/problem+json" },
    })) as typeof fetch;
  await assert.rejects(fetchBlob("/v1/x", "t", gone, ""), (e: unknown) => e instanceof ApiError && e.code === "NOT_FOUND" && e.requestId === "req_9");
  const html = (async () => new Response("<html>bad gateway</html>", { status: 502, statusText: "Bad Gateway" })) as typeof fetch;
  await assert.rejects(fetchBlob("/v1/x", "t", html, ""), (e: unknown) => e instanceof ApiError && e.status === 502);
});

test("finding-level export is offered only where an export approval can exist", () => {
  // A finding-scoped export approval exists for every category that describes a case;
  // MATCHED and INFRA_ERROR are not cases and get none.
  for (const c of Object.keys(CATEGORIES)) {
    assert.equal(findingExportable(c), c !== "MATCHED" && c !== "INFRA_ERROR", c);
  }
  assert.equal(findingExportable("SOMETHING_NEW"), false);
  assert.ok(en.exportUnavailable.includes("MATCHED") && en.exportUnavailable.includes("INFRA_ERROR"));
});

// §17.2 / SF-FR-39: the console exchanges a personal token once for an HttpOnly session
// cookie, never stores a bearer token, and sends the CSRF token only on writes.
test("browser session: token used once, cookie credentials, CSRF on writes only", async () => {
  const seen: { url: string; init: RequestInit }[] = [];
  const f = (async (url: string | URL, init: RequestInit = {}) => {
    seen.push({ url: String(url), init });
    if (String(url).endsWith("/v1/sessions") && init.method === "POST")
      return new Response(JSON.stringify({ id: "ses_1", subject: "alice", expires_at: "2026-12-20T20:00:00Z", csrf_token: "c1" }), { status: 201 });
    if (String(url).endsWith("/v1/sessions/current") && init.method === "GET") return new Response(JSON.stringify({ code: "NOT_FOUND" }), { status: 404 });
    return new Response("{}", { status: 200 });
  }) as typeof fetch;
  const s = await openSession("sf_personal", f, "");
  assert.equal(s.csrf_token, "c1");
  assert.equal((seen[0].init.headers as Record<string, string>).Authorization, "Bearer sf_personal");
  assert.equal(seen[0].init.credentials, "same-origin");
  assert.equal(await currentSession(f, ""), null);
  await closeSession("c1", f, "");
  const del = seen[seen.length - 1].init;
  assert.equal(del.method, "DELETE");
  assert.equal((del.headers as Record<string, string>)[CSRF_HEADER], "c1");
  const get = sessionInit("GET", "c1");
  const post = sessionInit("POST", "c1", { name: "x" });
  assert.equal((get.headers as Record<string, string>)[CSRF_HEADER], undefined, "no CSRF token on reads");
  assert.equal((post.headers as Record<string, string>)[CSRF_HEADER], "c1");
  for (const i of [get, post]) {
    assert.equal(i.credentials, "same-origin");
    assert.equal((i.headers as Record<string, string>).Authorization, undefined, "no bearer token from the console");
  }
  // A global administrator token is refused by the server: the error surfaces as a 403.
  const refuse = (async () =>
    new Response(JSON.stringify({ code: "POLICY_DENIED", detail: "global administrator tokens cannot open browser sessions" }), { status: 403 })) as typeof fetch;
  await assert.rejects(openSession("sf_admin", refuse, ""), (e: unknown) => e instanceof ApiError && e.status === 403 && e.code === "POLICY_DENIED");
  // Downloads use the cookie when no token is given.
  const dl: RequestInit[] = [];
  const ok = (async (_u: string | URL, init: RequestInit = {}) => {
    dl.push(init);
    return new Response(new Uint8Array([1]), { status: 200 });
  }) as typeof fetch;
  await fetchBlob("/v1/x", "", ok, "");
  assert.equal(dl[0].credentials, "same-origin");
  assert.equal((dl[0].headers as Record<string, string>).Authorization, undefined);
});

test("query keys follow the resource path, so invalidating a case refreshes its graph and timeline", () => {
  const parent = queryKeyOf("/v1/projects/p%2F1/findings/f1");
  const child = queryKeyOf("/v1/projects/p%2F1/findings/f1/graph");
  assert.deepEqual(parent, ["v1", "projects", "p%2F1", "findings", "f1"]);
  assert.deepEqual(child.slice(0, parent.length), parent, "a sub-resource key starts with its parent's key");
  // Query strings are part of the key but order-insensitive.
  assert.deepEqual(queryKeyOf("/v1/x?b=2&a=1"), queryKeyOf("/v1/x?a=1&b=2"));
  assert.notDeepEqual(queryKeyOf("/v1/x?a=1"), queryKeyOf("/v1/x?a=2"));
  assert.notDeepEqual(queryKeyOf("/v1/projects/p/findings/f1"), queryKeyOf("/v1/projects/p/findings/f10"));
});

test("evidence graph: edge strength is carried by line style and width, never by colour alone", () => {
  const styles = Object.values(EDGE_STYLE).map((s) => `${s.dash ?? "solid"}/${s.width}`);
  assert.equal(new Set(styles).size, styles.length, "every strength has a distinct dash/width pair");
  const f = toFlow(layout(timeline, graph), { highlight: ["ev:erp:chg-101"], focus: null });
  const causal = f.edges.find((e) => e.source === "ev:erp:chg-101" && e.target === "ev:warehouse:res-2");
  assert.equal(causal?.data.strength, "causal");
  assert.equal(causal?.style.strokeDasharray, undefined, "causation is a solid line");
  const before = f.edges.find((e) => e.target === "ev:warehouse:res-3");
  assert.equal(before?.style.strokeDasharray, EDGE_STYLE.temporal.dash, "mere 'before' is dashed");
  const events = f.nodes.filter((n) => n.type === "event");
  assert.equal(events.length, 5);
  const missing = events.find((n) => n.id === "miss:warehouse:1");
  assert.ok(missing?.data.missing, "missing events stay first-class nodes");
  assert.match(missing!.data.label, /expected reservation/);
  assert.ok(events.find((n) => n.id === "ev:erp:chg-101")?.data.evidence, "evidence nodes are marked in data, not only styled");
  const lanes = f.nodes.filter((n) => n.type === "lane").map((n) => n.data.label);
  assert.deepEqual(lanes, ["erp", "warehouse"]);
  for (const n of f.nodes) assert.equal(n.draggable, false, "the graph is a read-only view");
});

test("evidence graph: event nodes declare their handles, so edges never wait for a DOM measurement", () => {
  // @xyflow/react draws an edge only when both end nodes have handle bounds. Measured bounds
  // are lost when the node objects are replaced right after mounting (the hypotheses or a
  // refetch arriving), which left the graph without edges; declared handles always count.
  const f = toFlow(layout(timeline, graph), { highlight: [], focus: null });
  const events = f.nodes.filter((n) => n.type === "event");
  assert.ok(events.length > 0);
  for (const n of events) {
    const handles = n.handles ?? [];
    const target = handles.find((h) => h.type === "target");
    const source = handles.find((h) => h.type === "source");
    assert.ok(target && source, `${n.id} declares a target and a source handle`);
    assert.equal(target.position, "left");
    assert.equal(source.position, "right");
    // Same boxes as the rendered 1 px handles centred on the marker's left and right edges.
    assert.deepEqual({ x: target.x, y: target.y, width: target.width, height: target.height }, { x: -0.5, y: MARK / 2 - 0.5, width: 1, height: 1 });
    assert.deepEqual({ x: source.x, y: source.y, width: source.width, height: source.height }, { x: MARK - 0.5, y: MARK / 2 - 0.5, width: 1, height: 1 });
  }
  for (const n of f.nodes.filter((n) => n.type === "lane")) assert.equal(n.handles, undefined, "lanes take no edges");
  for (const e of f.edges) assert.ok(events.some((n) => n.id === e.source) && events.some((n) => n.id === e.target), `edge ${e.id} joins two event nodes`);
});

test("evidence graph focus dims unrelated nodes and edges but keeps neighbours", () => {
  const f = toFlow(layout(timeline, graph), { highlight: [], focus: "ev:erp:chg-101" });
  const byId = new Map(f.nodes.map((n) => [n.id, n]));
  assert.equal(byId.get("ev:erp:chg-101")?.data.pressed, true);
  assert.equal(byId.get("ev:warehouse:res-2")?.data.dim, false, "a direct neighbour stays visible");
  assert.equal(byId.get("ev:warehouse:res-3")?.data.dim, true);
  assert.ok(f.edges.filter((e) => e.source !== "ev:erp:chg-101" && e.target !== "ev:erp:chg-101").every((e) => e.className.includes("is-dim")));
});

test("rule-set mapping lists every canonical field per source, including same-name keys", () => {
  const spec = {
    entityTypes: {
      order_line: {
        key: ["order_no", "line"],
        sources: {
          erp: { entityType: "order_line", fieldMap: { quantity: "qty" } },
          warehouse: { entityType: "reservation", fieldMap: { order_no: "external_order_id", line: "line_no", reserved: "reserved_qty" } },
        },
      },
    },
  };
  const rows = mappingRows(spec);
  const wh = rows.filter((r) => r.source === "warehouse").map((r) => `${r.canonical}<-${r.sourceField}`);
  assert.deepEqual(wh, ["order_no<-external_order_id", "line<-line_no", "reserved<-reserved_qty"]);
  const erp = rows.filter((r) => r.source === "erp");
  assert.deepEqual(erp.map((r) => `${r.canonical}<-${r.sourceField}`), ["order_no<-order_no", "line<-line", "quantity<-qty"]);
  assert.ok(erp.find((r) => r.canonical === "order_no")?.key && erp.find((r) => r.canonical === "order_no")?.sameName);
  assert.equal(rows.find((r) => r.source === "warehouse")?.sourceEntityType, "reservation");
  assert.deepEqual(mappingRows({}), []);
  assert.deepEqual(mappingRows(null), []);
});

test("idempotency keys work outside secure contexts (no crypto.randomUUID over plain HTTP)", () => {
  const insecure = { getRandomValues: <T extends ArrayBufferView | null>(a: T) => globalThis.crypto.getRandomValues(a as Uint8Array) as unknown as T };
  const a = idempotencyKey(insecure as unknown as Crypto);
  const b = idempotencyKey(insecure as unknown as Crypto);
  assert.match(a, /^web-[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/);
  assert.notEqual(a, b);
  assert.match(idempotencyKey(), /^web-/);
});

test("evidence graph marks the divergence point, unordered and flagged entries in data", () => {
  const f = toFlow(layout(timeline, graph), { highlight: [], focus: null, divergence: ["ev:warehouse:res-2"] });
  const ev = f.nodes.filter((n) => n.type === "event");
  const d = ev.find((n) => n.id === "ev:warehouse:res-2");
  assert.equal(d?.data.divergence, true);
  assert.ok(ev.filter((n) => n.id !== "ev:warehouse:res-2").every((n) => n.data.divergence === false));
  for (const n of ev) {
    assert.equal(typeof n.data.unordered, "boolean");
    assert.ok(Array.isArray(n.data.flags));
  }
});

// SF-FR-33 / SF-T-31: review and approval flows in the console match the API and CLI.

test("four-eyes refusals are recognised from the server's problem, never guessed", () => {
  const four = [
    { status: 403, code: "POLICY_DENIED", detail: "reviewer must differ from the author" },
    { status: 403, code: "POLICY_DENIED", detail: "schedule approver must differ from its creator" },
    { status: 403, code: "POLICY_DENIED", detail: "a source revision must be approved by a member other than its author" },
    { status: 403, code: "POLICY_DENIED", detail: "source approval must come from a member other than its registrant" },
    { status: 403, code: "APPROVAL_REQUIRED", detail: "four eyes: the attestation must be approved by a different subject than its requester" },
  ];
  for (const p of four) assert.equal(refusal(p), "four_eyes", p.detail);
  assert.equal(refusal({ status: 403, code: "PERMISSION_DENIED", detail: "role reviewer may not source.approve" }), null, "a missing role is not four eyes");
  assert.equal(refusal({ status: 403, code: "POLICY_DENIED", detail: "source is revoked" }), null);
  assert.equal(refusal({ status: 409, code: "CONFLICT", detail: "candidate already rejected" }), "conflict");
  assert.equal(refusal({ status: 400, code: "UNSUPPORTED", detail: "lab profile compose-demo@1 has no typed fault that tests hypothesis timing_only" }), "unsupported");
  assert.equal(refusal({ status: 500, code: "INTERNAL_ERROR", detail: "x" }), null);
  assert.equal(selfReview("alice", "alice"), true);
  assert.equal(selfReview("alice", "bob"), false);
  assert.equal(selfReview("", ""), false, "an unknown actor is not a self-review");
});

test("schedule state and actions: only pending or suspended schedules can be approved; revoked is final", () => {
  const s = { approved: false, revoked: false, runs_used: 0, budget_runs: 3 };
  assert.equal(scheduleState(s), "pending");
  assert.deepEqual(scheduleActions(s), { approve: true, revoke: true });
  assert.equal(scheduleState({ ...s, approved: true }), "approved");
  assert.deepEqual(scheduleActions({ ...s, approved: true }), { approve: false, revoke: true });
  assert.equal(scheduleState({ ...s, approved: true, runs_used: 3 }), "exhausted");
  assert.equal(scheduleState({ ...s, approved: true, suspended: true }), "suspended");
  assert.deepEqual(scheduleActions({ ...s, approved: true, suspended: true }), { approve: true, revoke: true });
  assert.deepEqual(scheduleActions({ ...s, approved: true, revoked: true }), { approve: false, revoke: false });
  assert.deepEqual(scheduleBody("rs_1", "60", "24").body, { ruleset_id: "rs_1", interval_seconds: 3600, budget_runs: 24 });
  assert.deepEqual(scheduleBody("", "0", "0").errors, ["ruleset_id", "interval_seconds", "budget_runs"]);
  assert.deepEqual(scheduleBody("rs_1", "44641", "1").errors, ["interval_seconds"], "at most 31 days");
  assert.deepEqual(scheduleBody("rs_1", "1.5", "100001").errors, ["interval_seconds", "budget_runs"]);
});

test("gap review: an attested loss is never shown as closed, and only a pending request can be approved", () => {
  const open = { resolved: false };
  assert.equal(gapReview(open), "open");
  assert.deepEqual(gapActions(open), { request: true, approve: false, close: true });
  const requested = { resolved: false, attestation: { requested_by: "owner" } };
  assert.equal(gapReview(requested), "attestation_requested");
  assert.deepEqual(gapActions(requested), { request: true, approve: true, close: true });
  const accepted = { resolved: true, attestation: { requested_by: "owner", approved_by: "admin", approved_at: "2026-12-20T00:00:00Z" } };
  assert.equal(gapReview(accepted), "accepted_loss", "resolved by attestation is an accepted loss, not a closed gap");
  assert.deepEqual(gapActions(accepted), { request: false, approve: false, close: false });
  assert.equal(gapReview({ resolved: true, closed_at: "2026-12-20T00:00:00Z" }), "closed");
});

test("attestation body: evidence and an RFC 3339 loss window are required", () => {
  assert.ok(isRFC3339("2026-12-19T12:00:00Z"));
  assert.ok(isRFC3339("2026-12-19T12:00:00.5+03:00"));
  assert.ok(!isRFC3339("2026-12-19 12:00"));
  assert.ok(!isRFC3339("2026-13-45T99:00:00Z"));
  assert.deepEqual(attestBody({ evidence: " ", lossFrom: "yesterday" }).errors, ["evidence", "loss_from"]);
  assert.deepEqual(attestBody({ evidence: "e", lossFrom: "2026-12-19T12:00:00Z", lossTo: "2026-12-18T12:00:00Z" }).errors, ["loss_to"]);
  assert.deepEqual(attestBody({ evidence: " ticket 42 ", note: " ", lossFrom: "2026-12-19T12:00:00Z", lossTo: "" }).body, {
    evidence: "ticket 42",
    loss_from: "2026-12-19T12:00:00Z",
  });
  assert.deepEqual(attestBody({ evidence: "e", note: "n", lossFrom: "2026-12-19T12:00:00Z", lossTo: "2026-12-20T00:00:00Z" }).body, {
    evidence: "e",
    loss_from: "2026-12-19T12:00:00Z",
    loss_to: "2026-12-20T00:00:00Z",
    note: "n",
  });
});

test("match candidates: pending ones grouped per unresolved record, best score first; decided ones leave the queue", () => {
  const c = (id: string, ref: string, lid: string, score: number, decision = "pending") => ({
    id,
    record_ref: ref,
    source: ref.split(":")[0],
    external_id: ref.split(":")[1],
    entity_type: "order_line",
    logical_id: lid,
    score,
    decision,
  });
  const groups = candidateGroups([
    c("m1", "warehouse:so-501", "order_line:SO-502|1", 0.96),
    c("m2", "warehouse:so-501", "order_line:SO-501|1", 1),
    c("m3", "erp:X-1", "order_line:X-1|1", 0.95, "rejected"),
    c("m4", "erp:A-1", "order_line:A-1|1", 0.91),
  ]);
  assert.deepEqual(
    groups.map((g) => [g.source, g.externalId, g.candidates.map((x) => x.id)]),
    [
      ["erp", "A-1", ["m4"]],
      ["warehouse", "so-501", ["m2", "m1"]],
    ],
  );
});

test("composite external ids are shown with a visible separator", () => {
  assert.equal(externalIdText("so-501" + String.fromCharCode(31) + "1"), "so-501 · 1");
  assert.equal(externalIdText("X-1"), "X-1");
});

test("finding review: the API's dispositions; experiments only for mismatches", () => {
  assert.deepEqual([...DISPOSITIONS], ["confirmed", "false_positive", "expected_difference", "needs_rule_change", "acknowledged"]);
  assert.equal(experimentAllowed("CONFIRMED_MISMATCH"), true);
  assert.equal(experimentAllowed("POSSIBLE_MISMATCH"), true);
  assert.equal(experimentAllowed("SOURCE_GAP"), false);
  assert.deepEqual(experimentApprovalBody("timing_only", "reject", " no "), { hypothesis_kind: "timing_only", decision: "reject", comment: "no" });
  assert.equal(revisionApprovable({ status: "proposed" }), true);
  assert.equal(revisionApprovable({ status: "superseded" }), false);
});

test("run review is offered once for completed runs; resume only for failed or cancelled runs", () => {
  assert.deepEqual(runActions({ state: "COMPLETED" }), { review: true, resume: false });
  assert.deepEqual(runActions({ state: "COMPLETED", review: "accepted" }), { review: false, resume: false }, "a review is final");
  assert.deepEqual(runActions({ state: "FAILED" }), { review: false, resume: true });
  assert.deepEqual(runActions({ state: "CANCELLED" }), { review: false, resume: true });
  assert.deepEqual(runActions({ state: "RUNNING" }), { review: false, resume: false });
});

test("a cancelled plan is terminal: no approval, rehearsal or second cancel", () => {
  assert.deepEqual(planActions({ state: "PROPOSED" }), { approve: true, rehearse: false, cancel: true });
  assert.deepEqual(planActions({ state: "APPROVED_FOR_LAB", approved_by: "r" }), { approve: false, rehearse: true, cancel: true });
  assert.deepEqual(planActions({ state: "CANCELLED", approved_by: "r" }), { approve: false, rehearse: false, cancel: false });
});

test("entity views: missing and irreproducible views are named, the logical id is one path segment", () => {
  assert.equal(entityViewProblem({ status: 404, code: "NOT_FOUND", detail: "not found" }), "not_found");
  assert.equal(entityViewProblem({ status: 409, code: "INCONCLUSIVE", detail: "inputs changed" }), "inconclusive");
  assert.equal(entityViewProblem({ status: 409, code: "CONFLICT", detail: "run is FAILED" }), "not_completed");
  assert.equal(entityViewProblem({ status: 500, code: "INTERNAL_ERROR", detail: "x" }), null);
  assert.equal(entityViewsPath("prj 1", "order_line:10482|1", "rec_1"), "/v1/projects/prj%201/entities/order_line%3A10482%7C1/views?reconciliation=rec_1");
  assert.equal(entityViewsPath("p", "a:b/c"), "/v1/projects/p/entities/a%3Ab%2Fc/views");
});

test("rule components: each version is marked first, changed or same against the previous one", () => {
  const out = componentChanges([
    { version: 3, hash: "h2" },
    { version: 1, hash: "h1" },
    { version: 2, hash: "h1" },
  ]);
  assert.deepEqual(
    out.map((c) => [c.version, c.change]),
    [
      [1, "first"],
      [2, "same"],
      [3, "changed"],
    ],
  );
});

test("every review string exists in both languages", () => {
  for (const k of ["reviewRun", "resumeRun", "cancelPlan", "entityAcrossSources", "ruleComponents", "fourEyesRefusal", "conflictRefusal", "identityReview", "schedules", "acceptedLoss", "specRevisions", "experiments", "findingReview"] as const) {
    assert.ok(en[k] && ru[k], k);
  }
});
