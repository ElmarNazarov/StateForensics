"""Tests for the two modes of the spec gates: with the internal specification (SF_INTERNAL_DIR,
full checks plus manifest drift detection) and without it (SKIPPED plus manifest checks).
Everything runs on synthetic temp fixtures. Run: python -m pytest scripts/spec"""

from __future__ import annotations

import contextlib
import hashlib
import io
import json
import pathlib
import shutil
import sys
import tempfile
import unittest

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

import check
import manifest as mf
import trace as tr
from _common import (
    CONSTITUTION,
    MANIFEST,
    MASTER,
    REPORT,
    REQUIREMENTS,
    REVISION,
    SKIP_MESSAGE,
    TRACEABILITY,
    InternalDirError,
    internal_dir,
)
from readiness import READINESS_ITEMS
from test_layout import CONNECTOR, PLUGIN, PROFILES, adapter_readme

import yaml

MASTER_TEXT = (
    "# Demo spec\n\n| ID | Requirement | Acceptance |\n|---|---|---|\n"
    "| SF-FR-01 | Demo | works |\n\n- SD-01: revision recorded\n\n"
    "```text\n  adapters/{csv,kafka}\n  labs/{state-model}\n```\n"
)
CONSTITUTION_TEXT = "# Demo constitution\n\nDerived from the demo spec. Status: draft until owner approval (SD-01).\n\n1. Rule.\n"
CHECKLIST = "## Readiness\n\n" + "".join(f"- [x] {i} — done\n" for i in READINESS_ITEMS)


def sha(text: str) -> str:
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


class Fixture(unittest.TestCase):
    def setUp(self) -> None:
        self.tmp = pathlib.Path(tempfile.mkdtemp())
        self.root = self.tmp / "repo"
        self.internal = self.tmp / "kitchen"
        public = {
            "specs/001-demo/spec.md": "---\nstatus: ready\n---\n# 001 Demo\n\n- **SF-FR-01** — demo\n- **SD-01** — revision\n\n" + CHECKLIST,
            "specs/001-demo/plan.md": "# Plan\n",
            "specs/001-demo/tasks.md": "- [x] t\n",
            "specs/001-demo/test-plan.md": "| SF-FR-01 | `internal/demo_test.go::TestDemo` |\n",
            "specs/001-demo/acceptance.md": "# Acceptance\n",
            "internal/demo_test.go": "func TestDemo(t *testing.T) {}\n",
            "internal/sources/connector.go": CONNECTOR,
            "internal/lab/profiles.go": PROFILES,
            "internal/plugins/labprofile.go": PLUGIN,
            "adapters/README.md": "[csv](csv/README.md) [kafka](kafka/README.md)",
            "adapters/csv/README.md": adapter_readme("`csv-v1`"),
            "adapters/kafka/README.md": adapter_readme("`kafka-v1`", "partial"),
            "labs/README.md": "[state-model](state-model/README.md) [demo](demo/README.md) [plugin](plugin/README.md)",
            "labs/state-model/README.md": "# Model\n",
            "labs/demo/README.md": "- **Profile:** `demo@1`\n- **Fixture version:** `demo@1+fixture.1`\n\n`demo.replay@1` `drop_event`\n",
            "labs/plugin/README.md": "- **Profile:** `plugin-lab@1`\n",
        }
        for rel, text in public.items():
            self.put(self.root, rel, text)
        self.put(self.internal, MASTER, MASTER_TEXT)
        self.put(self.internal, CONSTITUTION, CONSTITUTION_TEXT)
        self.put(self.internal, REVISION, self.revision(sha(MASTER_TEXT)))
        self.write_registry(MASTER_TEXT)
        self.regenerate()

    def tearDown(self) -> None:
        shutil.rmtree(self.tmp)

    @staticmethod
    def put(base: pathlib.Path, rel: str, text: str) -> None:
        p = base / rel
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8", newline="\n")

    @staticmethod
    def revision(digest: str, status: str = "**draft — not owner-approved**", approval: str = "not approved") -> str:
        return (
            f"# Revision\n\n| Field | Value |\n|---|---|\n| Document | `x` |\n| Edition | 1.0-draft |\n| SHA-256 | `{digest}` |\n| Status | {status} |\n"
            f"\nSome text.\n\n## Approval record\n\n| Item | Status |\n|---|---|\n| This edition | {approval} |\n| Constitution | {approval} |\n"
        )

    def write_registry(self, master: str, extra: list[dict] | None = None, status: str = "verified") -> None:
        reqs = [{"id": "SF-FR-01", "kind": "FR"}, {"id": "SD-01", "kind": "SD"}] + [
            {"id": e["id"], "kind": mf.kind_of(e["id"])} for e in extra or []
        ]
        trace = [
            {"id": "SF-FR-01", "feature": "001-demo", "status": status, "tests": ["internal/demo_test.go::TestDemo"], "note": "n"},
            # evidence in the internal tree resolves through SF_INTERNAL_DIR
            {"id": "SD-01", "feature": "001-demo", "status": "verified", "evidence": [REVISION, CONSTITUTION]},
        ] + (extra or [])
        self.put(self.internal, REQUIREMENTS, yaml.safe_dump({"master_sha256": sha(master), "requirements": reqs}))
        self.put(self.internal, TRACEABILITY, yaml.safe_dump({"master_sha256": sha(master), "requirements": trace}))

    def regenerate(self) -> None:
        self.put(self.root, MANIFEST, mf.dumps(mf.build(self.internal)))

    def run_check(self, internal: bool, messages: list[tuple[str, str]] | None = None) -> tuple[list[str], list[str], str]:
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            errors, skips, _ = check.run(self.root, self.internal if internal else None, messages or [])
        return errors, skips, out.getvalue()

    def assertError(self, errors: list[str], fragment: str) -> None:
        self.assertTrue(any(fragment in e for e in errors), f"no error containing {fragment!r} in {errors}")


