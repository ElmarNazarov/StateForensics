"""Tests for the SD-05 test-first gate (test_first.py). Run: python -m pytest scripts/spec"""

# ruff: noqa: S603, S607 -- runs git and the configured go command, never shell strings
from __future__ import annotations

import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from typing import ClassVar

sys.path.insert(0, str(pathlib.Path(__file__).resolve().parent))

import test_first as tf

HAVE_GIT = shutil.which("git") is not None


def c(subject: str, body: str = "") -> tf.Commit:
    return tf.Commit("0" * 40, subject, body)


class ClassifyTest(unittest.TestCase):
    def test_change_kind(self) -> None:
        self.assertEqual(tf.change_kind("fix(api): page tokens"), "fix")
        self.assertEqual(tf.change_kind("feat!: drop v0"), "feat")
        self.assertEqual(tf.change_kind("feat(match)!: x"), "feat")
        for s in ("docs: x", "test(api): x", "chore: fix typo", "fixup! x", "refactor(fix): x"):
            self.assertIsNone(tf.change_kind(s), s)

    def test_test_and_source_files(self) -> None:
        for p in (
            "internal/api/routes_test.go",
            "crates/diff/tests/reconcile.rs",
            "ai/tests/test_ai.py",
            "scripts/license/test_check.py",
            "apps/web/src/lib/graph.test.ts",
            "apps/web/e2e/review.spec.ts",
            "internal/sources/testdata/a.csv",
            "tests/parity/compare.py",
        ):
            self.assertTrue(tf.is_test_file(p), p)
            self.assertFalse(tf.is_source_file(p), p)
        for p in ("internal/api/routes.go", "crates/diff/src/lib.rs", "ai/src/sf_ai/x.py", "apps/web/src/App.svelte"):
            self.assertTrue(tf.is_source_file(p), p)
            self.assertFalse(tf.is_test_file(p), p)
        for p in ("docs/guides/x.md", "justfile", "deploy/helm/values.yaml", "specs/001-governance/spec.md"):
            self.assertFalse(tf.is_source_file(p), p)

    def test_rust_inline_tests(self) -> None:
        self.assertTrue(tf.rust_tests_added("+    #[test]\n+    fn a() {}\n"))
        self.assertTrue(tf.rust_tests_added("+    #[tokio::test]\n"))
        self.assertFalse(tf.rust_tests_added("-    #[test]\n     #[test]\n+    #[cfg(test)]\n"))

    def test_labels(self) -> None:
        self.assertEqual(tf.parse_labels('[{"name": "no-test-needed"}, {"name": "ci"}]'), ["no-test-needed", "ci"])
        self.assertEqual(tf.parse_labels("a, b"), ["a", "b"])
        self.assertEqual(tf.parse_labels(""), [])


class EvaluateTest(unittest.TestCase):
    SRC: ClassVar[list[tuple[str, str]]] = [("M", "internal/api/routes.go")]
    TEST: ClassVar[list[tuple[str, str]]] = [("M", "internal/api/routes_test.go")]

    def test_not_a_behaviour_change(self) -> None:
        r = tf.evaluate([c("docs: guide")], self.SRC, "docs: guide", "", [])
        self.assertEqual((r.errors, r.kinds), ([], set()))

    def test_fix_without_source_change(self) -> None:
        r = tf.evaluate([c("fix(build): image name")], [("M", "justfile")], "", "", [])
        self.assertEqual(r.errors, [])

    def test_fix_without_test_fails(self) -> None:
        r = tf.evaluate([c("fix(api): x")], self.SRC, "fix(api): x", "Fixes SF-FR-01", [])
        self.assertEqual(len(r.errors), 1)
        self.assertIn("adds or changes no test", r.errors[0])

    def test_fix_without_requirement_id_fails(self) -> None:
        r = tf.evaluate([c("fix(api): x")], self.SRC + self.TEST, "fix(api): x", "no id here", [])
        self.assertEqual(len(r.errors), 1)
        self.assertIn("requirement ID", r.errors[0])

    def test_fix_with_test_and_id_passes(self) -> None:
        r = tf.evaluate([c("fix(api): x", "Refs SF-T-04")], self.SRC + self.TEST, "API fixes", "", [])
        self.assertEqual(r.errors, [])
        self.assertTrue(r.needs_red_green)

    def test_feat_needs_no_red_green(self) -> None:
        r = tf.evaluate([c("feat(api): x")], self.SRC + self.TEST, "", "SF-FR-01", [])
        self.assertEqual(r.errors, [])
        self.assertFalse(r.needs_red_green)

    def test_pr_title_alone_triggers(self) -> None:
        r = tf.evaluate([c("wip")], self.SRC, "fix(api): x", "SD-05", [])
        self.assertEqual(len(r.errors), 1)

    def test_deleted_test_does_not_count(self) -> None:
        r = tf.evaluate([c("fix(api): x")], [*self.SRC, ("D", "internal/api/old_test.go")], "", "SD-05", [])
        self.assertEqual(len(r.errors), 1)

    def test_rust_inline_test_counts(self) -> None:
        r = tf.evaluate(
            [c("fix(diff): x")], [("M", "crates/diff/src/lib.rs")], "", "SF-FR-11", [], {"crates/diff/src/lib.rs"}
        )
        self.assertEqual(r.errors, [])

    def test_unknown_requirement_id_fails(self) -> None:
        known = {"SF-FR-01", "SD-05"}
        r = tf.evaluate([c("fix(api): x", "Refs SF-FR-99")], self.SRC + self.TEST, "fix(api): x", "", [], None, known)
        self.assertTrue(any("unknown requirement ID(s) SF-FR-99" in e for e in r.errors))
        # also for changes that are not fix/feat: a typo in any ID is caught
        r = tf.evaluate([c("docs: x", "SD-77")], [("M", "docs/x.md")], "docs: x", "", [], None, known)
        self.assertTrue(any("SD-77" in e for e in r.errors))
        r = tf.evaluate([c("fix(api): x", "SF-FR-01")], self.SRC + self.TEST, "", "", [], None, known)
        self.assertEqual(r.errors, [])

    def test_exemption_label_waives_tests_not_ids(self) -> None:
        r = tf.evaluate([c("fix(api): x")], self.SRC, "", "SD-05", [tf.EXEMPT_LABEL])
        self.assertEqual(r.errors, [])
        r = tf.evaluate([c("fix(api): x")], self.SRC, "", "", [tf.EXEMPT_LABEL])
        self.assertEqual(len(r.errors), 1)
        self.assertIn("requirement ID", r.errors[0])


