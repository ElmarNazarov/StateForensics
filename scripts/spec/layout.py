"""Spec section 10: the adapters/ and labs/ catalogs match the code.

adapters/<name>/README.md declares the adapter ids it documents (`**Adapter ids:**`) and a
status. Together the catalog must name exactly the ids registered in
`internal/sources/connector.go` (SupportedAdapters), each once, and every directory the
specification lists under adapters/ must exist (the caller passes those lists: parsed from
the internal specification, or taken from specs/revision-manifest.json in public mode).

labs/<name>/README.md may declare a lab profile (`**Profile:**`). The declared profiles must
be exactly the fixture profiles registered in `internal/lab/profiles.go` (Fixtures) plus the
plugin profile of `internal/plugins/labprofile.go`; a fixture profile's README must state its
fixture version and name every action adapter and fault the code defines.

Every backticked repository path in these READMEs (optionally `path::Name`) must resolve.
"""

from __future__ import annotations

import pathlib
import re

ADAPTER_STATUSES = ("supported", "partial", "not implemented")
PATH_PREFIXES = (
    "internal/",
    "cmd/",
    "crates/",
    "examples/",
    "benchmarks/",
    "tests/",
    "deploy/",
    "scripts/",
    "schemas/",
    "docs/",
    "apps/",
    "sdk/",
    "api/",
    "labs/",
    "adapters/",
)


def _read(p: pathlib.Path) -> str:
    return p.read_text(encoding="utf-8")



def registered_adapters(root: pathlib.Path) -> tuple[set[str], set[str]]:
    """(SupportedAdapters keys, adapter ids wired in a case of Open)."""
    src = _read(root / "internal/sources/connector.go")
    m = re.search(r"var SupportedAdapters = map\[string\]\[\]string\{(.*?)\n\}", src, re.S)
    keys = set(re.findall(r'^\s*"([^"]+)":', m.group(1), re.M)) if m else set()
    o = re.search(r"func Open\(.*?\n\}\n", src, re.S)
    wired: set[str] = set()
    if o:
        for case in re.findall(r"case ([^:]+):", o.group(0)):
            wired.update(re.findall(r'"([^"]+)"', case))
    return keys, wired


def _go_funcs(src: str) -> dict[str, str]:
    out: dict[str, str] = {}
    for part in re.split(r"\nfunc ", src)[1:]:
        name = re.match(r"(\w+)", part)
        if name:
            out[name.group(1)] = part
    return out


def registered_profiles(root: pathlib.Path) -> dict[str, dict]:
    """profile name -> {fixture_version, adapters, faults} (fixture profiles) or {} (plugin profile)."""
    src = _read(root / "internal/lab/profiles.go")
    consts = dict(re.findall(r'^\s*(\w+)\s*=\s*"([^"]+)"', src, re.M))
    funcs = _go_funcs(src)
    out: dict[str, dict] = {}
    fixtures = funcs.get("Fixtures", "")
    m = re.search(r"map\[string\]func\(\) \*sdk\.Profile\{(.*?)\}", fixtures, re.S)
    for const, fn in re.findall(r"(\w+):\s*(\w+)", m.group(1) if m else ""):
        body = funcs.get(fn, "")
        fv = re.search(r'FixtureVersion:\s*"([^"]+)"', body)
        out[consts.get(const, const)] = {
            "fixture_version": fv.group(1) if fv else "",
            "adapters": set(re.findall(r'sdk\.Spec\{ID:\s*"([^"]+)"', body)),
            "faults": set(re.findall(r'(?<!Spec)\{ID:\s*"([^"]+)",\s*Description', body)),
        }
    plug = _read(root / "internal/plugins/labprofile.go")
    pm = re.search(r'LabProfileName\s*=\s*"([^"]+)"', plug)
    if pm:
        out[pm.group(1)] = {}
    return out


def _field(text: str, label: str) -> str | None:
    m = re.search(r"\*\*" + re.escape(label) + r":\*\*\s*(.+)", text)
    return m.group(1).strip() if m else None


def _ticks(s: str) -> list[str]:
    return re.findall(r"`([^`]+)`", s)


def _check_paths(root: pathlib.Path, rel: str, text: str, errors: list[str]) -> None:
    for tok in _ticks(text):
        if not tok.startswith(PATH_PREFIXES) or " " in tok or "*" in tok or "<" in tok:
            continue
        path, _, name = tok.partition("::")
        p = root / path.rstrip("/")
        if not p.exists():
            errors.append(f"{rel}: path {path} does not exist")
        elif name and p.is_file() and name not in _read(p):
            errors.append(f"{rel}: {path} does not define {name}")


def _subdirs(d: pathlib.Path) -> list[str]:
    return sorted(c.name for c in d.iterdir() if c.is_dir()) if d.is_dir() else []


