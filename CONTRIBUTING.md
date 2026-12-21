# Contributing

1. Read [AGENTS.md](AGENTS.md), the [constitution](.specify/memory/constitution.md) and the
   [specification](docs/specifications/technical-specification.md). Requirement IDs are
   stable. Never delete one.
2. Find or create the feature folder in `specs/NNN-*/`, and update `spec.md`, `tasks.md`
   and `test-plan.md` for the behaviour you change.
3. Write a failing test first (SD-05). It must cover the positive, negative,
   missing-information and denial cases that apply.
4. Implement, then run `just test`. It runs the spec gates and the Rust, Go, Python and
   web suites in pinned containers (ADR-0001). Run `just lint` too (gofmt, golangci-lint,
   Ruff, mypy, rustfmt, clippy); `just verify` runs both. A new dependency must pass
   `just license-check`, and coverage must stay above the floors checked by
   `just coverage`.
5. Keep `docs/specifications/traceability.yaml` truthful. `verified` needs passing tests or
   an artifact. `accepted` needs an independent reviewer. Mark measured and planned
   results explicitly.
6. If you change the API, update the route table in `scripts/spec/gen_openapi.py` and
   regenerate `api/openapi.yaml`.

Hard rules: no code path that writes to a production source, publishes to a live topic,
runs free-form SQL or commands, or sends real messages or money. No secrets or real
customer data in fixtures, prompts, logs or commits.

Commit style: Conventional Commits (`feat(scope): ...`, `fix(scope): ...`), one logical
change per commit.
