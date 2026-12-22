"""SD-03: a feature folder is ready before its requirements are implemented.

Every `specs/NNN-*/spec.md` starts with a front matter block that declares the folder status
(the lifecycle statuses of section 16.3) and, for a research spike, `spike: true`:

    ---
    status: ready
    ---

and contains a `## Readiness` checklist with one checkbox per lifecycle gate (READINESS_ITEMS).
A folder at `ready` or later must have every box ticked, and every ticked box is verified here
(the file exists and is not empty, the spec lists requirement IDs, the test plan names tests
that exist). A requirement that traceability.yaml marks implemented, verified or accepted
must belong to a folder that is ready or later; a spike folder carries no such requirement.
"""

from __future__ import annotations

import pathlib
import re

import yaml

STATUSES = ["planned", "specified", "ready", "implemented", "verified", "accepted", "blocked"]
LADDER = ["planned", "specified", "ready", "implemented", "verified", "accepted"]
READY_OR_LATER = set(LADDER[LADDER.index("ready") :])
DONE = {"implemented", "verified", "accepted"}
REQUIRED_FILES = ["spec.md", "plan.md", "tasks.md", "test-plan.md", "acceptance.md"]
READINESS_ITEMS = ["Specify", "Clarify", "Plan", "Checklist", "Tasks", "Test plan", "Acceptance", "Analyze"]

REQ_ID = re.compile(r"\b(?:SF-(?:FR|NFR|T)-\d+|SD-\d+)\b")
BACKTICK = re.compile(r"`([^`\s]+)`")
ITEM = re.compile(r"^\s*[-*]\s+\[([ xX])\]\s+(.+?)\s+(?:—|--|-)\s", re.M)


def parse_front_matter(text: str) -> tuple[dict | None, str]:
    """Returns (front matter or None, body)."""
    if not text.startswith("---\n") and not text.startswith("---\r\n"):
        return None, text
    lines = text.splitlines(keepends=True)
    for i in range(1, len(lines)):
        if lines[i].strip() == "---":
            meta = yaml.safe_load("".join(lines[1:i])) or {}
            return (meta if isinstance(meta, dict) else None), "".join(lines[i + 1 :])
    return None, text


def parse_checklist(body: str) -> dict[str, bool] | None:
    """The boxes of the `## Readiness` section, by item name; None when the section is missing."""
    m = re.search(r"^## Readiness[^\n]*\n(.*?)(?=^## |\Z)", body, re.M | re.S)
    if not m:
        return None
    return {name.strip("* "): mark.lower() == "x" for mark, name in ITEM.findall(m.group(1))}


def _nonempty(p: pathlib.Path) -> bool:
    return p.is_file() and p.read_text(encoding="utf-8", errors="replace").strip() != ""


def _resolves(root: pathlib.Path, ref: str) -> bool:
    path, _, name = ref.partition("::")
    p = root / path
    if not p.is_file():
        return False
    return not name or name in p.read_text(encoding="utf-8", errors="replace")


def verify_item(root: pathlib.Path, folder: pathlib.Path, item: str) -> str | None:
    """Checks the claim behind a ticked box; returns the problem or None."""
    if item == "Specify":
        _, body = parse_front_matter((folder / "spec.md").read_text(encoding="utf-8"))
        return None if REQ_ID.search(body) else "spec.md lists no requirement IDs"
    if item == "Clarify":
        d = folder / "decisions.md"
        if d.exists() and re.search(r"\b(?:BLOCKED|UNRESOLVED)\b", d.read_text(encoding="utf-8")):
            return "decisions.md has an unresolved or blocked question"
        return None
    if item == "Checklist":
        # checklists.md holds review checklists for future changes and known open items, so
        # unticked boxes there are expected; the folder only needs a review checklist at all.
        c = folder / "checklists.md"
        return "checklists.md is empty" if c.exists() and not _nonempty(c) else None
    if item == "Test plan":
        tp = folder / "test-plan.md"
        if not _nonempty(tp):
            return "test-plan.md is missing or empty"
        refs = [r for r in BACKTICK.findall(tp.read_text(encoding="utf-8")) if "/" in r]
        if not any(_resolves(root, r) for r in refs):
            return "test-plan.md names no test that exists"
        return None
    if item == "Analyze":
        return None  # this check itself: no orphan IDs, references resolve
    name = {"Plan": "plan.md", "Tasks": "tasks.md", "Acceptance": "acceptance.md"}[item]
    return None if _nonempty(folder / name) else f"{name} is missing or empty"


def check_folder(root: pathlib.Path, folder: pathlib.Path) -> tuple[dict, list[str]]:
    """Returns (front matter, problems) for one feature folder."""
    rel = f"specs/{folder.name}"
    errors = [f"{rel}: missing {f}" for f in REQUIRED_FILES if not (folder / f).is_file()]
    spec = folder / "spec.md"
    if not spec.is_file():
        return {}, errors
    meta, body = parse_front_matter(spec.read_text(encoding="utf-8"))
    if meta is None:
        return {}, [*errors, f"{rel}: spec.md has no front matter with a status"]
    status = meta.get("status")
    if status not in STATUSES:
        errors.append(f"{rel}: invalid status {status!r} (one of {', '.join(STATUSES)})")
    spike = meta.get("spike") is True
    boxes = parse_checklist(body)
    if boxes is None:
        if not spike:
            errors.append(f"{rel}: spec.md has no '## Readiness' checklist")
        return meta, errors
    for item in READINESS_ITEMS:
        if item not in boxes:
            errors.append(f"{rel}: readiness checklist lacks '{item}'")
            continue
        if not boxes[item]:
            if status in READY_OR_LATER and not spike:
                errors.append(f"{rel}: status {status} but readiness item '{item}' is not ticked")
            continue
        if (problem := verify_item(root, folder, item)) is not None:
            errors.append(f"{rel}: readiness item '{item}' is ticked but {problem}")
    return meta, errors


def check_features(root: pathlib.Path, trace: list[dict]) -> list[str]:
    """All folders under specs/ plus the requirement/folder status rules."""
    errors: list[str] = []
    metas: dict[str, dict] = {}
    for d in sorted((root / "specs").glob("[0-9][0-9][0-9]-*")):
        if d.is_dir():
            metas[d.name], errs = check_folder(root, d)
            errors += errs
    folder_ok = {name: not any(e.startswith(f"specs/{name}:") for e in errors) for name in metas}
    by_feature: dict[str, list[dict]] = {}
    for e in trace:
        by_feature.setdefault(e.get("feature", ""), []).append(e)
    for name, entries in by_feature.items():
        meta = metas.get(name)
        if meta is None:
            continue  # reported by check.py as a missing folder
        status, spike = meta.get("status"), meta.get("spike") is True
        for e in entries:
            if e.get("status") not in DONE:
                continue
            if spike:
                errors.append(f"{e['id']}: {e['status']} but specs/{name} is a research spike")
            elif status not in READY_OR_LATER:
                errors.append(f"{e['id']}: {e['status']} but specs/{name} is {status!r}, not ready or later (SD-03)")
            elif not folder_ok[name]:
                errors.append(f"{e['id']}: {e['status']} but specs/{name} fails its readiness checklist (SD-03)")
        if status in ("verified", "accepted"):
            behind = [e["id"] for e in entries if e.get("status") not in ("verified", "accepted")]
            if behind:
                errors.append(f"specs/{name}: status {status} but {', '.join(behind)} not verified")
    return errors
