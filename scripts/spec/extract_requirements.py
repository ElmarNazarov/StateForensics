"""Extract stable requirement IDs from the Master Specification into requirements.yaml.

Run once per approved Master revision. IDs are never deleted (§16.3); removed IDs must be
marked `status: withdrawn` through an RFC instead.
"""
from __future__ import annotations

import hashlib
import re
import sys
from pathlib import Path

import yaml

ROOT = Path(__file__).resolve().parents[2]
SPEC = ROOT / "docs/specifications/technical-specification.md"
OUT = ROOT / "docs/specifications/requirements.yaml"

ROW = re.compile(r"^\|\s*(SF-(?:FR|NFR|T)-\d{2})\s*\|\s*(.+?)\s*\|(?:\s*(.+?)\s*\|)?\s*$")
SD = re.compile(r"^- (?:Gate )?(SD-\d{2}):\s*(.+)$")
RTM = re.compile(r"^\|\s*(SF-FR-\d{2})\s*\|\s*(\d+)\s*\|\s*([^|]+)\|\s*$")


def main() -> int:
    text = SPEC.read_text(encoding="utf-8")
    section = ""
    reqs: dict[str, dict] = {}
    rtm: dict[str, dict] = {}
    for line in text.splitlines():
        if line.startswith("## "):
            section = line[3:].strip()
        m = RTM.match(line)
        if m and section.startswith("19"):
            rtm[m.group(1)] = {"stage": int(m.group(2)), "tests": [t.strip() for t in m.group(3).split(",")]}
            continue
        m = ROW.match(line)
        if m and m.group(1) not in reqs:
            rid = m.group(1)
            kind = rid.split("-")[1]
            entry = {"id": rid, "kind": kind, "section": section, "text": m.group(2)}
            if m.group(3):
                entry["acceptance"] = m.group(3)
            reqs[rid] = entry
            continue
        m = SD.match(line.strip())
        if m:
            reqs[m.group(1)] = {"id": m.group(1), "kind": "SD", "section": section, "text": m.group(2)}
    for rid, r in rtm.items():
        reqs[rid]["stage"] = r["stage"]
        reqs[rid]["tests"] = r["tests"]
    data = {
        "master_sha256": hashlib.sha256(SPEC.read_bytes()).hexdigest(),
        "requirements": sorted(reqs.values(), key=lambda r: (r["kind"], r["id"])),
    }
    OUT.write_text(yaml.safe_dump(data, allow_unicode=True, sort_keys=False, width=120), encoding="utf-8")
    counts = {}
    for r in reqs.values():
        counts[r["kind"]] = counts.get(r["kind"], 0) + 1
    print(counts)
    return 0


if __name__ == "__main__":
    sys.exit(main())
