# Recovery lab

StateForensics proposes recoveries and rehearses them in a lab. It never executes them
against a live system: no API endpoint, CLI command or MCP tool exists for that.

## From finding to plan

`plan` works only for a `CONFIRMED_MISMATCH` finding; any other category returns
`INCONCLUSIVE` (409). It synthesizes candidates from the approved action **catalog**.
Actions are typed: `replay_event`, `regenerate_projection`, `rerun_backfill`,
`compensating_event`, `recompute_view` and `manual_correction`. Each action carries an
adapter, a target entity, parameters, an idempotency key and the precondition hash of the
evidence it was planned on. Candidates are rejected, with the reason shown, when they:

- mutate a source directly (`direct mutation is forbidden by policy`);
- have unknown idempotency (blocked for manual review, never retried automatically);
- violate authority or dependencies, or carry a stale precondition.

The reference **model** then simulates the selected candidate. The best a model can give
is `MODEL_ONLY`.

A plan expires 24 hours after it is created. An expired plan cannot be approved, rehearsed
or exported (`CONFLICT`, "create a new plan").

## Approval

A reviewer other than the plan's author approves or rejects the plan with a scope:
`lab_rehearsal` or `export`. An approval is bound to the plan's input hash (candidates,
precondition hash, selected candidate) and expires 24 hours after it is given. A rejection,
in either scope, marks the plan `REJECTED`, which blocks rehearsal and export. A
`lab_rehearsal` approval is not export authority, and an `export` approval does not allow a
rehearsal.

## Rehearsal

`rehearse` runs the selected candidate against the isolated fixture profile
`compose-demo@1`. The approval is checked three times: when the job is queued, when the
job starts, and again before the verdict is recorded on the plan. A reviewer's rejection, an
expired plan or an expired approval in between stops the rehearsal; a trial that already ran
stays on record, but the plan is not marked `REHEARSED`.

Before the lab runs, a stale-precondition guard rebuilds the case. If the evidence changed
since planning, the plan becomes `STALE` (`CONFLICT`, re-plan). If the case cannot be
rebuilt at all, the guard fails closed with `INCONCLUSIVE`. A missing CAS object (for
example removed by retention) is also `INCONCLUSIVE` (CLI exit 4), not an internal error.

The lab endpoint must be loopback or a host listed in `SF_LAB_ALLOW_HOSTS`, redirects are
not followed, and the endpoint must answer `GET /v1/lab/profile` with the requested profile
and `"network": "isolated"`. Otherwise the rehearsal is refused with `POLICY_DENIED`.

The verdict is `LAB_VERIFIED` only if **every** check passes:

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
| `authority_unambiguous` | exactly one approved authority applies to each target field |

The engine derives `authority_unambiguous` from the rules and the before state; a caller
can only add ambiguity, never clear it. Other verdicts, in order of precedence:
`POLICY_DENIED` (a policy rejection in the lab), `NEEDS_REVIEW` (ambiguous authority),
`UNKNOWN` (no baseline mismatch or no targets, or a lab error), `FAILED` (a check failed)
and `MODEL_ONLY` (no actual lab run).

## Lab trials are recovery evidence, not experiments

A rehearsal shows that a fix works in the lab. It does not show that the hypothesised cause
produced the mismatch: the fixture's replay adapter copies the authority value whatever the
cause. Investigations therefore list lab trials as recovery evidence
(`evidence: recovery_trial`, `reproduced: false`) for the hypotheses whose intervention
they exercised, and a trial never raises a hypothesis to `EXPERIMENT_SUPPORTED`. That class
needs a lab intervention that injects the hypothesised cause and reproduces the mismatch.
No such cause-injection trial exists yet, so **no hypothesis reaches
`EXPERIMENT_SUPPORTED` today**.

## What a verdict does not mean

`LAB_VERIFIED` is evidence about the lab, with its fidelity limits. Production may differ.
A person applies any real fix through their own change process.

## Checking the live state

Afterwards, `verify-current-state` (permission `verify.current`) reconciles the plan's
targets against fresh data, read-only:

- With `source.ingest` permission it first re-reads every source of the finding's
  reconciliation (a normal read-only ingest, which appends to the ledger; a SQL source gets
  a new snapshot).
- Without it, it uses the newest batch of each source taken after the plan was created.
  If a source has none, the result is `INCONCLUSIVE` ("pull fresh snapshots first").

The cutoff is the time of the call. The re-reconciliation uses the same inputs as a
reconciliation run: a record with no observation at that cutoff (observed only later)
makes its target `SOURCE_GAP`, and unresolved identities make it `AMBIGUOUS_IDENTITY`, never
"expected record missing". The result names the batch used per source
(`source_batches`) and is one of `RESOLVED` (every target matched), `STILL_MISMATCHED` (a
target is still `CONFIRMED_MISMATCH`), `INCONCLUSIVE` (a target is in any other category or
was not evaluated) or `UNKNOWN` (no target evaluated). It never calls a repair.
