# Contributing

1. Requirement IDs (`SF-FR-NN`, `SF-NFR-NN`, `SF-T-NN`, `SD-NN`) are stable: the full list,
   with each requirement's feature folder and status, is in
   [`specs/revision-manifest.json`](specs/revision-manifest.json). Never delete or reuse one;
   a change to a requirement goes through an [RFC](docs/rfcs/README.md).
2. Find or create the feature folder in `specs/NNN-*/`, and update `spec.md`, `tasks.md`
   and `test-plan.md` for the behaviour you change. The folder must be `ready` (front
   matter status and a complete readiness checklist) before a requirement in it is
   implemented; `just spec-check` enforces this (SD-03).
3. Write a failing test first (SD-05). It must cover the positive, negative,
   missing-information and denial cases that apply. For `fix(...)` and `feat(...)` pull
   requests the `sdd` check requires test changes and a requirement ID that exists in the
   manifest, and runs new Go tests of a fix on the base commit, where they must fail. See
   [the spec process guide](docs/guides/spec-process.md).
4. Implement, then run `just test`. It runs the spec gates and the Rust, Go, Python and
   web suites in pinned containers (ADR-0001). Run `just lint` too (gofmt, golangci-lint,
   Ruff, mypy, rustfmt, clippy); `just verify` runs both. A new dependency must pass
   `just license-check`, and coverage must stay above the floors checked by
   `just coverage`. Go, Rust and the web build run only inside the pinned Docker images
   (see [ADR-0001](docs/adr/0001-toolchain-and-build-environment.md)); the `just` recipes wrap
   them.
5. Say in the pull request which requirement statuses your change moves. `verified` needs
   passing tests or an artifact. `accepted` needs an independent reviewer. The maintainers
   update the requirement registry and regenerate the manifest.
6. If you change the API, update the route table in `scripts/spec/gen_openapi.py` and
   regenerate `api/openapi.yaml`.

Hard rules:

- No code path that writes to a production source, publishes to a live topic, runs free-form
  SQL or commands, or sends real messages or money. Recovery runs only in the lab (the state
  model or isolated fixture services).
- No secrets, credentials or real customer data in fixtures, prompts, logs or commits.
  Every fixture is synthetic.
- Mark measured and planned results explicitly. Do not claim a target as achieved without an
  artifact from `benchmarks/` or `tests/`.

The spec gates read the internal specification (the master specification and the full
requirement registry) only when `SF_INTERNAL_DIR` points to it; without it they run in public
mode and say which checks were skipped. Contributors do not need it. See
[the spec process guide](docs/guides/spec-process.md#public-and-internal-mode).

Commit style: Conventional Commits (`feat(scope): ...`, `fix(scope): ...`), one logical
change per commit.