class InternalDirTest(Fixture):
    def test_default_absent_is_none(self) -> None:
        self.assertIsNone(internal_dir(self.root, {}))

    def test_default_dot_internal_is_used(self) -> None:
        shutil.copytree(self.internal, self.root / ".internal")
        self.assertEqual(internal_dir(self.root, {}), self.root / ".internal")

    def test_explicit_dir_absolute_and_relative(self) -> None:
        self.assertEqual(internal_dir(self.root, {"SF_INTERNAL_DIR": str(self.internal)}), self.internal)
        self.assertEqual(internal_dir(self.root, {"SF_INTERNAL_DIR": "../kitchen"}), self.root / "../kitchen")

    def test_explicit_dir_missing_files_is_an_error_not_a_skip(self) -> None:
        with self.assertRaises(InternalDirError):
            internal_dir(self.root, {"SF_INTERNAL_DIR": str(self.tmp / "nowhere")})


class PublicModeTest(Fixture):
    def test_passes_and_reports_skipped_checks(self) -> None:
        errors, skips, out = self.run_check(internal=False)
        self.assertEqual(errors, [])
        self.assertEqual(len(skips), len(check.INTERNAL_ONLY))
        self.assertEqual(out.count(SKIP_MESSAGE), len(check.INTERNAL_ONLY))

    def test_unknown_id_in_specs(self) -> None:
        self.put(self.root, "specs/001-demo/tasks.md", "- [x] SF-FR-42 done\n")
        errors, _, _ = self.run_check(internal=False)
        self.assertError(errors, "specs/001-demo/tasks.md: unknown requirement ID SF-FR-42")

    def test_unknown_id_in_commit_message(self) -> None:
        errors, _, _ = self.run_check(internal=False, messages=[("abc123", "fix(x): y\n\nRefs SD-99"), ("def", "SD-01")])
        self.assertEqual(errors, ["commit abc123: unknown requirement ID SD-99 (not in specs/revision-manifest.json)"])

    def test_manifest_missing(self) -> None:
        (self.root / MANIFEST).unlink()
        errors, _, _ = self.run_check(internal=False)
        self.assertEqual(errors, [f"{MANIFEST} missing"])

    def test_manifest_structure(self) -> None:
        m = json.loads((self.root / MANIFEST).read_text(encoding="utf-8"))
        m["requirements"].append({"id": "SF-FR-01", "kind": "NFR", "feature": "999-none", "status": "done"})
        m["constitution"]["sha256"] = "nope"
        self.put(self.root, MANIFEST, json.dumps(m))
        errors, _, _ = self.run_check(internal=False)
        for frag in ("duplicate requirement ID SF-FR-01", "kind 'NFR'", "invalid status 'done'", "specs/999-none missing", "constitution.sha256"):
            self.assertError(errors, frag)

    def test_readiness_uses_manifest_statuses(self) -> None:
        spec = self.root / "specs/001-demo/spec.md"
        self.put(self.root, "specs/001-demo/spec.md", spec.read_text(encoding="utf-8").replace("status: ready", "status: specified"))
        errors, _, _ = self.run_check(internal=False)
        self.assertError(errors, "SF-FR-01: verified but specs/001-demo is 'specified'")

    def test_layout_uses_manifest(self) -> None:
        shutil.rmtree(self.root / "adapters/kafka")
        errors, _, _ = self.run_check(internal=False)
        self.assertError(errors, "adapters/kafka: listed in specification section 10 but missing")

    def test_trace_summary_from_manifest(self) -> None:
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            line = tr.run(self.root, None)
        self.assertIn(SKIP_MESSAGE, out.getvalue())
        self.assertIn("verified=2", line)
        self.assertIn("revision-manifest.json", line)