class GoHelpersTest(unittest.TestCase):
    SRC = (
        "package x\n\nfunc helper() {}\n\nfunc TestA(t *testing.T) {\n\tt.Log(1)\n}\n\nfunc TestB(t *testing.T) {\n}\n"
    )

    def test_added_lines(self) -> None:
        diff = "@@ -5,0 +6,2 @@\n+a\n+b\n@@ -9 +11 @@\n-x\n+y\n@@ -20,1 +21,0 @@\n-z\n"
        self.assertEqual(tf.added_lines(diff), [6, 7, 11])

    def test_touched_go_tests(self) -> None:
        self.assertEqual(tf.touched_go_tests(self.SRC, [6]), ["TestA"])
        self.assertEqual(tf.touched_go_tests(self.SRC, [10]), ["TestB"])
        self.assertEqual(tf.touched_go_tests(self.SRC, [3]), [])
        self.assertEqual(tf.touched_go_tests(self.SRC, [8]), [])  # blank line between functions
        self.assertEqual(tf.touched_go_tests("func TestC(t *testing.T) {}\n\n", [1, 2]), ["TestC"])

    def test_go_outcome(self) -> None:
        def ev(name: str, action: str) -> str:
            return json.dumps({"Action": action, "Test": name})

        self.assertEqual(tf.go_outcome(ev("TestA", "pass"), 0, ["TestA"]), "pass")
        self.assertEqual(tf.go_outcome(ev("TestA", "fail"), 1, ["TestA"]), "fail")
        self.assertEqual(tf.go_outcome(ev("TestA", "skip"), 0, ["TestA"]), "skip")
        self.assertEqual(tf.go_outcome(ev("TestA", "pass"), 0, ["TestA", "TestB"]), "skip")
        self.assertEqual(tf.go_outcome("x.go:3: undefined: Add\nFAIL x [build failed]", 1, ["TestA"]), "nobuild")
        self.assertEqual(tf.go_outcome("", 0, ["TestA"]), "none")


def fake_go(_cmd: str, workdir: str, pkg: str, names: list[str]) -> tuple[str, int]:
    """Stands in for `go test -json`: TestAdd passes when calc.go adds, fails otherwise."""
    calc = pathlib.Path(workdir, pkg, "calc.go")
    action = "pass" if not calc.exists() or "a + b" in calc.read_text(encoding="utf-8") else "fail"
    return "\n".join(json.dumps({"Action": action, "Test": n}) for n in names), 0 if action == "pass" else 1


