// Cross-surface parity, TypeScript side (SF-T-32): the TypeScript SDK and the official
// TypeScript MCP client (@modelcontextprotocol/sdk) over stdio and Streamable HTTP, driving the
// same scenario as tests/parity/parity_test.go against the same API. Writes
// var/parity/results-ts.json for compare.py. Run through tests/parity/run.sh.
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { Client as MCPClient } from "@modelcontextprotocol/sdk/client/index.js";
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js";
import { StreamableHTTPClientTransport } from "@modelcontextprotocol/sdk/client/streamableHttp.js";
import { APIError, Client } from "../../../sdk/typescript/dist/src/index.js";

const root = resolve(import.meta.dirname, "../../..");
const seed = JSON.parse(readFileSync(resolve(root, "var/parity/seed.json"), "utf8"));
const sc = JSON.parse(readFileSync(resolve(root, "tests/parity/scenario.json"), "utf8"));
const P = seed.project;

const codeOf = (e) => (e instanceof APIError ? e.code : "SDK_ERROR: " + String(e));
const ids = (page) => (page.items ?? []).map((x) => x.id);

// ---------------------------------------------------------------- TypeScript SDK
function tsSurface() {
  const c = (tok) => new Client(seed.api, tok);
  const wrap = async (f) => { try { return [await f(), ""]; } catch (e) { return [undefined, codeOf(e)]; } };
  return {
    name: "ts-sdk",
    async listSources(tok, limit, cursor) {
      const [p, code] = await wrap(() => c(tok).sourcesPage(P, { limit, cursor }));
      return code ? [null, "", code] : [ids(p), p.next ?? "", ""];
    },
    async listProjects(tok, limit, cursor) {
      const [p, code] = await wrap(() => c(tok).projectsPage({ limit, cursor }));
      return code ? [null, "", code] : [ids(p), p.next ?? "", ""];
    },
    async startReconciliation(tok, ruleset, key) {
      const [j, code] = await wrap(() => c(tok).reconcile(P, ruleset, seed.cutoff, key));
      return [j?.id ?? "", j?.kind ?? "", code];
    },
    async getFinding(tok, id) { const [f, code] = await wrap(() => c(tok).finding(P, id)); return [f?.id ?? "", code]; },
    async reconciliationStatus(tok, id) { const [r, code] = await wrap(() => c(tok).reconciliation(P, id)); return [r?.id ?? "", code]; },
    async cancelJob(tok, id) { const [j, code] = await wrap(() => c(tok).cancel(id)); return [j?.id ?? "", code]; },
  };
}

// ---------------------------------------------------------------- official MCP client
// The HTTP transport answers a missing, unknown or revoked token with 401 before any MCP
// message is processed; the TypeScript client reports it as StreamableHTTPError code 401.
const transportCode = (e) => (e?.code === 401 || /\b401\b|unauthori[sz]ed/i.test(String(e?.message ?? e)) ? "UNAUTHENTICATED" : "CONNECT_ERROR: " + String(e?.message ?? e));
const rpcCode = (e) => {
  const m = /^(?:MCP error -?\d+: )?([A-Z][A-Z_]+):/.exec(String(e?.message ?? ""));
  return m ? m[1] : transportCode(e);
};

