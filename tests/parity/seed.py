"""Seed the parity API (SF-T-32): two projects, two sources, an approved and a draft rule
set, a service principal and its tokens (full, read-only, scoped to the other project,
revoked). Synthetic data only; tokens live in var/parity (git-ignored) and in a throwaway
API container. Usage: python tests/parity/seed.py <bootstrap-admin-token-file>"""
from __future__ import annotations

import json
import pathlib
import socket
import sys
import time
import urllib.error
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parents[2]
OUT = ROOT / "var" / "parity"
API = "http://127.0.0.1:8080"
MCP_HTTP = "http://127.0.0.1:8090/"
AGENT = "svc:parity-agent"

ERP = {"sourceId": "erp", "adapter": "csv-v1", "location": "erp_order_lines.csv", "schemaVersion": "erp-v1", "scope": {"entityType": "order_line"},
       "keys": {"order_line": ["order_no", "line"]},
       "fields": {"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}},
       "time": {"observedZone": "UTC", "eventTimeField": "updated_at"}, "completeness": "declared-complete"}
WAREHOUSE = {"sourceId": "warehouse", "adapter": "jsonl-v1", "location": "wms_reservations.jsonl", "schemaVersion": "wms-v1",
             "scope": {"entityType": "reservation"}, "keys": {"reservation": ["external_order_id", "line_no"]},
             "fields": {"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}},
             "eventId": {"field": "event_id"}, "time": {"observedZone": "UTC", "eventTimeField": "ts"}, "completeness": "declared-complete"}


def call(method: str, path: str, token: str, body=None) -> dict:
    data = json.dumps(body).encode() if body is not None else None
    req = urllib.request.Request(API + path, data=data, method=method, headers={"Authorization": f"Bearer {token}", "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            return json.loads(r.read() or b"{}")
    except urllib.error.HTTPError as e:
        raise SystemExit(f"seed: {method} {path} -> {e.code} {e.read().decode(errors='replace')}") from None


def wait_ready(token_file: pathlib.Path) -> str:
    deadline = time.monotonic() + 60
    while time.monotonic() < deadline:
        try:
            with urllib.request.urlopen(API + "/readyz", timeout=2):
                pass
            with socket.create_connection(("127.0.0.1", 8090), timeout=2):
                pass
            if token_file.exists() and token_file.read_text().strip():
                return token_file.read_text().strip()
        except OSError:
            pass
        time.sleep(0.5)
    raise SystemExit("seed: API or MCP HTTP server not ready after 60 s")


def main() -> None:
    admin = wait_ready(pathlib.Path(sys.argv[1]))
    a = call("POST", "/v1/projects", admin, {"name": "parity-a"})["id"]
    b = call("POST", "/v1/projects", admin, {"name": "parity-b"})["id"]
    for spec in (ERP, WAREHOUSE):
        call("POST", f"/v1/projects/{a}/sources", admin, spec)
    rules = json.loads((ROOT / "examples" / "erp-demo" / "rules.json").read_text(encoding="utf-8"))
    approved = call("POST", f"/v1/projects/{a}/rulesets", admin, rules)["id"]
    draft = call("POST", f"/v1/projects/{a}/rulesets", admin, dict(rules, name="erp-warehouse-draft"))["id"]
    # Rule approval needs a reviewer other than the author.
    # An administrator provisions a personal token before the subject joins a project; once it
    # is a member, an administrator's token for it is break-glass impersonation.
    reviewer = call("POST", "/v1/tokens", admin, {"subject": "parity-reviewer", "ttl_hours": 2})["token"]
    call("POST", f"/v1/projects/{a}/members", admin, {"subject": "parity-reviewer", "role": "reviewer"})
    call("POST", f"/v1/projects/{a}/rulesets/{approved}/approve", reviewer)
    for p in (a, b):
        call("POST", f"/v1/projects/{p}/members", admin, {"subject": AGENT, "role": "service"})
    full = ["read", "reconcile", "lab", "export"]
    tok = lambda scopes, projects=None: call("POST", "/v1/tokens", admin, {"subject": AGENT, "scopes": scopes, "projects": projects or [], "ttl_hours": 2})
    revoked = tok(full)
    call("POST", f"/v1/tokens/{revoked['id']}/revoke", admin)
    seed = {
        "api": API, "mcp_http": MCP_HTTP, "project": a, "project_b": b, "cutoff": "2026-12-19T12:00:00Z",
        "rulesets": {"approved": approved, "draft": draft},
        "tokens": {"agent": tok(full)["token"], "reader": tok(["read"])["token"], "scoped": tok(["read", "reconcile"], [b])["token"],
                   "revoked": revoked["token"], "bogus": "sf_" + "0" * 48},
        "bin": {"cli": "var/parity/bin/stateforensics", "mcp": "var/parity/bin/stateforensics-mcp"},
    }
    OUT.mkdir(parents=True, exist_ok=True)
    (OUT / "seed.json").write_text(json.dumps(seed, indent=2), encoding="utf-8")
    print(f"seeded projects {a} {b}; rule sets approved={approved} draft={draft}")


if __name__ == "__main__":
    main()
