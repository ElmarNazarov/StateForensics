"""SD-05 / SD-10: behaviour changes come with tests and a requirement ID.

Runs on a pull request (`--base` and `--head` commits; title, body and labels from the
PR_TITLE, PR_BODY and PR_LABELS environment variables). When the PR title or any commit is a
conventional `fix(...)` or `feat(...)` change that touches source code:

1. the pull request must add or change tests (test files, or new `#[test]` functions in Rust
   sources), unless it carries the `no-test-needed` label;
2. the PR title, body or a commit message must name a requirement ID (SF-FR/NFR/T-NN, SD-NN);
   every ID named anywhere in the PR (any change type) must exist in the public registry
   `specs/revision-manifest.json` of the head commit;
3. for a fix, with `--red-green`, the Go tests the PR adds or changes are run on the base
   commit (with the PR's test files copied in) and on the head commit: they must fail or not
   compile on base and pass on head. A test that passes on base does not reproduce the bug.
   Skipped tests or tests that need services absent in CI are reported as inconclusive.

Exit code 1 when a rule is broken. Usage:

    python scripts/spec/test_first.py --base BASE_SHA --head HEAD_SHA [--red-green]
"""

# ruff: noqa: S603, S607 -- runs git and the configured go command, never shell strings
from __future__ import annotations

import argparse
import dataclasses
import json
import os
import pathlib
import re
import shlex
import shutil
import subprocess
import sys
import tempfile

EXEMPT_LABEL = "no-test-needed"
REQ_ID = re.compile(r"\b(?:SF-(?:FR|NFR|T)-\d+|SD-\d+)\b")
CONVENTIONAL = re.compile(r"^(fix|feat)(?:\([^)]*\))?!?:\s")
SOURCE_EXT = {".go", ".rs", ".py", ".ts", ".tsx", ".js", ".mjs", ".cjs", ".svelte", ".vue", ".sql", ".proto"}
NON_SOURCE_DIRS = ("docs/", "specs/", ".github/", "benchmarks/results/")
TEST_FILE = re.compile(
    r"(?:^|/)(?:tests?|e2e|__tests__|testdata|fixtures)/"
    r"|_test\.go$|(?:^|/)test_[^/]*\.py$|_test\.py$|\.(?:test|spec)\.[cm]?[jt]sx?$"
)
RUST_TEST_ATTR = re.compile(r"^\+\s*#\[(?:[\w:]+::)?test\b")
GO_TEST_FUNC = re.compile(r"^func (Test\w+)\(\w+ \*testing\.T\)", re.M)
DEFAULT_GO_CMD = "go"
MANIFEST = "specs/revision-manifest.json"


@dataclasses.dataclass
class Commit:
    sha: str
    subject: str
    body: str = ""


@dataclasses.dataclass
class Result:
    errors: list[str] = dataclasses.field(default_factory=list)
    notes: list[str] = dataclasses.field(default_factory=list)
    kinds: set[str] = dataclasses.field(default_factory=set)
    needs_red_green: bool = False


def change_kind(subject: str) -> str | None:
    m = CONVENTIONAL.match(subject.strip())
    return m.group(1) if m else None


def is_test_file(path: str) -> bool:
    return bool(TEST_FILE.search(path))


def is_source_file(path: str) -> bool:
    if path.startswith(NON_SOURCE_DIRS) or is_test_file(path):
        return False
    return pathlib.PurePosixPath(path).suffix in SOURCE_EXT


def rust_tests_added(diff: str) -> bool:
    """True when a unified diff adds a #[test] (or #[tokio::test]) attribute."""
    return any(RUST_TEST_ATTR.match(line) for line in diff.splitlines())


def evaluate(
    commits: list[Commit],
    files: list[tuple[str, str]],
    title: str,
    body: str,
    labels: list[str],
    rust_test_paths: set[str] | None = None,
    known_ids: set[str] | None = None,
) -> Result:
    """The static rules. `files` are (status, path) pairs of the PR diff (A/M/D/R...).
    `known_ids` are the requirement IDs of the manifest; None skips that rule."""
    res = Result()
    texts = [title, body] + [c.subject + "\n" + c.body for c in commits]
    ids = sorted({m for t in texts for m in REQ_ID.findall(t or "")})
    if known_ids is not None and (unknown := [i for i in ids if i not in known_ids]):
        res.errors.append(
            "unknown requirement ID(s) " + ", ".join(unknown) + f" (not in {MANIFEST}); use an ID of the registry (SD-10)"
        )
    for s in [title] + [c.subject for c in commits]:
        if (k := change_kind(s)) is not None:
            res.kinds.add(k)
    if not res.kinds:
        res.notes.append("no fix(...) or feat(...) change: nothing to check")
        return res
    live = [p for st, p in files if not st.startswith("D")]
    sources = [p for p in live if is_source_file(p)]
    if not sources:
        res.notes.append("fix/feat change touches no source code: nothing to check")
        return res
    tests = [p for p in live if is_test_file(p)] + sorted(rust_test_paths or set())
    if ids:
        res.notes.append("requirement IDs: " + ", ".join(ids))
    else:
        res.errors.append(
            "a fix/feat change must name a requirement ID (SF-FR/NFR/T-NN or SD-NN) "
            "in the PR title, body or a commit message (SD-10)"
        )
    if EXEMPT_LABEL in labels:
        res.notes.append(f"label '{EXEMPT_LABEL}': the test rule is waived for this pull request")
        return res
    if not tests:
        res.errors.append(
            "fix/feat change to "
            + ", ".join(sources[:5])
            + (" ..." if len(sources) > 5 else "")
            + " adds or changes no test (SD-05). Add a failing test first, or ask a "
            f"maintainer for the '{EXEMPT_LABEL}' label with a reason in the PR body."
        )
    else:
        res.notes.append(f"{len(tests)} test file(s) changed")
        res.needs_red_green = "fix" in res.kinds
    return res