function mcpSurface(label, makeTransport) {
  const sessions = new Map();
  const failed = new Map();
  async function session(tok) {
    if (sessions.has(tok)) return [sessions.get(tok), ""];
    if (failed.has(tok)) return [null, failed.get(tok)];
    const client = new MCPClient({ name: "parity-ts", version: "1.0.0" });
    try {
      await client.connect(makeTransport(tok));
    } catch (e) {
      failed.set(tok, transportCode(e));
      return [null, failed.get(tok)];
    }
    sessions.set(tok, client);
    return [client, ""];
  }
  async function tool(tok, name, args) {
    const [cs, code] = await session(tok);
    if (code) return [null, code];
    let r;
    try { r = await cs.callTool({ name, arguments: args }); } catch (e) { return [null, rpcCode(e)]; }
    const text = r.content?.[0]?.text ?? "";
    if (r.isError) { try { return [null, JSON.parse(text).error]; } catch { return [null, "MCP_BAD_ERROR"]; } }
    try { return [JSON.parse(text.slice(text.indexOf("\n") + 1)), ""]; } catch { return [null, "MCP_BAD_RESULT"]; }
  }
  return {
    name: label,
    async listSources(tok, limit, cursor) {
      const args = { project: P };
      if (limit) args.limit = limit;
      if (cursor) args.cursor = cursor;
      const [out, code] = await tool(tok, "list_sources", args);
      return code ? [null, "", code] : [ids(out), out.next ?? "", ""];
    },
    async listProjects(tok, _limit, cursor) {
      const [cs, code] = await session(tok);
      if (code) return [null, "", code];
      try {
        const r = await cs.listResources(cursor ? { cursor } : undefined);
        return [r.resources.map((x) => x.uri.replace("stateforensics://projects/", "").replace(/\/summary$/, "")), r.nextCursor ?? "", ""];
      } catch (e) { return [null, "", rpcCode(e)]; }
    },
    async startReconciliation(tok, ruleset, key) {
      const [j, code] = await tool(tok, "start_reconciliation", { project: P, ruleset_id: ruleset, cutoff: seed.cutoff, idempotency_key: key });
      return [j?.id ?? "", j?.kind ?? "", code];
    },
    async getFinding(tok, id) { const [f, code] = await tool(tok, "get_finding", { project: P, finding_id: id }); return [f?.id ?? "", code]; },
    async reconciliationStatus(tok, id) {
      const [r, code] = await tool(tok, "get_reconciliation_status", { project: P, reconciliation_id: id });
      return [r?.reconciliation?.id ?? "", code];
    },
    async cancelJob(tok, id) { const [j, code] = await tool(tok, "cancel_job", { job_id: id }); return [j?.id ?? "", code]; },
    async host(tok) {
      const [cs, code] = await session(tok);
      if (code) return [{ case: "host:connect", surface: label, outcome: code }];
      const tools = (await cs.listTools()).tools.map((t) => t.name).sort();
      const tpl = (await cs.listResourceTemplates()).resourceTemplates.map((t) => t.uriTemplate).sort();
      return [
        { case: "host:server", surface: label, outcome: "ok", value: { name: cs.getServerVersion()?.name } },
        { case: "host:tools", surface: label, outcome: "ok", value: tools },
        { case: "host:templates", surface: label, outcome: "ok", value: tpl },
      ];
    },
    async close() { for (const c of sessions.values()) await c.close().catch(() => {}); },
  };
}

async function run(s, c) {
  const tok = seed.tokens[c.token];
  const r = { case: c.id, surface: s.name };
  const set = (code, value) => (code ? { ...r, outcome: code } : { ...r, outcome: "ok", value });
  const a = c.args ?? {};
  switch (c.op) {
    case "list_sources":
    case "list_projects": {
      const list = (c.op === "list_sources" ? s.listSources : s.listProjects).bind(s);
      let cursor = a.cursor ?? "";
      if (!c.follow) {
        const [got, next, code] = await list(tok, a.limit ?? 0, cursor);
        return set(code, { ids: got, has_next: next !== "" });
      }
      const pages = [];
      for (let i = 0; i < 20; i++) {
        const [got, next, code] = await list(tok, a.limit ?? 0, cursor);
        if (code) return set(code);
        pages.push(got);
        if (!next) return set("", { pages });
        cursor = next;
      }
      return set("PAGINATION_DID_NOT_END");
    }
    case "start_reconciliation": {
      const [id, kind, code] = await s.startReconciliation(tok, seed.rulesets[a.ruleset], a.idempotency_key ?? "");
      return set(code, { job_id: id, kind });
    }
    case "get_finding": { const [id, code] = await s.getFinding(tok, a.id); return set(code, { id }); }
    case "reconciliation_status": { const [id, code] = await s.reconciliationStatus(tok, a.id); return set(code, { id }); }
    case "cancel_job": { const [id, code] = await s.cancelJob(tok, a.id); return set(code, { id }); }
  }
  return set("UNKNOWN_OP");
}

const mcpBin = resolve(root, seed.bin.mcp);
const stdio = mcpSurface("mcp-stdio/ts-client", (tok) => new StdioClientTransport({
  command: mcpBin, args: [], stderr: "ignore",
  env: { SF_SERVER: seed.api, SF_TOKEN: tok, SF_MCP_PAGE_SIZE: String(sc.mcp_page_size), HOME: "/tmp" },
}));
const http = mcpSurface("mcp-http/ts-client", (tok) => new StreamableHTTPClientTransport(new URL(seed.mcp_http), {
  requestInit: { headers: { Authorization: `Bearer ${tok}` } },
  reconnectionOptions: { maxRetries: 0, initialReconnectionDelay: 100, maxReconnectionDelay: 100, reconnectionDelayGrowFactor: 1 },
}));
const surfaces = [tsSurface(), stdio, http];
const results = [];
let failures = 0;
for (const c of sc.cases) {
  for (const s of surfaces) {
    const r = await run(s, c);
    results.push(r);
    if (r.outcome !== c.expect) { failures++; console.error(`${c.id} on ${s.name}: got ${r.outcome}, want ${c.expect}`); }
  }
}
for (const m of [stdio, http]) results.push(...(await m.host(seed.tokens.agent)));
await stdio.close();
await http.close();
writeFileSync(resolve(root, "var/parity/results-ts.json"), JSON.stringify(results, null, 2));
console.log(`ts: ${results.length} results, ${failures} unexpected`);
process.exit(failures ? 1 : 0);
