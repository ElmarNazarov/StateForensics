import { test } from "node:test";
import assert from "node:assert/strict";
import { en, ru } from "./dict.ts";
import { CATEGORIES, meta, typedValue, short, findingExportable } from "./status.ts";
import { layout, edgeStrength } from "./timeline.ts";
import { divergenceNodes, linkedRows, type LinkedRow } from "./evidence.ts";
import { ApiError, CSRF_HEADER, closeSession, currentSession, fetchBlob, openSession, sessionInit } from "./http.ts";
import { chainCheck } from "./audit.ts";
import { aiToggleBody } from "./ai.ts";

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
  // Export approvals live on recovery plans, which only CONFIRMED_MISMATCH findings get.
  assert.equal(findingExportable("CONFIRMED_MISMATCH"), true);
  for (const c of Object.keys(CATEGORIES).filter((k) => k !== "CONFIRMED_MISMATCH")) {
    assert.equal(findingExportable(c), false, c);
  }
  assert.equal(findingExportable("SOMETHING_NEW"), false);
  assert.ok(en.exportUnavailable.includes("CONFIRMED_MISMATCH"));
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
