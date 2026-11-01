# Recovery lab

StateForensics proposes recoveries and rehearses them in a lab. It never executes them
against a live system: no API endpoint, CLI command or MCP tool exists for that.

## From finding to plan

`plan` synthesizes candidates from the approved action **catalog**. Actions are typed:
`replay_event`, `regenerate_projection`, `rerun_backfill`, `compensating_event`,
`recompute_view` and `manual_correction`. Each action carries an adapter, a target entity,
parameters, an idempotency key and the precondition hash of the evidence it was planned on.
Candidates are rejected, with the reason shown, when they:

- mutate a source directly (`direct mutation is forbidden by policy`);
- have unknown idempotency (blocked for manual review, never retried automatically);
- violate authority or dependencies, or carry a stale precondition.

The reference **model** then simulates the selected candidate. The best a model can give
is `MODEL_ONLY`.

## Rehearsal

After a reviewer approves the plan for `lab_rehearsal` (the approval is scoped, expires,
and is bound to the plan's input hash), `rehearse` runs it against the isolated fixture
profile `compose-demo@1`. The verdict is `LAB_VERIFIED` only if **every** check passes:

| Check | Meaning |
|---|---|
| `baseline_mismatch_observed` | the lab reproduces the mismatch before the action |
| `target_invariants_pass` | after the action the target entity matches |
| `untouched_invariants_hold` | no other rule or entity broke |
| `no_duplicate_effects` | no idempotency key produced more than one accepted effect |
| `idempotent_repeat` | running the plan again changes nothing |
| `fresh_rerun_identical` | a fresh lab reaches the same final state |
| `negative_control_fails` | a known-bad alternative is detected as failing |
| `no_live_side_effects` | every outbound record went to a mock target |
| `actual_lab_adapter` | the run used the lab adapter, not the model |

Other verdicts: `FAILED` (a check failed), `POLICY_DENIED`, `NEEDS_REVIEW` and `UNKNOWN`.

## What a verdict does not mean

`LAB_VERIFIED` is evidence about the lab, with its fidelity limits. Production may differ.
A person applies any real fix through their own change process. Afterwards,
`verify-current-state` re-reads the sources, read-only, and reports `RESOLVED`,
`STILL_MISMATCHED` or `INCONCLUSIVE`.
