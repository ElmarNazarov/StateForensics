#!/usr/bin/env python3
"""Summarise coverage reports from scripts/coverage/run.sh (SF-NFR-19).

Reads build/coverage/{rust.json,go.out,web.lcov,py-ai.json,py-sdk.json}; writes
build/coverage/summary.json and prints a table. With --record it also writes the measured
artifact benchmarks/results/coverage-<UTC date>.json. Exits 1 when a component falls below
its regression floor in scripts/coverage/floors.json (floors are measured baselines, not the
85% target; the target is reported separately and is not yet met).
"""

from __future__ import annotations

import argparse
import datetime as dt
import json
import os
import platform
import re
import sys
from collections import defaultdict
from pathlib import Path
from typing import Any

ROOT = Path(__file__).resolve().parents[2]
COV = ROOT / "build" / "coverage"
GO_MODULE = "github.com/stateforensics/stateforensics/"
TARGET = 85.0

# SF-NFR-19 names the critical policy, match, rule, graph and ledger engine. Mapped to code:
CRITICAL = {
    "rust:canonical": "canonical values and digests every rule and match depends on",
    "rust:diff": "authority registry, invariant DSL and reconciliation rules",
    "rust:match": "identity resolution (match)",
    "rust:graph": "evidence graph, timeline and hypotheses",
    "rust:plan": "recovery action registry, policy and verification oracle",
    "go:internal/auth": "access policy (RBAC, scopes, project isolation)",
    "go:internal/storage": "ingest ledger, audit chain and persistence",
}


def pct(covered: int, total: int) -> float:
    return round(100.0 * covered / total, 2) if total else 0.0


def rust_units() -> dict[str, list[int]]:
    data = json.loads((COV / "rust.json").read_text(encoding="utf-8"))
    out: dict[str, list[int]] = defaultdict(lambda: [0, 0])
    for f in data["data"][0]["files"]:
        m = re.search(r"crates/([^/]+)/src/", f["filename"].replace("\\", "/"))
        if not m:
            continue
        lines = f["summary"]["lines"]
        u = out[f"rust:{m.group(1)}"]
        u[0] += lines["covered"]
        u[1] += lines["count"]
    return out


def go_units() -> dict[str, list[int]]:
    # Profile blocks may repeat across test binaries with -coverpkg: a block is covered if
    # any run hit it.
    blocks: dict[str, tuple[str, int, bool]] = {}
    for line in (COV / "go.out").read_text(encoding="utf-8").splitlines()[1:]:
        m = re.match(r"(.+):(\d+\.\d+,\d+\.\d+) (\d+) (\d+)$", line)
        if not m:
            continue
        path, span, stmts, hits = m.group(1), m.group(2), int(m.group(3)), int(m.group(4))
        pkg = path.removeprefix(GO_MODULE).rsplit("/", 1)[0]
        key = f"{path}:{span}"
        prev = blocks.get(key)
        blocks[key] = (pkg, stmts, (prev[2] if prev else False) or hits > 0)
    out: dict[str, list[int]] = defaultdict(lambda: [0, 0])
    for pkg, stmts, hit in blocks.values():
        u = out[f"go:{pkg}"]
        u[1] += stmts
        if hit:
            u[0] += stmts
    return out


def lcov_units() -> dict[str, list[int]]:
    out: dict[str, list[int]] = defaultdict(lambda: [0, 0])
    cur = None
    for line in (COV / "web.lcov").read_text(encoding="utf-8").splitlines():
        if line.startswith("SF:"):
            p = line[3:].replace("\\", "/")
            cur = None if p.endswith(".test.ts") else "web:" + p.split("/apps/web/", 1)[-1].rsplit("/", 1)[0]
        elif cur and line.startswith("LH:"):
            out[cur][0] += int(line[3:])
        elif cur and line.startswith("LF:"):
            out[cur][1] += int(line[3:])
    return out


