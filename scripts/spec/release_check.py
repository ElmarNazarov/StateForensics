"""SD-09: a release needs every requirement `accepted` with real artifacts. This gate is
expected to fail until independent acceptance has happened; it lists what blocks release.
Statuses come from the internal traceability matrix when SF_INTERNAL_DIR is available, otherwise
from specs/revision-manifest.json (which spec-check keeps in sync with it)."""

from __future__ import annotations

from _common import ROOT, TRACEABILITY, fail, load_manifest, load_yaml, resolve_internal_or_exit


def main() -> None:
    internal = resolve_internal_or_exit(ROOT)
    if internal is None:
        print("note: internal specification not available; statuses from specs/revision-manifest.json")
        trace = load_manifest(ROOT)["requirements"]
    else:
        trace = load_yaml(internal / TRACEABILITY)["requirements"]
    blocking = [f"{e['id']} is {e['status']}" + (f": {e['note']}" if e.get("note") else "") for e in trace if e["status"] != "accepted"]
    fail(blocking, f"release-check OK: all {len(trace)} requirements accepted")


if __name__ == "__main__":
    main()
