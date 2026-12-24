# Spec process and pull request gates

StateForensics follows the feature lifecycle of section 16.3 of the master specification:
specify, clarify, plan,
checklist, tasks, analyze, implement, converge, merge. Two parts of it are enforced by tools
rather than by review alone.

## Feature readiness before coding (SD-03)

Every feature folder `specs/NNN-short-name/` holds `spec.md`, `plan.md`, `tasks.md`,
`test-plan.md` and `acceptance.md`, and where needed `decisions.md`, `checklists.md` and
`contracts/`. `spec.md` starts with a front matter block that declares the folder status:

```markdown
---
status: ready
---
# 018 Short name
```

The statuses are those of section 16.3: `planned`, `specified`, `ready`, `implemented`,
`verified`, `accepted`, `blocked`. A research spike adds `spike: true`; a spike needs no
readiness checklist, but no requirement mapped to it may be implemented.

`spec.md` ends with a readiness checklist:

```markdown
## Readiness

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
```

`just spec-check` (`scripts/spec/check.py` with `scripts/spec/readiness.py`) fails when:

- a folder lacks a required file, the front matter, a valid status or a checklist item;
- a folder is `ready` or later and a checklist item is not ticked;
- a ticked item is not true: a file is missing or empty, `spec.md` lists no requirement
  IDs, `test-plan.md` names no test file that exists, or `decisions.md` still marks a
  question `BLOCKED` or `UNRESOLVED`;
- a requirement whose status (in the registry, published in `specs/revision-manifest.json`) is
  `implemented`, `verified` or `accepted` while its folder is not `ready` or later, fails its checklist, or is a spike;
- a folder claims `verified` or `accepted` while one of its requirements is not verified.

So the order is: write the spec, decisions, plan, tasks and test plan, tick the checklist and
set `status: ready`, and only then move a requirement past `specified`.

It also fails when a requirement ID used anywhere in `specs/` or in a commit message is not in
`specs/revision-manifest.json`, when a requirement is not mapped to exactly one feature folder
whose `spec.md` lists it, and when the `adapters/` and `labs/` catalogs do not match the code.

## Public and internal mode

The master specification, the constitution, the full requirement registry and the
traceability matrix are maintained outside this repository. The spec gates read them from the
directory named by `SF_INTERNAL_DIR`, with the same layout as there
(`$SF_INTERNAL_DIR/docs/specifications/requirements.yaml`,
`$SF_INTERNAL_DIR/.specify/memory/constitution.md`, ...). The default is `.internal/` at the
repository root, which git ignores. (`internal/` is the Go source tree, so it is not used.) A
relative `SF_INTERNAL_DIR` is taken from the repository root; a set `SF_INTERNAL_DIR` that lacks
one of the files is an error, not a skip.

The public record is [`specs/revision-manifest.json`](../../specs/revision-manifest.json):
every stable requirement ID with its kind, feature folder and status; the SHA-256 of the master
specification and of the constitution; the master revision record (edition, status and any
approval it records, copied verbatim); and the directories that section 10 lists under
`adapters/` and `labs/`. It holds no requirement text.

| Check | Public mode (CI) | With `SF_INTERNAL_DIR` |
|---|---|---|
| Manifest structure, IDs mapped once to a folder that lists them, valid statuses | runs | runs |
| Unknown IDs in `specs/` and commit messages; unknown IDs in a pull request (`sdd`) | runs | runs |
| Feature readiness against requirement statuses (SD-03), adapters/labs catalogs | runs (manifest) | runs (internal files) |
| Master checksum against the registry and the matrix (stale evidence) | SKIPPED | runs |
| Test and evidence references of the matrix resolve; unverified requirements have a note | SKIPPED | runs |
| Manifest drift: checksums, revision record, IDs, kinds, folders, statuses, section 10 lists | SKIPPED | runs (drift fails) |
| Traceability report (`just spec-trace`) | SKIPPED; summary from the manifest | written into `$SF_INTERNAL_DIR` |

A skipped check prints `SKIPPED: internal specification not available (set SF_INTERNAL_DIR)`
with its name (a notice in GitHub Actions) and the summary line counts it; it is never reported
as passed. After a change to the internal files, run `just spec-manifest` with
`SF_INTERNAL_DIR` set and commit the regenerated manifest; `just spec-check` with
`SF_INTERNAL_DIR` fails until the two agree.

## Test first (SD-05) and traceable changes (SD-10)

Every pull request runs the `sdd` workflow (`.github/workflows/sdd.yml`). It re-runs when
commits are pushed and when the PR title, body or labels change. Its test-first step,
`scripts/spec/test_first.py`, applies when the PR title or any commit is a conventional
`fix(...)` or `feat(...)` change that touches source code (Go, Rust, Python, TypeScript,
JavaScript, Svelte, SQL, protobuf outside `docs/` and `specs/`):

1. The PR must add or change tests: `*_test.go`, files under `tests/`, `e2e/`,
   `testdata/` or `fixtures/`, `test_*.py`, `*.test.ts`/`*.spec.ts`, or new `#[test]`
   functions in Rust sources.
2. The PR title, body or a commit message must name a requirement ID (`SF-FR-NN`,
   `SF-NFR-NN`, `SF-T-NN` or `SD-NN`). Every ID named in the PR, for any change type, must
   exist in `specs/revision-manifest.json` of the head commit.
3. For a `fix`, the Go test functions the PR adds or changes are run twice: on the base
   commit with the PR's test files copied in, and on the head commit. At least one package
   must fail (or not compile) on base, and all must pass on head. A test that already passes
   on the base commit does not reproduce the bug. Tests that skip, for example because they
   need a database or the engine binary that the job does not provide, are reported as
   inconclusive and do not fail the check. Rust, Python and web fixes get rules 1 and 2 only.

A maintainer can add the `no-test-needed` label to waive rule 1 and 3 for a change that
cannot have a meaningful test (say why in the PR body). Rule 2 always applies. Commits typed
`docs`, `test`, `refactor`, `build`, `ci`, `chore`, `perf` or `style` are not
checked; do not use them to hide a behaviour change.

Run it locally against `main` before you open a PR (Python 3.10+ and git; no other
dependencies; add `--red-green` if Go is available):

```sh
PR_TITLE="fix(api): ..." PR_BODY="Fixes SF-FR-35" python scripts/spec/test_first.py --base origin/main --head HEAD
```

The gates' own unit tests run with `just spec-test` and in the `sdd` job.

## Branch protection and required checks on `main`

`main` is protected (SD-06). The settings below were read from the GitHub API on 2026-12-22;
they are hosting settings, so check them again there after any change.

- **Required status checks** (workflow `ci`): `spec`, `rust`, `go`, `sql-live`,
  `postgres`, `python`, `web`, `web-e2e`, `parity`, `lint`, `supply-chain`,
  `coverage`, `audit`, `lab-isolation`, `team-profile`, `image`. They run on
  GitHub-hosted runners from a pinned checkout and pinned toolchains (SD-12).
- **No force-push and no deletion** of `main`.
- **Conversation resolution** is required before a merge.
- **No approving review is required** while the project has a single maintainer, and the
  rules are not enforced for administrators. Independent review is tracked as SD-08.

The `sdd` workflow and the newer `ci` jobs (`layout`, `suites`, `cli-windows`,
`secret-scan`, `alerts`, `helm-kind`, `compose-clean-install`) run on every pull request
but are not required checks yet; a maintainer adds them to the protection rule once they have
passed on `main`.

Passing checks do not replace review: semantic review of the spec and the change is required
in addition (SD-07), and `accepted` needs an independent reviewer (SD-08).
