"""Tests for the SD-03 readiness gate (readiness.py). Run: python -m pytest scripts/spec"""

from __future__ import annotations

import pathlib
import sys
import tempfile
import unittest

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

from readiness import READINESS_ITEMS, check_features, check_folder, parse_checklist, parse_front_matter

CHECKLIST = "## Readiness\n\n" + "".join(f"- [x] {i} — done\n" for i in READINESS_ITEMS)


def spec_text(status: str = "ready", checklist: str = CHECKLIST, extra: str = "", ids: str = "SF-FR-01") -> str:
    return f"---\nstatus: {status}\n{extra}---\n# 001 Demo\n\n## Requirements\n\n- **{ids}** — demo\n\n{checklist}"


class Repo:
    def __init__(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.root = pathlib.Path(self._tmp.name)
        (self.root / "internal").mkdir()
        (self.root / "internal/demo_test.go").write_text("func TestDemo(t *testing.T) {}\n", encoding="utf-8")

    def folder(
        self,
        name: str = "001-demo",
        spec: str | None = None,
        skip: tuple[str, ...] = (),
        test_plan: str = "| SF-FR-01 | `internal/demo_test.go::TestDemo` |\n",
    ) -> pathlib.Path:
        d = self.root / "specs" / name
        d.mkdir(parents=True)
        files = {
            "spec.md": spec if spec is not None else spec_text(),
            "plan.md": "# Plan\n",
            "tasks.md": "- [x] t\n",
            "test-plan.md": test_plan,
            "acceptance.md": "# Acceptance\n",
        }
        for f, text in files.items():
            if f not in skip:
                (d / f).write_text(text, encoding="utf-8")
        return d

    def close(self) -> None:
        self._tmp.cleanup()


def entry(status: str, feature: str = "001-demo", rid: str = "SF-FR-01") -> dict:
    return {"id": rid, "feature": feature, "status": status}


class ParseTest(unittest.TestCase):
    def test_front_matter(self) -> None:
        meta, body = parse_front_matter("---\nstatus: ready\nspike: true\n---\n# T\n")
        self.assertEqual(meta, {"status": "ready", "spike": True})
        self.assertEqual(body, "# T\n")

    def test_no_front_matter(self) -> None:
        self.assertEqual(parse_front_matter("# T\nStatus: x\n")[0], None)
        self.assertEqual(parse_front_matter("---\nstatus: ready\n# never closed\n")[0], None)

    def test_checklist(self) -> None:
        boxes = parse_checklist(
            "## Scope\n- [ ] Plan — other section\n## Readiness\n- [x] Plan — a\n- [ ] Test plan — b\n## Next\n- [x] Tasks — c\n"
        )
        self.assertEqual(boxes, {"Plan": True, "Test plan": False})
        self.assertIsNone(parse_checklist("## Scope\n"))


class FolderTest(unittest.TestCase):
    def setUp(self) -> None:
        self.repo = Repo()

    def tearDown(self) -> None:
        self.repo.close()

    def problems(self, **kw: object) -> list[str]:
        return check_folder(self.repo.root, self.repo.folder(**kw))[1]  # type: ignore[arg-type]

    def test_ready_folder_passes(self) -> None:
        self.assertEqual(self.problems(), [])

    def test_missing_required_file(self) -> None:
        errs = self.problems(skip=("plan.md",))
        self.assertIn("specs/001-demo: missing plan.md", errs)
        self.assertTrue(any("'Plan' is ticked but plan.md is missing" in e for e in errs))

    def test_missing_front_matter(self) -> None:
        self.assertEqual(
            self.problems(spec="# Demo\n\n" + CHECKLIST), ["specs/001-demo: spec.md has no front matter with a status"]
        )

    def test_invalid_status(self) -> None:
        self.assertTrue(any("invalid status 'done'" in e for e in self.problems(spec=spec_text("done"))))

    def test_missing_checklist(self) -> None:
        self.assertIn(
            "specs/001-demo: spec.md has no '## Readiness' checklist", self.problems(spec=spec_text(checklist=""))
        )

    def test_missing_checklist_item(self) -> None:
        cl = CHECKLIST.replace("- [x] Analyze — done\n", "")
        self.assertIn(
            "specs/001-demo: readiness checklist lacks 'Analyze'", self.problems(spec=spec_text(checklist=cl))
        )

    def test_unticked_item_blocks_ready(self) -> None:
        cl = CHECKLIST.replace("- [x] Tasks", "- [ ] Tasks")
        self.assertIn(
            "specs/001-demo: status ready but readiness item 'Tasks' is not ticked",
            self.problems(spec=spec_text(checklist=cl)),
        )

    def test_unticked_item_allowed_before_ready(self) -> None:
        cl = CHECKLIST.replace("- [x] Tasks", "- [ ] Tasks")
        self.assertEqual(
            self.problems(spec=spec_text("specified", checklist=cl), skip=("tasks.md",)),
            ["specs/001-demo: missing tasks.md"],
        )

    def test_ticked_specify_needs_requirement_ids(self) -> None:
        self.assertTrue(
            any("spec.md lists no requirement IDs" in e for e in self.problems(spec=spec_text(ids="nothing")))
        )

    def test_ticked_test_plan_needs_existing_tests(self) -> None:
        errs = self.problems(test_plan="| SF-FR-01 | `internal/demo_test.go::TestMissing` |\n")
        self.assertTrue(any("test-plan.md names no test that exists" in e for e in errs))

    def test_clarify_blocked_decision(self) -> None:
        d = self.repo.folder()
        (d / "decisions.md").write_text("D-1: retention period — BLOCKED on owner\n", encoding="utf-8")
        self.assertTrue(any("decisions.md has an unresolved" in e for e in check_folder(self.repo.root, d)[1]))

    def test_spike_needs_no_checklist(self) -> None:
        self.assertEqual(self.problems(spec=spec_text("planned", checklist="", extra="spike: true\n")), [])


class TraceTest(unittest.TestCase):
    def setUp(self) -> None:
        self.repo = Repo()

    def tearDown(self) -> None:
        self.repo.close()

    def test_implemented_requirement_in_ready_folder(self) -> None:
        self.repo.folder(spec=spec_text("implemented"))
        self.assertEqual(check_features(self.repo.root, [entry("verified")]), [])

    def test_implemented_requirement_in_specified_folder_fails(self) -> None:
        self.repo.folder(spec=spec_text("specified"))
        errs = check_features(self.repo.root, [entry("implemented")])
        self.assertIn("SF-FR-01: implemented but specs/001-demo is 'specified', not ready or later (SD-03)", errs)

    def test_planned_requirement_in_specified_folder_is_fine(self) -> None:
        self.repo.folder(spec=spec_text("specified"))
        self.assertEqual(check_features(self.repo.root, [entry("planned")]), [])

    def test_blocked_folder_is_not_ready(self) -> None:
        self.repo.folder(spec=spec_text("blocked"))
        self.assertTrue(check_features(self.repo.root, [entry("verified")]))

    def test_implemented_requirement_in_failing_folder(self) -> None:
        self.repo.folder(skip=("acceptance.md",))
        errs = check_features(self.repo.root, [entry("implemented")])
        self.assertIn("SF-FR-01: implemented but specs/001-demo fails its readiness checklist (SD-03)", errs)

    def test_spike_cannot_carry_implemented_requirement(self) -> None:
        self.repo.folder(spec=spec_text("implemented", extra="spike: true\n"))
        self.assertIn(
            "SF-FR-01: verified but specs/001-demo is a research spike",
            check_features(self.repo.root, [entry("verified")]),
        )

    def test_verified_folder_with_unverified_requirement(self) -> None:
        self.repo.folder(spec=spec_text("verified", ids="SF-FR-01 SF-FR-02"))
        errs = check_features(self.repo.root, [entry("verified"), entry("implemented", rid="SF-FR-02")])
        self.assertIn("specs/001-demo: status verified but SF-FR-02 not verified", errs)


if __name__ == "__main__":
    unittest.main()
