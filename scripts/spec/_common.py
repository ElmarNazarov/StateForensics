"""Shared loaders for the spec gates (stdlib + PyYAML)."""
from __future__ import annotations

import hashlib
import pathlib
import sys

import yaml

sys.stdout.reconfigure(encoding="utf-8")  # type: ignore[attr-defined]

ROOT = pathlib.Path(__file__).resolve().parents[2]
SPEC = ROOT / "docs/specifications"
STATUSES = ["planned", "specified", "ready", "implemented", "verified", "accepted", "blocked"]
FEATURE_FILES = ["spec.md", "plan.md", "tasks.md", "test-plan.md", "acceptance.md"]


def load(name: str) -> dict:
    return yaml.safe_load((SPEC / name).read_text(encoding="utf-8"))


def master_sha() -> str:
    return hashlib.sha256((SPEC / "technical-specification.md").read_bytes()).hexdigest()


def fail(errors: list[str], ok: str) -> None:
    if errors:
        for e in errors:
            print("ERROR:", e)
        print(f"{len(errors)} problem(s)")
        sys.exit(1)
    print(ok)
