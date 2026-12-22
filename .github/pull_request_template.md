## Requirement IDs

<!-- SF-FR/NFR/T and SD IDs this change implements or affects; link specs/NNN-*/ -->

## Spec and tasks

- Feature folder:
- Tasks closed:
- RFC: <!-- docs/rfcs/NNNN-*.md, required when this changes a requirement, adds or breaks an external surface (API, CLI, MCP, SDK, schema, bundle or plugin contract) or changes the security model; see docs/rfcs/README.md. Otherwise "not needed". -->

## Tests

- [ ] Failing test added before the fix / behaviour change (SD-05). The `sdd` check enforces this
      for `fix(...)` and `feat(...)` changes; a maintainer may add the `no-test-needed` label with a reason here.
- [ ] Feature folder is `ready` or later and its readiness checklist is complete (SD-03)
- [ ] `just test` passes
- [ ] `just spec-check` and `just spec-contract-check` pass

## Contract diff

<!-- schemas/, api/openapi.yaml, engine protocol, CLI exit codes, MCP tools -->

## Security impact

- [ ] No path writes to a production source, publishes to a live topic or runs free-form SQL/commands
- [ ] No secrets, credentials or real customer data in fixtures, logs or prompts

## Measured evidence

<!-- Mark measured vs planned. Link artifacts in benchmarks/ or tests/. -->
