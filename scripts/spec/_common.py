"""Shared loaders for the spec gates (stdlib + PyYAML).

The requirement registry, the master specification and the traceability matrix are kept
outside this repository. The gates read them from the directory named by SF_INTERNAL_DIR
(default: `.internal/` at the repository root, which is git-ignored), with the same relative
layout as the internal repository, for example
`$SF_INTERNAL_DIR/docs/specifications/requirements.yaml`.

When that directory is absent, a check that needs it prints a SKIPPED line and says so in its
summary; it never reports a pass for work it did not do. Checks that run on public data use
`specs/revision-manifest.json` (stable requirement IDs, checksums and revision facts).
"""

from __future__ import annotations

import hashlib
import json
import os
import pathlib
import sys

sys.stdout.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]

ROOT = pathlib.Path(__file__).resolve().parents[2]
ENV = "SF_INTERNAL_DIR"
DEFAULT_INTERNAL = ".internal"
MANIFEST = "specs/revision-manifest.json"
SKIP_MESSAGE = "SKIPPED: internal specification not available (set SF_INTERNAL_DIR)"
STATUSES = ["planned", "specified", "ready", "implemented", "verified", "accepted", "blocked"]
FEATURE_FILES = ["spec.md", "plan.md", "tasks.md", "test-plan.md", "acceptance.md"]

# Internal files, relative to the internal directory.
MASTER = "docs/specifications/technical-specification.md"
REQUIREMENTS = "docs/specifications/requirements.yaml"
TRACEABILITY = "docs/specifications/traceability.yaml"
REPORT = "docs/specifications/traceability-report.md"
REVISION = "docs/specifications/MASTER_REVISION.md"
CONSTITUTION = ".specify/memory/constitution.md"
REQUIRED_INTERNAL = (MASTER, REQUIREMENTS, TRACEABILITY, REVISION, CONSTITUTION)


class InternalDirError(Exception):
    """SF_INTERNAL_DIR is set but does not hold the internal specification."""


def internal_dir(root: pathlib.Path = ROOT, env: dict[str, str] | None = None) -> pathlib.Path | None:
    """The internal specification directory, or None when it is not available.

    An explicit SF_INTERNAL_DIR (relative paths are taken from the repository root) must hold
    every required file: a typo there is an error, not a silent skip. The default
    `<repo>/.internal` is optional.
    """
    env = os.environ if env is None else env
    raw = env.get(ENV, "").strip()
    if raw:
        d = pathlib.Path(raw)
        d = d if d.is_absolute() else root / d
        missing = [f for f in REQUIRED_INTERNAL if not (d / f).is_file()]
        if missing:
            raise InternalDirError(f"{ENV}={raw} lacks {', '.join(missing)}")
        return d
    d = root / DEFAULT_INTERNAL
    if all((d / f).is_file() for f in REQUIRED_INTERNAL):
        return d
    return None


def sha256(p: pathlib.Path) -> str:
    return hashlib.sha256(p.read_bytes()).hexdigest()


def load_yaml(p: pathlib.Path) -> dict:
    import yaml

    return yaml.safe_load(p.read_text(encoding="utf-8"))


def load_manifest(root: pathlib.Path = ROOT) -> dict:
    return json.loads((root / MANIFEST).read_text(encoding="utf-8"))


def skipped(what: str) -> str:
    """Prints the SKIPPED line for one check (and a notice in GitHub Actions); returns the line."""
    line = f"{SKIP_MESSAGE}: {what}"
    print(line)
    if os.environ.get("GITHUB_ACTIONS"):
        print(f"::notice title=SKIPPED::{what}: internal specification not available (set {ENV})")
        summary = os.environ.get("GITHUB_STEP_SUMMARY")
        if summary:
            with open(summary, "a", encoding="utf-8") as fh:
                fh.write(f"- {line}\n")
    return line


def fail(errors: list[str], ok: str) -> None:
    if errors:
        for e in errors:
            print("ERROR:", e)
        print(f"{len(errors)} problem(s)")
        sys.exit(1)
    print(ok)


def resolve_internal_or_exit(root: pathlib.Path = ROOT) -> pathlib.Path | None:
    try:
        return internal_dir(root)
    except InternalDirError as e:
        print("ERROR:", e)
        sys.exit(1)
