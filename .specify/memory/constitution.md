# StateForensics Constitution

Derived from Master Specification §16.2 (revision recorded in
`docs/specifications/MASTER_REVISION.md`). Status: approved by the owner; recorded on the owner's
written instruction of 2026-12-24 (SD-01; see `specs/001-governance/decisions.md`).

1. **Contracts over prose.** Expected behaviour comes from approved contracts and
   invariants (`schemas/`, `docs/specifications/requirements.yaml`), never from LLM
   text or accidental code. Unknown is reported as `UNKNOWN` / `BLOCKED`.
2. **AI proposes, deterministic code decides.** AI returns typed proposals with
   provenance; the deterministic engine, solver, policy or a human reviewer decides.
   No approval bypass, no AI-generated SQL/commands/endpoints.
3. **Contract-first.** REST/CLI/MCP, schemas, events, plugins and migrations are
   versioned; SDKs derive from `api/openapi.yaml`.
4. **Test-first** for algorithms, security checks, state machines, data integrity
   and bug fixes (Red → Green → Refactor). Spikes are marked and never merged
   unreviewed.
5. **Reproducibility.** Immutable inputs, seeds, versions and digests; offline replay
   for certified paths. Measured results are kept separate from targets.
6. **Privacy and least privilege.** No secrets in prompts, telemetry, artifacts,
   fixtures or logs. Project isolation, egress control, side-effect control, quotas.
7. **No infrastructure for its own sake.** ADRs record measured necessity and
   trade-offs.
8. **Open source hygiene.** Reproducible install, clear contracts, licensed synthetic
   samples, docs, no dependency on other pet projects.
9. **Honesty.** No fabricated approvals, tuned thresholds, hidden scope changes,
   silently ignored errors or hypotheses presented as facts. Lab success is never
   reported as live recovery.
10. **Human acceptance.** The maintainer owns acceptance; CI and agents never imitate
    independent human approval.