@unittest.skipUnless(HAVE_GIT, "git not installed")
class RepoTest(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.repo = self._tmp.name
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.email", "dev@example.invalid")
        self.git("config", "user.name", "dev")
        self.write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a - b }\n")
        self.write("calc/calc_test.go", 'package calc\n\nimport "testing"\n\nfunc TestSub(t *testing.T) {}\n')
        self.write(tf.MANIFEST, json.dumps({"requirements": [{"id": "SF-FR-01"}, {"id": "SD-05"}]}))
        self.commit("feat(calc): add")
        self.base = self.git("rev-parse", "HEAD").strip()

    def tearDown(self) -> None:
        self._tmp.cleanup()

    def git(self, *args: str) -> str:
        return subprocess.run(["git", "-C", self.repo, *args], check=True, capture_output=True, text=True).stdout

    def write(self, path: str, text: str) -> None:
        p = pathlib.Path(self.repo, path)
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text(text, encoding="utf-8")

    def commit(self, msg: str) -> str:
        self.git("add", "-A")
        self.git("commit", "-q", "-m", msg)
        return self.git("rev-parse", "HEAD").strip()

    def add_test(self) -> None:
        self.write(
            "calc/calc_test.go",
            'package calc\n\nimport "testing"\n\nfunc TestSub(t *testing.T) {}\n\n'
            "func TestAdd(t *testing.T) {\n\tif Add(1, 2) != 3 {\n\t\tt.Fatal()\n\t}\n}\n",
        )

    def test_load_pr(self) -> None:
        self.add_test()
        self.write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
        head = self.commit("fix(calc): add adds\n\nSF-FR-01")
        commits, files, rust = tf.load_pr(self.repo, self.base, head)
        self.assertEqual([x.subject for x in commits], ["fix(calc): add adds"])
        self.assertIn("SF-FR-01", commits[0].body)
        self.assertEqual(sorted(files), [("M", "calc/calc.go"), ("M", "calc/calc_test.go")])
        self.assertEqual(rust, set())

    def test_red_green_reproducing_test(self) -> None:
        self.add_test()
        self.commit("test(calc): add adds")
        self.write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
        head = self.commit("fix(calc): add adds")
        _, files, _ = tf.load_pr(self.repo, self.base, head)
        r = tf.red_green(self.repo, self.base, head, files, "go", runner=fake_go)
        self.assertEqual(r.errors, [])
        self.assertIn("calc: TestAdd fails on base (fail) and passes on head", r.notes[0])
        self.assertNotIn("base", self.git("worktree", "list"))  # temporary worktree removed

    def test_red_green_test_that_already_passes(self) -> None:
        self.write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
        base = self.commit("fix(calc): add adds")
        self.add_test()
        self.write("calc/doc.go", "package calc\n")
        head = self.commit("fix(calc): doc")
        _, files, _ = tf.load_pr(self.repo, base, head)
        r = tf.red_green(self.repo, base, head, files, "go", runner=fake_go)
        self.assertEqual(len(r.errors), 1)
        self.assertIn("already passes on the base commit", r.errors[0])

    def test_red_green_needs_one_reproducing_package(self) -> None:
        self.add_test()
        self.write(
            "util/util_test.go", 'package util\n\nimport "testing"\n\nfunc TestUtil(t *testing.T) {\n\tt.Log(2)\n}\n'
        )
        self.write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
        head = self.commit("fix(calc): add adds")
        _, files, _ = tf.load_pr(self.repo, self.base, head)
        r = tf.red_green(self.repo, self.base, head, files, "go", runner=fake_go)
        self.assertEqual(r.errors, [])
        self.assertTrue(any("util: TestUtil passes on base too" in n for n in r.notes))

    def test_red_green_failing_on_head(self) -> None:
        self.add_test()
        head = self.commit("fix(calc): test only")
        _, files, _ = tf.load_pr(self.repo, self.base, head)
        r = tf.red_green(self.repo, self.base, head, files, "go", runner=fake_go)
        # Head is proven green by the ci jobs; here a head failure is only inconclusive.
        self.assertFalse(any("head" in e for e in r.errors))
        self.assertTrue(any("inconclusive" in n and "the ci jobs verify head" in n for n in r.notes))

    def test_main_without_manifest_fails(self) -> None:
        self.git("rm", "-q", tf.MANIFEST)
        head = self.commit("docs: drop manifest")
        old = {k: os.environ.get(k) for k in ("PR_TITLE", "PR_BODY", "PR_LABELS")}
        os.environ.update({"PR_TITLE": "docs: x", "PR_BODY": "", "PR_LABELS": "[]"})
        try:
            self.assertEqual(tf.main(["--repo", self.repo, "--base", self.base, "--head", head]), 1)
        finally:
            for k, v in old.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v

    def test_main_end_to_end(self) -> None:
        self.write("calc/calc.go", "package calc\n\nfunc Add(a, b int) int { return a + b }\n")
        head = self.commit("fix(calc): add adds")
        env = {"PR_TITLE": "fix(calc): add adds", "PR_BODY": "SF-FR-01", "PR_LABELS": "[]"}
        old = {k: os.environ.get(k) for k in env}
        os.environ.update(env)
        try:
            self.assertEqual(tf.main(["--repo", self.repo, "--base", self.base, "--head", head]), 1)
            os.environ["PR_LABELS"] = '[{"name": "no-test-needed"}]'
            self.assertEqual(tf.main(["--repo", self.repo, "--base", self.base, "--head", head]), 0)
            os.environ["PR_BODY"] = "SF-FR-77"
            self.assertEqual(tf.main(["--repo", self.repo, "--base", self.base, "--head", head]), 1)
        finally:
            for k, v in old.items():
                if v is None:
                    os.environ.pop(k, None)
                else:
                    os.environ[k] = v


if __name__ == "__main__":
    unittest.main()
