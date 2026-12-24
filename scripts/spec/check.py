"""SD-02 / SD-03 / SD-07: every requirement ID is mapped once to an existing feature folder with
the required artifacts; statuses are valid; every requirement ID used in specs/ and in commit
messages exists; a requirement is implemented only in a feature folder that passed its
readiness checklist (readiness.py); adapters/ and labs/ match the code (layout.py).

Public mode (no internal specification) checks all of that against specs/revision-manifest.json.
With the internal specification (SF_INTERNAL_DIR) it also checks that the master specification
has not changed under the registry (stale evidence), that every test and evidence reference
resolves, that unverified requirements say what is missing, and that the manifest has not
drifted from the internal files. What it cannot check is reported as SKIPPED, not as passed."""

from __future__ import annotations

import pathlib
import subprocess

import layout
import manifest as mf
from _common import (
    FEATURE_FILES,
    MANIFEST,
    MASTER,
    REQUIREMENTS,
    ROOT,
    STATUSES,
    TRACEABILITY,
    fail,
    load_manifest,
    load_yaml,
    resolve_internal_or_exit,
    sha256,
    skipped,
)
from readiness import check_features

INTERNAL_ONLY = (
    "master checksum against the registry and the traceability matrix (stale evidence)",
    "test and evidence references of the traceability matrix",
    "notes on unverified requirements",
    "manifest drift against the internal specification",
)


def ref_ok(roots: list[pathlib.Path], ref: str) -> str | None:
    path, _, name = ref.partition("::")
    p = next((r / path for r in roots if (r / path).exists()), None)
    if p is None:
        return f"missing file {path}"
    if name and name not in p.read_text(encoding="utf-8", errors="replace"):
        return f"{path} does not define {name}"
    return None


def git_messages(root: pathlib.Path) -> list[tuple[str, str]] | None:
    """(sha, message) of every reachable commit, or None without git history."""
    try:
        out = subprocess.run(
            ["git", "-C", str(root), "log", "--format=%h%x1f%B%x1e"],  # noqa: S607
            check=True, capture_output=True, text=True, encoding="utf-8", errors="replace",
        ).stdout
    except (OSError, subprocess.CalledProcessError):
        return None
    return [tuple(rec.strip("\n").split("\x1f", 1)) for rec in out.split("\x1e") if "\x1f" in rec]  # type: ignore[misc]


def unknown_ids(root: pathlib.Path, known: set[str], messages: list[tuple[str, str]] | None) -> list[str]:
    errors: list[str] = []
    for p in sorted((root / "specs").rglob("*")):
        if p.is_file() and p.suffix in (".md", ".yaml", ".yml", ".json", ".txt"):
            for rid in sorted(set(mf.REQ_ID.findall(p.read_text(encoding="utf-8", errors="replace"))) - known):
                errors.append(f"{p.relative_to(root).as_posix()}: unknown requirement ID {rid} (not in {MANIFEST})")
    for sha, msg in messages or []:
        for rid in sorted(set(mf.REQ_ID.findall(msg)) - known):
            errors.append(f"commit {sha}: unknown requirement ID {rid} (not in {MANIFEST})")
    return errors


def internal_checks(root: pathlib.Path, internal: pathlib.Path, man: dict) -> tuple[list[str], list[dict], dict]:
    errors: list[str] = []
    reqs = load_yaml(internal / REQUIREMENTS)
    trace = load_yaml(internal / TRACEABILITY)
    sha = sha256(internal / MASTER)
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
        feat = root / "specs" / e.get("feature", "")
        if not e.get("feature") or not feat.is_dir():
            errors.append(f"{e['id']}: feature folder specs/{e.get('feature')} missing")
        elif e["id"] not in (feat / "spec.md").read_text(encoding="utf-8"):
            errors.append(f"{e['id']}: not listed in specs/{e['feature']}/spec.md")
        if e.get("status") in ("verified", "accepted") and not (e.get("tests") or e.get("evidence")):
            errors.append(f"{e['id']}: {e['status']} without tests or evidence")
        if e.get("status") not in ("verified", "accepted", "specified") and not e.get("note"):
            errors.append(f"{e['id']}: {e['status']} needs a note saying what is missing")
        for r in e.get("tests", []) + e.get("evidence", []):
            if (msg := ref_ok([root, internal], r)) is not None:
                errors.append(f"{e['id']}: {msg}")
    for i in ids:
        if seen.get(i, 0) != 1:
            errors.append(f"{i}: mapped {seen.get(i, 0)} times (want exactly 1)")
    errors += mf.drift(man, internal)
    return errors, trace["requirements"], mf.section10((internal / MASTER).read_text(encoding="utf-8"))


def run(
    root: pathlib.Path,
    internal: pathlib.Path | None,
    messages: list[tuple[str, str]] | None = None,
    read_git: bool = True,
) -> tuple[list[str], list[str], dict]:
    """(errors, skipped checks, {"requirements": count, "commits_checked": bool})."""
    errors: list[str] = []
    skips: list[str] = []
    if not (root / MANIFEST).is_file():
        return [f"{MANIFEST} missing"], skips, {"requirements": 0, "commits_checked": False}
    man = load_manifest(root)
    errors += mf.validate(root, man)
    if internal is not None:
        errs, entries, sections = internal_checks(root, internal, man)
        errors += errs
    else:
        skips += [skipped(s) for s in INTERNAL_ONLY]
        entries, sections = man.get("requirements", []), man.get("layout", {})
    known = {e.get("id") for e in man.get("requirements", [])}
    if messages is None and read_git:
        messages = git_messages(root)
        if messages is None:
            print("note: no git history here; commit messages not checked")
    errors += unknown_ids(root, known, messages)
    errors += check_features(root, entries)
    for d in sorted((root / "specs").glob("[0-9][0-9][0-9]-*")):
        for f in FEATURE_FILES:
            if not (d / f).is_file():
                errors.append(f"specs/{d.name}: missing {f}")
    # Section 10: adapters/ and labs/ catalogs match the registered adapters and lab profiles.
    errors += layout.check(root, sections)
    return errors, skips, {"requirements": len(known), "commits_checked": messages is not None}


def main() -> None:
    internal = resolve_internal_or_exit(ROOT)
    errors, skips, info = run(ROOT, internal)
    mode = "internal specification" if internal is not None else "public mode, manifest only"
    where = "specs/ and commit messages" if info["commits_checked"] else "specs/ (commit messages not checked)"
    ok = (
        f"spec-check OK ({mode}): {info['requirements']} requirements mapped, IDs in {where} known, "
        "adapters/ and labs/ match the code"
    )
    if skips:
        ok += f"; {len(skips)} check(s) SKIPPED (see above)"
    fail(errors, ok)


if __name__ == "__main__":
    main()
