#!/usr/bin/env python3
"""Licence policy check over Rust, Go, npm and Python dependency inventories (SF-NFR-21).

Inputs (produced by scripts/license/run.sh inside the pinned toolchain images):
  build/licenses/rust-metadata.json   cargo metadata --format-version 1 --locked
  build/licenses/go-licenses.csv      go-licenses report (module,url,licence)
  build/licenses/python.json          [{"name","version","license"}] of the AI runtime deps
  apps/web/package-lock.json, sdk/typescript/package-lock.json (lockfile v3 licence fields)

Writes build/licenses/inventory.json (every dependency with its licence and verdict) and
exits 1 when any dependency is neither allowed by scripts/license/allowlist.toml nor listed
as a reviewed exception. Standard library only.
"""

from __future__ import annotations

import csv
import json
import re
import sys
import tomllib
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
OUT = ROOT / "build" / "licenses"
OWN_GO_MODULE = "github.com/stateforensics/stateforensics"
NPM_LOCKS = ["apps/web/package-lock.json", "sdk/typescript/package-lock.json"]

# Common non-SPDX spellings found in package metadata.
ALIASES = {
    "Apache 2.0": "Apache-2.0",
    "Apache License 2.0": "Apache-2.0",
    "Apache-2": "Apache-2.0",
    "BSD": "BSD-3-Clause",
    "MIT License": "MIT",
    "MIT No Attribution": "MIT-0",
}


def tokenize(expr: str) -> list[str]:
    return re.findall(r"\(|\)|[^\s()]+", expr)


def satisfies(expr: str, allowed: set[str]) -> bool:
    """Evaluate an SPDX expression: OR needs one allowed branch, AND needs all of them.

    "X WITH Y" is allowed when the whole "X WITH Y" or plain X is allowed. "A/B" (old
    crates.io style) is read as "A OR B".
    """
    expr = ALIASES.get(expr.strip(), expr.strip()).replace("/", " OR ")
    toks = tokenize(expr)
    pos = 0

    def atom() -> bool:
        nonlocal pos
        if pos >= len(toks):
            raise ValueError(f"unexpected end of licence expression {expr!r}")
        t = toks[pos]
        pos += 1
        if t == "(":
            v = disj()
            if pos >= len(toks) or toks[pos] != ")":
                raise ValueError(f"unbalanced licence expression {expr!r}")
            pos += 1
            return v
        lic = ALIASES.get(t, t).removesuffix("+")
        if pos + 1 < len(toks) and toks[pos] == "WITH":
            exc = toks[pos + 1]
            pos += 2
            return f"{lic} WITH {exc}" in allowed or lic in allowed
        return lic in allowed

    def conj() -> bool:
        nonlocal pos
        v = atom()
        while pos < len(toks) and toks[pos] == "AND":
            pos += 1
            v = atom() and v
        return v

    def disj() -> bool:
        nonlocal pos
        v = conj()
        while pos < len(toks) and toks[pos] == "OR":
            pos += 1
            v = conj() or v
        return v

    result = disj()
    if pos != len(toks):
        raise ValueError(f"trailing tokens in licence expression {expr!r}")
    return result


def rust_deps() -> list[dict[str, str]]:
    meta = json.loads((OUT / "rust-metadata.json").read_text(encoding="utf-8"))
    members = set(meta.get("workspace_members", []))
    out = []
    for p in meta["packages"]:
        if p["id"] in members:
            continue
        out.append({"ecosystem": "rust", "name": p["name"], "version": p["version"], "license": p.get("license") or ""})
    return out


def go_deps() -> list[dict[str, str]]:
    by_module: dict[tuple[str, str], set[str]] = {}
    with (OUT / "go-licenses.csv").open(encoding="utf-8") as f:
        for row in csv.reader(f):
            if len(row) < 3 or row[0].startswith(OWN_GO_MODULE):
                continue
            pkg, url, lic = row[0], row[1], row[2]
            m = re.search(r"/(?:blob|\+)/([^/:]+)", url)
            version = m.group(1) if m else ""
            by_module.setdefault((pkg, version), set()).add(lic)
    out = []
    for (pkg, version), lics in sorted(by_module.items()):
        known = sorted(lic for lic in lics if lic != "Unknown")
        # A package that ships several licence files (e.g. sigs.k8s.io/yaml) is under all of them.
        out.append({"ecosystem": "go", "name": pkg, "version": version, "license": " AND ".join(known)})
    return out


def npm_deps() -> list[dict[str, str]]:
    seen: dict[tuple[str, str], dict[str, str]] = {}
    for lock in NPM_LOCKS:
        data = json.loads((ROOT / lock).read_text(encoding="utf-8"))
        for path, p in data.get("packages", {}).items():
            if not path:
                continue  # the project itself
            name = p.get("name") or path.rsplit("node_modules/", 1)[-1]
            lic = p.get("license") or ""
            if isinstance(lic, dict):
                lic = lic.get("type", "")
            entry = {"ecosystem": "npm", "name": name, "version": p.get("version", ""), "license": lic}
            if p.get("dev"):
                entry["scope"] = "dev"
            seen[(name, entry["version"])] = entry
    return list(seen.values())


def python_deps() -> list[dict[str, str]]:
    rows = json.loads((OUT / "python.json").read_text(encoding="utf-8"))
    return [{"ecosystem": "python", **r} for r in rows]


def match_exception(key: str, exceptions: dict[str, str]) -> str | None:
    if key in exceptions:
        return key
    for rule in exceptions:
        if rule.endswith("*") and key.startswith(rule[:-1]):
            return rule
    return None


def main() -> int:
    policy = tomllib.loads((ROOT / "scripts" / "license" / "allowlist.toml").read_text(encoding="utf-8"))
    allowed = set(policy["allowed"])
    exceptions: dict[str, str] = policy.get("exceptions", {})
    deps = rust_deps() + go_deps() + npm_deps() + python_deps()
    used_exceptions: set[str] = set()
    failures = []
    for d in deps:
        key = f"{d['ecosystem']}:{d['name']}"
        try:
            ok = bool(d["license"]) and satisfies(d["license"], allowed)
        except ValueError as e:
            ok, d["error"] = False, str(e)
        if ok:
            d["verdict"] = "allowed"
        elif (rule := match_exception(key, exceptions)) is not None:
            d["verdict"] = "exception"
            d["reason"] = exceptions[rule]
            used_exceptions.add(rule)
        else:
            d["verdict"] = "denied"
            failures.append(d)
    stale = sorted(set(exceptions) - used_exceptions)
    OUT.mkdir(parents=True, exist_ok=True)
    summary = {
        "dependencies": len(deps),
        "by_ecosystem": {e: sum(1 for d in deps if d["ecosystem"] == e) for e in ("rust", "go", "npm", "python")},
        "allowed": sum(1 for d in deps if d["verdict"] == "allowed"),
        "exceptions": sum(1 for d in deps if d["verdict"] == "exception"),
        "denied": len(failures),
        "stale_exceptions": stale,
    }
    (OUT / "inventory.json").write_text(
        json.dumps({"summary": summary, "dependencies": deps}, indent=2, sort_keys=True) + "\n", encoding="utf-8"
    )
    print(json.dumps(summary, sort_keys=True))
    for d in failures:
        print(f"DENIED {d['ecosystem']}:{d['name']}@{d['version']}: {d['license'] or '<no licence metadata>'}")
    for key in stale:
        print(f"STALE exception {key}: no dependency needs it any more")
    return 1 if failures or stale else 0


if __name__ == "__main__":
    sys.exit(main())