class InternalModeTest(Fixture):
    def test_full_checks_pass_without_skips(self) -> None:
        errors, skips, out = self.run_check(internal=True)
        self.assertEqual(errors, [])
        self.assertEqual(skips, [])
        self.assertNotIn("SKIPPED", out)

    def test_missing_test_reference(self) -> None:
        self.put(self.root, "internal/demo_test.go", "package demo\n")
        errors, _, _ = self.run_check(internal=True)
        self.assertError(errors, "SF-FR-01: internal/demo_test.go does not define TestDemo")

    def test_drift_master_changed(self) -> None:
        self.put(self.internal, MASTER, MASTER_TEXT + "\nedited\n")
        errors, _, _ = self.run_check(internal=True)
        self.assertError(errors, "evidence is stale")
        self.assertError(errors, "drift: master specification SHA-256")

    def test_drift_constitution_changed(self) -> None:
        self.put(self.internal, CONSTITUTION, CONSTITUTION_TEXT.replace("draft until owner approval", "approved"))
        errors, _, _ = self.run_check(internal=True)
        self.assertError(errors, "drift: constitution SHA-256")
        self.assertError(errors, "drift: constitution status")

    def test_drift_revision_record(self) -> None:
        self.put(self.internal, REVISION, self.revision(sha(MASTER_TEXT), "approved"))
        errors, _, _ = self.run_check(internal=True)
        self.assertError(errors, "drift: master revision record")

    def test_drift_approval_record(self) -> None:
        self.put(self.internal, REVISION, self.revision(sha(MASTER_TEXT), approval="approved by the owner on 2026-12-24"))
        errors, _, _ = self.run_check(internal=True)
        self.assertError(errors, "drift: master approval record")

    def test_drift_new_id_and_status(self) -> None:
        self.write_registry(MASTER_TEXT, extra=[{"id": "SF-T-01", "feature": "001-demo", "status": "planned", "note": "n"}], status="implemented")
        errors, _, _ = self.run_check(internal=True)
        self.assertError(errors, "drift: SF-T-01 is in the internal registry but not in the manifest")
        self.assertError(errors, "drift: SF-FR-01 status is 'verified' in the manifest, 'implemented' internally")

    def test_regenerated_manifest_is_back_in_sync(self) -> None:
        self.put(self.internal, CONSTITUTION, CONSTITUTION_TEXT + "\n2. Another rule.\n")
        self.regenerate()
        errors, _, _ = self.run_check(internal=True)
        self.assertEqual(errors, [])

    def test_manifest_holds_ids_checksums_and_record_only(self) -> None:
        m = json.loads((self.root / MANIFEST).read_text(encoding="utf-8"))
        self.assertEqual(m["master"]["sha256"], sha(MASTER_TEXT))
        self.assertEqual(m["constitution"]["sha256"], sha(CONSTITUTION_TEXT))
        self.assertEqual(m["constitution"]["status"], "draft until owner approval (SD-01).")
        self.assertEqual(m["master"]["revision_record"]["Status"], "**draft — not owner-approved**")
        self.assertNotIn("Document", m["master"]["revision_record"])
        self.assertNotIn("Item", m["master"]["revision_record"])
        self.assertEqual(m["master"]["approval_record"], [{"item": "This edition", "status": "not approved"}, {"item": "Constitution", "status": "not approved"}])
        self.assertEqual(set(m["requirements"][0]), {"id", "kind", "feature", "status"})
        self.assertNotIn("Demo", (self.root / MANIFEST).read_text(encoding="utf-8"))  # no requirement text

    def test_trace_writes_report_into_internal_dir(self) -> None:
        tr.run(self.root, self.internal)
        self.assertTrue((self.internal / REPORT).is_file())
        self.assertFalse((self.root / REPORT).exists())


if __name__ == "__main__":
    unittest.main()