# --- red/green for Go tests -------------------------------------------------------------


def added_lines(diff_u0: str) -> list[int]:
    """New-file line numbers added by a -U0 diff of one file."""
    out: list[int] = []
    for m in re.finditer(r"^@@ -\S+ \+(\d+)(?:,(\d+))? @@", diff_u0, re.M):
        start, count = int(m.group(1)), int(m.group(2) or "1")
        out += range(start, start + count)
    return out


def touched_go_tests(source: str, lines: list[int]) -> list[str]:
    """Top-level Test functions of `source` whose span contains one of `lines`."""
    text = source.splitlines()
    names = []
    for m in GO_TEST_FUNC.finditer(source):
        start = source.count("\n", 0, m.start()) + 1
        end = start
        if not text[start - 1].rstrip().endswith("}"):  # not a one-line function
            end = next((i + 1 for i in range(start, len(text)) if text[i].startswith("}")), len(text))
        if any(start <= n <= end for n in lines):
            names.append(m.group(1))
    return names


def go_outcome(output: str, rc: int, names: list[str]) -> str:
    """pass | fail | skip | nobuild | none from `go test -json` output for the selected tests."""
    seen: dict[str, str] = {}
    for line in output.splitlines():
        try:
            ev = json.loads(line)
        except ValueError:
            continue
        if isinstance(ev, dict) and ev.get("Test") in names and ev.get("Action") in ("pass", "fail", "skip"):
            seen[ev["Test"]] = ev["Action"]
    if not seen:
        return "nobuild" if rc != 0 else "none"
    if "fail" in seen.values():
        return "fail"
    if "skip" in seen.values() or len(seen) < len(names):
        return "skip"
    return "pass"


def git(repo: str, *args: str) -> str:
    return subprocess.run(
        ["git", "-C", repo, *args], check=True, capture_output=True, text=True, encoding="utf-8", errors="replace"
    ).stdout


def run_go(go_cmd: str, workdir: str, pkg: str, names: list[str]) -> tuple[str, int]:
    pattern = "^(" + "|".join(names) + ")$"
    cmd = [a.replace("{dir}", workdir) for a in shlex.split(go_cmd)]
    cmd += ["test", "-count=1", "-json", "-run", pattern, "./" + pkg]
    p = subprocess.run(
        cmd, cwd=workdir, capture_output=True, text=True, encoding="utf-8", errors="replace", timeout=1200
    )
    return p.stdout + p.stderr, p.returncode


