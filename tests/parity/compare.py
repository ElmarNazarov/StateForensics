"""Cross-surface parity verdict (SF-T-32): every scenario case must have run on every surface,
each outcome must equal the expected one, every successful case must return the same value on
all surfaces (same ids, same pages, same job for the same idempotency key), and every MCP
client SDK (Go, TypeScript, Python; stdio and HTTP) must see the same server, tools and
resource templates. A case marked "surfaces": "non-mcp" (a write with no MCP tool by design) is
required on every non-MCP surface and must not be reported by any MCP surface. Reads
var/parity/results-*.json; exits non-zero on any difference."""
from __future__ import annotations

import json
import pathlib
import sys

ROOT = pathlib.Path(__file__).resolve().parents[2]
OUT = ROOT / "var" / "parity"


def canon(v) -> str:
    return json.dumps(v, sort_keys=True)


def case_surfaces(case: dict, surfaces: list[str]) -> list[str]:
    """The surfaces a case must run on; raises on an unknown restriction."""
    scope = case.get("surfaces", "all")
    if scope == "all":
        return surfaces
    if scope == "non-mcp":
        return [s for s in surfaces if not s.startswith("mcp-")]
    raise ValueError(f"{case['id']}: unknown surfaces value {scope!r}")


def main() -> int:
    sc = json.loads((ROOT / "tests" / "parity" / "scenario.json").read_text(encoding="utf-8"))
    results = []
    for f in sorted(OUT.glob("results-*.json")):
        results += json.loads(f.read_text(encoding="utf-8"))
    errors: list[str] = []
    got: dict[tuple[str, str], dict] = {}
    for r in results:
        k = (r["case"], r["surface"])
        if k in got:
            errors.append(f"{k[0]} reported twice for {k[1]}")
        got[k] = r
    surfaces = sc["surfaces"]
    ok = 0
    for c in sc["cases"]:
        values = {}
        try:
            required = case_surfaces(c, surfaces)
        except ValueError as e:
            errors.append(str(e))
            continue
        ok += len(required)
        for s in surfaces:
            if s not in required and (c["id"], s) in got:
                errors.append(f"{c['id']}: reported by {s}, which must not run it ({c.get('surfaces')})")
        for s in required:
            r = got.get((c["id"], s))
            if r is None:
                errors.append(f"{c['id']}: no result from {s}")
                continue
            if r["outcome"] != c["expect"]:
                errors.append(f"{c['id']}: {s} returned {r['outcome']}, want {c['expect']}")
            elif r["outcome"] == "ok":
                values.setdefault(canon(r.get("value")), []).append(s)
        if len(values) > 1:
            errors.append(f"{c['id']}: surfaces disagree: " + "; ".join(f"{', '.join(v)} -> {k}" for k, v in values.items()))
        if c["expect"] == "ok" and values and list(values)[0] in ("null", canon({"ids": []}), canon({"ids": [], "has_next": False})):
            errors.append(f"{c['id']}: empty result proves nothing")
    mcp = [s for s in surfaces if s.startswith("mcp-")]
    want = {"host:server": {"name": "stateforensics"}, "host:tools": sorted(sc["mcp_tools"]), "host:templates": sorted(sc["mcp_resource_templates"])}
    for check, value in want.items():
        for s in mcp:
            r = got.get((check, s))
            if r is None or r["outcome"] != "ok":
                errors.append(f"{check}: {s} -> {r['outcome'] if r else 'no result'}")
            elif canon(r["value"]) != canon(value):
                errors.append(f"{check}: {s} saw {r['value']}, want {value}")
    restricted = sum(1 for c in sc["cases"] if c.get("surfaces", "all") != "all")
    if errors:
        print("cross-surface parity FAILED:\n  " + "\n  ".join(errors))
        return 1
    print(f"cross-surface parity OK: {len(sc['cases'])} cases on {len(surfaces)} surfaces ({restricted} write cases non-MCP only) = {ok} outcomes agree; "
          f"{len(mcp)} MCP client/transport pairs see the same server, {len(sc['mcp_tools'])} tools and {len(sc['mcp_resource_templates'])} templates")
    return 0


if __name__ == "__main__":
    sys.exit(main())
