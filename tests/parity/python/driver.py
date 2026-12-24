"""Cross-surface parity, Python side (SF-T-32): the Python SDK and the official Python MCP
client (package `mcp`) over stdio and Streamable HTTP, driving the same scenario as
tests/parity/parity_test.go against the same API. Writes var/parity/results-py.json for
compare.py. Run through tests/parity/run.sh."""
from __future__ import annotations

import asyncio
import json
import pathlib
import re
import sys
from urllib.parse import quote

ROOT = pathlib.Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT / "sdk" / "python" / "src"))
sys.path.insert(1, str(ROOT / "var" / "parity" / "pydeps"))  # official MCP client, installed by run.sh

from mcp import ClientSession, StdioServerParameters, types  # noqa: E402
from mcp.client.stdio import stdio_client  # noqa: E402
from mcp.client.streamable_http import create_mcp_http_client, streamable_http_client  # noqa: E402

from stateforensics import APIError, Client  # noqa: E402

SEED = json.loads((ROOT / "var" / "parity" / "seed.json").read_text(encoding="utf-8"))
SC = json.loads((ROOT / "tests" / "parity" / "scenario.json").read_text(encoding="utf-8"))
P = SEED["project"]


def ids(page: dict) -> list[str]:
    return [x.get("id", "") for x in page.get("items", [])]


def normalise(case: dict, surface: str, code: str, value=None) -> dict:
    r = {"case": case["id"], "surface": surface}
    return {**r, "outcome": code} if code else {**r, "outcome": "ok", "value": value}


# ---------------------------------------------------------------- Python SDK (synchronous)
class PySDK:
    name = "py-sdk"

    def _c(self, tok: str) -> Client:
        return Client(SEED["api"], tok)

    @staticmethod
    def _wrap(f):
        try:
            return f(), ""
        except APIError as e:
            return None, e.code

    def list_sources(self, tok, limit, cursor):
        p, code = self._wrap(lambda: self._c(tok).sources_page(P, limit=limit, cursor=cursor))
        return (None, "", code) if code else (ids(p), p.get("next", ""), "")

    def list_projects(self, tok, limit, cursor):
        p, code = self._wrap(lambda: self._c(tok).projects_page(limit=limit, cursor=cursor))
        return (None, "", code) if code else (ids(p), p.get("next", ""), "")

    def start_reconciliation(self, tok, ruleset, key):
        j, code = self._wrap(lambda: self._c(tok).reconcile(P, ruleset, cutoff=SEED["cutoff"], idempotency_key=key))
        return (j.id if j else ""), (j.kind if j else ""), code

    def get_finding(self, tok, fid):
        f, code = self._wrap(lambda: self._c(tok).finding(P, fid))
        return (f or {}).get("id", ""), code

    def reconciliation_status(self, tok, rid):
        r, code = self._wrap(lambda: self._c(tok).reconciliation(P, rid))
        return (r or {}).get("id", ""), code

    def cancel_job(self, tok, jid):
        j, code = self._wrap(lambda: self._c(tok).cancel(jid))
        return (j.id if j else ""), code

    def list_rule_components(self, tok, component, limit, cursor):
        p, code = self._wrap(lambda: self._c(tok).rule_components_page(P, component, limit=limit, cursor=cursor))
        return (None, "", code) if code else (ids(p), p.get("next", ""), "")

    def entity_views(self, tok, entity):
        v, code = self._wrap(lambda: self._c(tok).entity_views(P, entity))
        return (v or {}).get("logical_id", ""), code

    def resume_reconciliation(self, tok, rid, key):
        j, code = self._wrap(lambda: self._c(tok).resume_reconciliation(P, rid, idempotency_key=key))
        return (j.id if j else ""), code

    def review_reconciliation(self, tok, rid, decision, comment):
        r, code = self._wrap(lambda: self._c(tok).review_reconciliation(P, rid, decision, comment=comment))
        return (r or {}).get("id", ""), code

    def cancel_plan(self, tok, pid, reason):
        p, code = self._wrap(lambda: self._c(tok).cancel_plan(P, pid, reason=reason))
        return (p or {}).get("id", ""), code


def is_mcp(surface: str) -> bool:
    return surface.startswith("mcp-")


def applies_to(case: dict, surface: str) -> bool:
    """Writes marked non-mcp have no MCP tool by design and run on non-MCP surfaces only."""
    return case.get("surfaces") != "non-mcp" or not is_mcp(surface)


