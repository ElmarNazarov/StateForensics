"""SD-09: a release needs every requirement `accepted` with real artifacts. This gate is
expected to fail until independent acceptance has happened; it lists what blocks release."""
from __future__ import annotations

from _common import fail, load


def main() -> None:
    trace = load("traceability.yaml")["requirements"]
    blocking = [f"{e['id']} is {e['status']}" + (f": {e['note']}" if e.get("note") else "") for e in trace if e["status"] != "accepted"]
    fail(blocking, f"release-check OK: all {len(trace)} requirements accepted")


if __name__ == "__main__":
    main()