def py_units() -> dict[str, list[int]]:
    out: dict[str, list[int]] = {}
    for name in ("ai", "sdk"):
        t = json.loads((COV / f"py-{name}.json").read_text(encoding="utf-8"))["totals"]
        out[f"python:{name}"] = [t["covered_lines"], t["num_statements"]]
    return out


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--record", action="store_true", help="write benchmarks/results/coverage-<date>.json")
    args = ap.parse_args()
    units: dict[str, list[int]] = {}
    for fn in (rust_units, go_units, lcov_units, py_units):
        units.update(fn())
    comps: dict[str, list[int]] = defaultdict(lambda: [0, 0])
    for k, (c, t) in units.items():
        comps[k.split(":", 1)[0]][0] += c
        comps[k.split(":", 1)[0]][1] += t
    crit = [0, 0]
    for k in CRITICAL:
        c, t = units.get(k, [0, 0])
        crit[0] += c
        crit[1] += t
    summary: dict[str, Any] = {
        "kind": "measured",
        "requirement": "SF-NFR-19",
        "target_percent": TARGET,
        "metric": {
            "rust": "line coverage, cargo-llvm-cov (workspace tests)",
            "go": "statement coverage, go test -coverpkg=./cmd/...,./internal/... with the PostgreSQL contract tests (union over test binaries)",
            "web": "line coverage of modules loaded by apps/web lib tests (node --experimental-test-coverage)",
            "python": "statement coverage, coverage.py over ai/src and sdk/python/src",
        },
        "critical": {
            "definition": CRITICAL,
            "covered": crit[0],
            "total": crit[1],
            "percent": pct(*crit),
            "meets_target": pct(*crit) >= TARGET,
        },
        "components": {k: {"covered": c, "total": t, "percent": pct(c, t)} for k, (c, t) in sorted(comps.items())},
        "units": {k: {"covered": c, "total": t, "percent": pct(c, t)} for k, (c, t) in sorted(units.items())},
    }
    COV.mkdir(parents=True, exist_ok=True)
    (COV / "summary.json").write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
    print(f"{'unit':40} {'covered':>8} {'total':>8} {'%':>7}")
    for k, v in summary["units"].items():
        mark = " *" if k in CRITICAL else ""
        print(f"{k:40} {v['covered']:8} {v['total']:8} {v['percent']:7.2f}{mark}")
    for k, v in summary["components"].items():
        print(f"TOTAL {k:34} {v['covered']:8} {v['total']:8} {v['percent']:7.2f}")
    print(f"CRITICAL (*) {crit[0]}/{crit[1]} = {pct(*crit)}% (target {TARGET}%)")

    floors = json.loads((ROOT / "scripts" / "coverage" / "floors.json").read_text(encoding="utf-8"))
    low = [
        f"{k}: {summary['components'].get(k, {}).get('percent', 0.0)}% < floor {f}%"
        for k, f in floors.get("components", {}).items()
        if summary["components"].get(k, {}).get("percent", 0.0) < f
    ]
    if summary["critical"]["percent"] < floors.get("critical", 0.0):
        low.append(f"critical: {summary['critical']['percent']}% < floor {floors['critical']}%")

    if args.record:
        now = dt.datetime.now(dt.timezone.utc)
        summary["measured_at"] = now.strftime("%Y-%m-%dT%H:%M:%SZ")
        summary["environment"] = {
            "summarizer": f"python {platform.python_version()} ({platform.machine()})",
            "toolchains": "rust:1.100-trixie + cargo-llvm-cov 0.9.4, golang:1.27, node:22-bookworm, python:3.12-slim + coverage 7.18.0",
            "command": "just coverage-record",
            "source_revision": os.environ.get("SF_SOURCE_REV", "unknown"),
        }
        out = ROOT / "benchmarks" / "results" / f"coverage-{now.strftime('%Y%m%d')}.json"
        out.write_text(json.dumps(summary, indent=2) + "\n", encoding="utf-8")
        print(f"recorded {out.relative_to(ROOT)}")
    for line in low:
        print("BELOW FLOOR", line)
    return 1 if low else 0


if __name__ == "__main__":
    sys.exit(main())