def rule_components_value(case: dict, surface: str, pages) -> tuple[str, dict | None]:
    """Full id list of a list_rule_components case (non-MCP pages must respect the page size)."""
    limit = case.get("args", {}).get("limit", 0)
    flat: list[str] = []
    for got in pages:
        if limit and len(got) > limit and not is_mcp(surface):
            return "PAGE_LIMIT_EXCEEDED", None
        flat.extend(got)
    return "", {"ids": flat}


def run_case(s, case: dict) -> dict:
    tok, a = SEED["tokens"][case["token"]], case.get("args", {})
    op = case["op"]
    if op in ("list_sources", "list_projects"):
        lst = s.list_sources if op == "list_sources" else s.list_projects
        cursor = a.get("cursor", "")
        if not case.get("follow"):
            got, nxt, code = lst(tok, a.get("limit", 0), cursor)
            return normalise(case, s.name, code, {"ids": got, "has_next": nxt != ""})
        pages = []
        for _ in range(20):
            got, nxt, code = lst(tok, a.get("limit", 0), cursor)
            if code:
                return normalise(case, s.name, code)
            pages.append(got)
            if not nxt:
                return normalise(case, s.name, "", {"pages": pages})
            cursor = nxt
        return normalise(case, s.name, "PAGINATION_DID_NOT_END")
    if op == "start_reconciliation":
        jid, kind, code = s.start_reconciliation(tok, SEED["rulesets"][a["ruleset"]], a.get("idempotency_key", ""))
        return normalise(case, s.name, code, {"job_id": jid, "kind": kind})
    if op == "list_rule_components":
        cursor, pages = a.get("cursor", ""), []
        for _ in range(20):
            got, nxt, code = s.list_rule_components(tok, a["component"], a.get("limit", 0), cursor)
            if code:
                return normalise(case, s.name, code)
            pages.append(got)
            if not nxt:
                code, value = rule_components_value(case, s.name, pages)
                return normalise(case, s.name, code, value)
            cursor = nxt
        return normalise(case, s.name, "PAGINATION_DID_NOT_END")
    if op == "entity_views":
        got, code = s.entity_views(tok, a["entity"])
        return normalise(case, s.name, code, {"logical_id": got})
    if op == "resume_reconciliation":
        got, code = s.resume_reconciliation(tok, a["id"], a.get("idempotency_key", ""))
        return normalise(case, s.name, code, {"job_id": got})
    if op == "review_reconciliation":
        got, code = s.review_reconciliation(tok, a["id"], a["decision"], a.get("comment", ""))
        return normalise(case, s.name, code, {"id": got})
    if op == "cancel_plan":
        got, code = s.cancel_plan(tok, a["id"], a.get("reason", ""))
        return normalise(case, s.name, code, {"id": got})
    fn = {"get_finding": s.get_finding, "reconciliation_status": s.reconciliation_status, "cancel_job": s.cancel_job}.get(op)
    if fn is None:
        return normalise(case, s.name, "UNKNOWN_OP")
    got, code = fn(tok, a["id"])
    return normalise(case, s.name, code, {"id": got})


# ---------------------------------------------------------------- official MCP client (async)
CODE = re.compile(r"^([A-Z][A-Z_]+):")
# resources/read of an unknown resource: -32602 (current MCP specification), -32002 (earlier revisions).
RESOURCE_NOT_FOUND = (-32602, -32002)


def leaf_messages(e: BaseException) -> list[str]:
    if isinstance(e, BaseExceptionGroup):
        return [m for x in e.exceptions for m in leaf_messages(x)]
    return [f"{type(e).__name__}: {e}"]


# HTTP statuses seen by the HTTP transport, per token: the Python client reports a 401 without
# a JSON-RPC body only as a generic error, so the status is read from the HTTP client itself
# (as a host does to decide that it must authenticate).
HTTP_401: set[str] = set()


def transport_code(e: BaseException, tok: str = "") -> str:
    msgs = leaf_messages(e)
    if tok in HTTP_401 or any("401" in m or "nauthori" in m for m in msgs):
        return "UNAUTHENTICATED"
    return "CONNECT_ERROR: " + "; ".join(msgs)