def red_green(repo: str, base: str, head: str, files: list[tuple[str, str]], go_cmd: str, runner=run_go) -> Result:
    res = Result()
    by_pkg: dict[str, list[str]] = {}
    for st, path in files:
        if st.startswith("D") or not path.endswith("_test.go"):
            continue
        src = git(repo, "show", f"{head}:{path}")
        diff = git(repo, "diff", "-U0", base, head, "--", path)
        names = touched_go_tests(src, list(range(1, src.count("\n") + 2)) if st.startswith("A") else added_lines(diff))
        pkg = str(pathlib.PurePosixPath(path).parent)
        by_pkg.setdefault(pkg, [])
        by_pkg[pkg] += [n for n in names if n not in by_pkg[pkg]]
    by_pkg = {k: v for k, v in by_pkg.items() if v}
    if not by_pkg:
        res.notes.append("red/green: no Go test functions added or changed; static rule only")
        return res
    tmp = tempfile.mkdtemp(prefix="sf-red-")
    wt = os.path.join(tmp, "base")
    git(repo, "worktree", "add", "--detach", wt, base)
    try:
        for st, path in files:
            pkg = str(pathlib.PurePosixPath(path).parent)
            in_pkg = any(pkg == p or pkg.startswith(p + "/testdata") for p in by_pkg)
            if not in_pkg or not (path.endswith("_test.go") or "/testdata/" in path):
                continue
            target = pathlib.Path(wt, path)
            if st.startswith("D"):
                target.unlink(missing_ok=True)
                continue
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(
                subprocess.run(["git", "-C", repo, "show", f"{head}:{path}"], check=True, capture_output=True).stdout
            )
        # A fix needs at least one reproducing package; other packages may only adjust tests.
        reproduced, already_green = False, []
        for pkg, names in sorted(by_pkg.items()):
            red = go_outcome(*runner(go_cmd, wt, pkg, names), names)
            green = go_outcome(*runner(go_cmd, repo, pkg, names), names)
            label = f"{pkg}: {', '.join(names)}"
            if green in ("fail", "nobuild"):
                # The ci jobs prove head is green with the engine and services they start; this
                # runner has neither, so a head failure here says nothing about test-first.
                res.notes.append(
                    f"red/green: {label} inconclusive (base {red}, head {green} without the engine "
                    "and services; the ci jobs verify head)"
                )
            elif red == "pass" and green == "pass":
                already_green.append(label)
            elif red in ("fail", "nobuild") and green == "pass":
                reproduced = True
                res.notes.append(f"red/green: {label} fails on base ({red}) and passes on head")
            else:
                res.notes.append(
                    f"red/green: {label} inconclusive (base {red}, head {green}); "
                    "it may need services that CI does not start"
                )
        for label in already_green:
            if reproduced:
                res.notes.append(f"red/green: {label} passes on base too (test adjustment)")
            else:
                res.errors.append(
                    f"red/green: {label} already passes on the base commit, so it does not reproduce the bug (SD-05)"
                )
    finally:
        subprocess.run(["git", "-C", repo, "worktree", "remove", "--force", wt], capture_output=True)
        shutil.rmtree(tmp, ignore_errors=True)
    return res


def load_pr(repo: str, base: str, head: str) -> tuple[list[Commit], list[tuple[str, str]], set[str]]:
    log = git(repo, "log", "--no-merges", "--format=%H%x1f%s%x1f%b%x1e", f"{base}..{head}")
    commits = [Commit(*rec.strip("\n").split("\x1f", 2)) for rec in log.split("\x1e") if rec.strip()]
    files = []
    for line in git(repo, "diff", "--name-status", "--no-renames", f"{base}...{head}").splitlines():
        st, _, path = line.partition("\t")
        files.append((st, path))
    rust = {
        p
        for st, p in files
        if p.endswith(".rs")
        and not st.startswith("D")
        and rust_tests_added(git(repo, "diff", f"{base}...{head}", "--", p))
    }
    return commits, files, rust


def load_known_ids(repo: str, head: str) -> set[str] | None:
    """Requirement IDs of the manifest at the head commit, or None when it has none."""
    try:
        data = json.loads(git(repo, "show", f"{head}:{MANIFEST}"))
    except (subprocess.CalledProcessError, ValueError):
        return None
    return {str(r.get("id")) for r in data.get("requirements", [])}


def parse_labels(raw: str) -> list[str]:
    raw = raw.strip()
    if raw.startswith("["):
        return [str(x.get("name", x)) if isinstance(x, dict) else str(x) for x in json.loads(raw)]
    return [x.strip() for x in raw.split(",") if x.strip()]


def main(argv: list[str] | None = None) -> int:
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--base", required=True)
    ap.add_argument("--head", required=True)
    ap.add_argument("--repo", default=".")
    ap.add_argument("--red-green", action="store_true", help="run touched Go tests on base and head for fixes")
    ap.add_argument(
        "--go-cmd",
        default=os.environ.get("SF_GO_CMD", DEFAULT_GO_CMD),
        help="command that runs go; {dir} is replaced by the checkout directory",
    )
    a = ap.parse_args(argv)
    repo = os.path.abspath(a.repo)
    base = git(repo, "merge-base", a.base, a.head).strip()
    commits, files, rust = load_pr(repo, base, a.head)
    known = load_known_ids(repo, a.head)
    res = evaluate(
        commits,
        files,
        os.environ.get("PR_TITLE", ""),
        os.environ.get("PR_BODY", ""),
        parse_labels(os.environ.get("PR_LABELS", "")),
        rust,
        known if known is not None else set(),
    )
    if known is None:
        res.errors.insert(0, f"{MANIFEST} is missing or invalid at the head commit; requirement IDs cannot be checked")
    if a.red_green and res.needs_red_green and not res.errors:
        rg = red_green(repo, base, a.head, files, a.go_cmd)
        res.errors += rg.errors
        res.notes += rg.notes
    for n in res.notes:
        print("note:", n)
    for e in res.errors:
        print(f"::error::{e}" if os.environ.get("GITHUB_ACTIONS") else f"ERROR: {e}")
    print("test-first: " + ("FAILED" if res.errors else "OK"))
    return 1 if res.errors else 0


if __name__ == "__main__":
    sys.exit(main())
