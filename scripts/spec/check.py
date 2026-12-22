"""SD-02 / SD-03 / SD-07: every requirement ID is mapped once to an existing feature folder with
the required artifacts; every test and evidence reference resolves; statuses are valid; the
master specification has not changed under the registry (stale evidence); a requirement is
implemented only in a feature folder that passed its readiness checklist (readiness.py)."""
from __future__ import annotations

import layout
from _common import FEATURE_FILES, ROOT, STATUSES, fail, load, master_sha
from readiness import check_features


def ref_ok(ref: str) -> str | None:
    path, _, name = ref.partition("::")
    p = ROOT / path
    if not p.exists():
        return f"missing file {path}"
    if name and name not in p.read_text(encoding="utf-8", errors="replace"):
        return f"{path} does not define {name}"
    return None


def main() -> None:
    errors: list[str] = []
    reqs = load("requirements.yaml")
    trace = load("traceability.yaml")
    sha = master_sha()
    if reqs.get("master_sha256") != sha:
        errors.append("technical-specification.md changed since requirements.yaml was extracted: evidence is stale")
    if trace.get("master_sha256") != sha:
        errors.append("traceability.yaml was built against another master revision: evidence is stale")
    ids = [r["id"] for r in reqs["requirements"]]
    if len(ids) != len(set(ids)):
        errors.append("duplicate requirement IDs in requirements.yaml")
    seen: dict[str, int] = {}
    for e in trace["requirements"]:
        seen[e["id"]] = seen.get(e["id"], 0) + 1
        if e["id"] not in ids:
            errors.append(f"{e['id']}: orphan (not in requirements.yaml)")
        if e.get("status") not in STATUSES:
            errors.append(f"{e['id']}: invalid status {e.get('status')!r}")
        feat = ROOT / "specs" / e.get("feature", "")
        if not e.get("feature") or not feat.is_dir():
            errors.append(f"{e['id']}: feature folder specs/{e.get('feature')} missing")
        elif e["id"] not in (feat / "spec.md").read_text(encoding="utf-8"):
            errors.append(f"{e['id']}: not listed in specs/{e['feature']}/spec.md")
        if e.get("status") in ("verified", "accepted") and not (e.get("tests") or e.get("evidence")):
            errors.append(f"{e['id']}: {e['status']} without tests or evidence")
        if e.get("status") != "verified" and e.get("status") != "accepted" and not e.get("note") and e.get("status") != "specified":
            errors.append(f"{e['id']}: {e['status']} needs a note saying what is missing")
        for r in e.get("tests", []) + e.get("evidence", []):
            if (msg := ref_ok(r)) is not None:
                errors.append(f"{e['id']}: {msg}")
    for i in ids:
        if seen.get(i, 0) != 1:
            errors.append(f"{i}: mapped {seen.get(i, 0)} times (want exactly 1)")
    errors += check_features(ROOT, trace["requirements"])
    for d in sorted((ROOT / "specs").glob("[0-9][0-9][0-9]-*")):
        for f in FEATURE_FILES:
            if not (d / f).is_file():
                errors.append(f"specs/{d.name}: missing {f}")
    # Section 10: adapters/ and labs/ catalogs match the registered adapters and lab profiles.
    errors += layout.check(ROOT)
    fail(errors, f"spec-check OK: {len(ids)} requirements mapped, all references resolve, adapters/ and labs/ match the code")


if __name__ == "__main__":
    main()