def rpc_code(e: BaseException, tok: str = "") -> str:
    msg = getattr(getattr(e, "error", None), "message", None) or str(e)
    m = CODE.match(msg)
    if m:
        return m.group(1)
    if getattr(getattr(e, "error", None), "code", None) in RESOURCE_NOT_FOUND and "not found" in msg.lower():
        return "NOT_FOUND"
    return transport_code(e, tok)


class MCPOps:
    """Scenario operations over one connected MCP session."""

    def __init__(self, name: str, session: ClientSession, init: types.InitializeResult):
        self.name, self.s, self.init = name, session, init

    async def tool(self, name: str, args: dict):
        try:
            r = await self.s.call_tool(name, args)
        except Exception as e:  # noqa: BLE001 - mapped to a stable code
            return None, rpc_code(e)
        text = r.content[0].text if r.content else ""
        if r.is_error:
            try:
                return None, json.loads(text)["error"]
            except (ValueError, KeyError):
                return None, "MCP_BAD_ERROR"
        try:
            return json.loads(text.split("\n", 1)[1]), ""
        except (ValueError, IndexError):
            return None, "MCP_BAD_RESULT"

    async def list_sources(self, tok, limit, cursor):
        args = {"project": P}
        if limit:
            args["limit"] = limit
        if cursor:
            args["cursor"] = cursor
        out, code = await self.tool("list_sources", args)
        return (None, "", code) if code else (ids(out), out.get("next", ""), "")

    async def list_projects(self, tok, limit, cursor):
        try:
            r = await self.s.list_resources(params=types.PaginatedRequestParams(cursor=cursor) if cursor else None)
        except Exception as e:  # noqa: BLE001
            return None, "", rpc_code(e)
        got = [str(x.uri).removeprefix("stateforensics://projects/").removesuffix("/summary") for x in r.resources]
        return got, r.next_cursor or "", ""

    async def start_reconciliation(self, tok, ruleset, key):
        j, code = await self.tool("start_reconciliation", {"project": P, "ruleset_id": ruleset, "cutoff": SEED["cutoff"], "idempotency_key": key})
        return (j or {}).get("id", ""), (j or {}).get("kind", ""), code

    async def get_finding(self, tok, fid):
        f, code = await self.tool("get_finding", {"project": P, "finding_id": fid})
        return (f or {}).get("id", ""), code

    async def reconciliation_status(self, tok, rid):
        r, code = await self.tool("get_reconciliation_status", {"project": P, "reconciliation_id": rid})
        return ((r or {}).get("reconciliation") or {}).get("id", ""), code

    async def cancel_job(self, tok, jid):
        j, code = await self.tool("cancel_job", {"job_id": jid})
        return (j or {}).get("id", ""), code

    async def resource(self, uri: str):
        try:
            r = await self.s.read_resource(uri)
        except Exception as e:  # noqa: BLE001 - mapped to a stable code
            return None, rpc_code(e)
        try:
            return json.loads(r.contents[0].text).get("data") or {}, ""
        except (ValueError, IndexError, AttributeError):
            return None, "MCP_BAD_RESULT"

    async def list_rule_components(self, tok, component, limit, cursor):
        """The rules resource: the whole (capped) version list, no cursor."""
        data, code = await self.resource(f"stateforensics://projects/{P}/rules/{component}")
        return (None, "", code) if code else (ids(data.get("versions") or {}), "", "")

    async def entity_views(self, tok, entity):
        data, code = await self.resource(f"stateforensics://projects/{P}/entities/{quote(entity, safe='')}/views")
        return ((data or {}).get("entity_views") or {}).get("logical_id", ""), code

    async def host(self) -> list[dict]:
        tools = sorted(t.name for t in (await self.s.list_tools()).tools)
        tpl = sorted(t.uri_template for t in (await self.s.list_resource_templates()).resource_templates)
        return [
            {"case": "host:server", "surface": self.name, "outcome": "ok", "value": {"name": self.init.server_info.name}},
            {"case": "host:tools", "surface": self.name, "outcome": "ok", "value": tools},
            {"case": "host:templates", "surface": self.name, "outcome": "ok", "value": tpl},
        ]