def _check_index(root: pathlib.Path, top: str, names: list[str], errors: list[str]) -> None:
    idx = root / top / "README.md"
    if not idx.is_file():
        errors.append(f"{top}/README.md missing")
        return
    text = _read(idx)
    for n in names:
        if f"({n}/" not in text and f"({n})" not in text:
            errors.append(f"{top}/README.md does not link {n}/")


def check_adapters(root: pathlib.Path, spec_dirs: list[str]) -> list[str]:
    errors: list[str] = []
    base = root / "adapters"
    dirs = _subdirs(base)
    for want in spec_dirs:
        if want not in dirs:
            errors.append(f"adapters/{want}: listed in specification section 10 but missing")
    keys, wired = registered_adapters(root)
    if not keys:
        errors.append("internal/sources/connector.go: SupportedAdapters not found")
    for k in sorted(keys - wired):
        errors.append(f"adapter {k}: registered in SupportedAdapters but not wired in Open")
    seen: dict[str, str] = {}
    for d in dirs:
        rel = f"adapters/{d}/README.md"
        f = base / d / "README.md"
        if not f.is_file():
            errors.append(f"{rel} missing")
            continue
        text = _read(f)
        status = _field(text, "Status")
        if status is None or not status.startswith(ADAPTER_STATUSES):
            errors.append(f"{rel}: **Status:** must start with one of {', '.join(ADAPTER_STATUSES)}")
        ids_line = _field(text, "Adapter ids")
        if ids_line is None:
            errors.append(f"{rel}: no **Adapter ids:** line")
            continue
        ids = [] if ids_line.lower().startswith("none") else _ticks(ids_line)
        if status and status.startswith("not implemented") and ids:
            errors.append(f"{rel}: status not implemented but adapter ids are listed")
        if status and not status.startswith("not implemented") and not ids:
            errors.append(f"{rel}: status {status.split(' ')[0]} needs at least one adapter id")
        for i in ids:
            if i not in keys:
                errors.append(f"{rel}: adapter id {i} is not registered in SupportedAdapters")
            if i in seen:
                errors.append(f"{rel}: adapter id {i} also documented in adapters/{seen[i]}")
            seen[i] = d
        _check_paths(root, rel, text, errors)
    for k in sorted(keys - set(seen)):
        errors.append(f"adapter {k}: registered in SupportedAdapters but not documented under adapters/")
    _check_index(root, "adapters", dirs, errors)
    return errors


def check_labs(root: pathlib.Path, spec_dirs: list[str]) -> list[str]:
    errors: list[str] = []
    base = root / "labs"
    dirs = _subdirs(base)
    for want in spec_dirs:
        if want not in dirs:
            errors.append(f"labs/{want}: listed in specification section 10 but missing")
    profiles = registered_profiles(root)
    if not profiles:
        errors.append("internal/lab/profiles.go: no fixture profiles found")
    declared: dict[str, str] = {}
    for d in dirs:
        rel = f"labs/{d}/README.md"
        f = base / d / "README.md"
        if not f.is_file():
            errors.append(f"{rel} missing")
            continue
        text = _read(f)
        _check_paths(root, rel, text, errors)
        line = _field(text, "Profile")
        if line is None:
            continue
        for name in _ticks(line):
            if name in declared:
                errors.append(f"{rel}: profile {name} also documented in labs/{declared[name]}")
            declared[name] = d
            p = profiles.get(name)
            if p is None:
                errors.append(f"{rel}: profile {name} is not registered in code")
                continue
            if not p:
                continue
            fv = _field(text, "Fixture version")
            if fv is None or p["fixture_version"] not in _ticks(fv):
                errors.append(f"{rel}: fixture version must be {p['fixture_version']}")
            names = set(_ticks(text))
            for a in sorted(p["adapters"] - names):
                errors.append(f"{rel}: action adapter {a} of {name} is not documented")
            for x in sorted(p["faults"] - names):
                errors.append(f"{rel}: fault {x} of {name} is not documented")
    for name in sorted(set(profiles) - set(declared)):
        errors.append(f"lab profile {name}: registered in code but not documented under labs/")
    _check_index(root, "labs", dirs, errors)
    return errors


def check(root: pathlib.Path, sections: dict[str, list[str]]) -> list[str]:
    """sections: the directories section 10 lists, {"adapters": [...], "labs": [...]}."""
    return check_adapters(root, sections.get("adapters", [])) + check_labs(root, sections.get("labs", []))


if __name__ == "__main__":
    import sys

    sys.stdout.reconfigure(encoding="utf-8")  # type: ignore[union-attr]
    import json

    here = pathlib.Path(__file__).resolve().parents[2]
    # The section 10 lists come from the public manifest; check.py verifies it against the
    # internal specification when that is available.
    errs = check(here, json.loads((here / "specs/revision-manifest.json").read_text(encoding="utf-8"))["layout"])
    for e in errs:
        print("ERROR:", e)
    print(
        f"{len(errs)} problem(s)"
        if errs
        else "layout OK: adapters/ and labs/ match the registered adapters and lab profiles"
    )
    sys.exit(1 if errs else 0)
