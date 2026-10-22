# Instructions for AI coding agents

- Read `.specify/memory/constitution.md` and `docs/specifications/technical-specification.md`
  before changing behaviour. Requirement IDs (SF-FR/NFR/T, SD) are stable; never delete one.
- Every behaviour change: update the feature folder in `specs/NNN-*/`, add or adjust a
  failing test first, then implement. Keep `docs/specifications/traceability.yaml` in sync
  and run `just spec-check`.
- Never add a code path that writes to a production source, publishes to a live topic,
  executes free-form SQL/commands, or sends real money/messages. Recovery runs only in
  the lab (model or isolated fixture services).
- Never put secrets, credentials or real customer data into fixtures, prompts, logs or
  commits. Fixtures are synthetic.
- Do not create remote PRs, releases or pushes without explicit owner authority (SD-11).
- Mark measured vs. planned results explicitly; do not claim a target as achieved without
  an artifact from `benchmarks/` or `tests/`.
- Toolchains: Go, Rust and the web build run inside pinned Docker images
  (see `docs/adr/0001-toolchain-and-build-environment.md`); `just` recipes wrap them.