async def run_case_async(s: MCPOps, case: dict) -> dict:
    a = case.get("args", {})
    op = case["op"]
    if op in ("list_sources", "list_projects"):
        lst = s.list_sources if op == "list_sources" else s.list_projects
        cursor = a.get("cursor", "")
        if not case.get("follow"):
            got, nxt, code = await lst(None, a.get("limit", 0), cursor)
            return normalise(case, s.name, code, {"ids": got, "has_next": nxt != ""})
        pages = []
        for _ in range(20):
            got, nxt, code = await lst(None, a.get("limit", 0), cursor)
            if code:
                return normalise(case, s.name, code)
            pages.append(got)
            if not nxt:
                return normalise(case, s.name, "", {"pages": pages})
            cursor = nxt
        return normalise(case, s.name, "PAGINATION_DID_NOT_END")
    if op == "start_reconciliation":
        jid, kind, code = await s.start_reconciliation(None, SEED["rulesets"][a["ruleset"]], a.get("idempotency_key", ""))
        return normalise(case, s.name, code, {"job_id": jid, "kind": kind})
    if op == "list_rule_components":
        got, _, code = await s.list_rule_components(None, a["component"], a.get("limit", 0), a.get("cursor", ""))
        if code:
            return normalise(case, s.name, code)
        code, value = rule_components_value(case, s.name, [got])
        return normalise(case, s.name, code, value)
    if op == "entity_views":
        got, code = await s.entity_views(None, a["entity"])
        return normalise(case, s.name, code, {"logical_id": got})
    fn = {"get_finding": s.get_finding, "reconciliation_status": s.reconciliation_status, "cancel_job": s.cancel_job}[op]
    got, code = await fn(None, a["id"])
    return normalise(case, s.name, code, {"id": got})


async def mcp_surface(name: str, open_transport, out: list[dict]) -> None:
    """Runs every case of every token in one session per token (a session is bound to its token)."""
    by_token: dict[str, list[dict]] = {}
    for c in SC["cases"]:
        if applies_to(c, name):
            by_token.setdefault(c["token"], []).append(c)
    for token_name, cases in by_token.items():
        tok = SEED["tokens"][token_name]
        got: list[dict] = []
        try:
            async with open_transport(tok) as streams:
                read, write = streams[0], streams[1]
                async with ClientSession(read, write, read_timeout_seconds=30,
                                         client_info=types.Implementation(name="parity-py", version="1.0.0")) as session:
                    init = await session.initialize()
                    ops = MCPOps(name, session, init)
                    for c in cases:
                        got.append(await run_case_async(ops, c))
                    if token_name == "agent":
                        got.extend(await ops.host())
        except BaseException as e:  # noqa: BLE001 - a refused connection is an outcome
            if isinstance(e, (KeyboardInterrupt, SystemExit)):
                raise
            code = transport_code(e, tok)
            done = {r["case"] for r in got}
            got.extend(normalise(c, name, code) for c in cases if c["id"] not in done)
            if token_name == "agent":
                got.append({"case": "host:connect", "surface": name, "outcome": code})
        out.extend(got)


def stdio_transport(tok: str):
    params = StdioServerParameters(command=str(ROOT / SEED["bin"]["mcp"]), args=[],
                                   env={"SF_SERVER": SEED["api"], "SF_TOKEN": tok, "SF_MCP_PAGE_SIZE": str(SC["mcp_page_size"]), "HOME": "/tmp"})
    return stdio_client(params, errlog=open("/dev/null", "w"))  # noqa: SIM115


def http_transport(tok: str):
    client = create_mcp_http_client(headers={"Authorization": f"Bearer {tok}"})

    async def seen(response) -> None:
        if response.status_code == 401:
            HTTP_401.add(tok)

    client.event_hooks["response"].append(seen)
    return streamable_http_client(SEED["mcp_http"], http_client=client)


async def main() -> int:
    results: list[dict] = []
    sdk = PySDK()
    for c in SC["cases"]:
        results.append(run_case(sdk, c))
    await mcp_surface("mcp-stdio/py-client", stdio_transport, results)
    await mcp_surface("mcp-http/py-client", http_transport, results)
    expect = {c["id"]: c["expect"] for c in SC["cases"]}
    bad = [r for r in results if r["case"] in expect and r["outcome"] != expect[r["case"]]]
    for r in bad:
        print(f"{r['case']} on {r['surface']}: got {r['outcome']}, want {expect[r['case']]}", file=sys.stderr)
    (ROOT / "var" / "parity" / "results-py.json").write_text(json.dumps(results, indent=2), encoding="utf-8")
    print(f"py: {len(results)} results, {len(bad)} unexpected")
    return 1 if bad else 0


if __name__ == "__main__":
    sys.exit(asyncio.run(main()))
