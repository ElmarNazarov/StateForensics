# Recovery lab

StateForensics proposes recoveries and rehearses them in a lab. It never executes them
against a live system: no API endpoint, CLI command or MCP tool exists for that.

## From finding to plan

`plan` works only for a `CONFIRMED_MISMATCH` finding; any other category returns
`INCONCLUSIVE` (409). It synthesizes candidates from the approved action **catalog**.
Actions are typed: `replay_event`, `regenerate_projection`, `rerun_backfill`,
`compensating_event`, `recompute_view` and `manual_correction`. Each action carries an
adapter, a target entity, parameters, an idempotency key, the precondition hash of the
evidence it was planned on and the indices of the actions it depends on.

A catalog entry declares, besides kind, adapter, effect and idempotency: `preconditions`
(`source_present`, `field_present`, `mismatch_class`, `authority_is`), `authority` (the source
it relies on), `depends_on`, `side_effects`, `max_entities` (1–1000),
`resource.max_seconds` (1–1800), `lab_profile` and an optional `rollback` that must name
another catalog action. An optional `constraints` block may lower the plan bounds. The
catalog is validated when a plan is created; an invalid catalog is `INVALID_INPUT` with every
problem listed.

Synthesis composes candidates from dependency closures, unions of two or three of them
(multi-kind plans) and alternative orders, within 10 candidates, 100 actions, 1,000 touched
entities, 30 minutes estimated lab time and 2 lab profiles. A candidate is rejected, with
every reason shown, when it:

- mutates a source directly (`direct mutation is forbidden by policy`);
- has unknown idempotency (blocked for manual review, never retried automatically);
- writes the authoritative source, or relies on or copies from a non-authoritative one;
- fails a precondition, runs an action before its dependency, or writes the same field
  twice without a declared order;
- touches more entities than an action's `max_entities`, or exceeds a plan bound.

`manual_correction` is never executed, by the model or a lab: it appears under
`manual_proposals` for a reviewer, and a plan with only a manual proposal is
`NEEDS_REVIEW`.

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

`rehearse` runs the selected candidate against an isolated fixture profile:
`compose-demo@1` (ERP order lines and warehouse reservations, the default) or
`shipping-demo@1` (orders and shipments). Both implement every executable action kind
through the approved-action SDK (`internal/lab/sdk`). The approval is checked three times: when the job is queued, when the
job starts, and again before the verdict is recorded on the plan. A reviewer's rejection, an
expired plan or an expired approval in between stops the rehearsal; a trial that already ran
stays on record, but the plan is not marked `REHEARSED`.

Before the lab runs, a stale-precondition guard checks the plan against two things:

- the case as its reconciliation saw it (frozen inputs, digest-checked), and
- the **current** evidence. When the plan is created, the case is also rebuilt from the
  current ledger, snapshot membership and crosswalk, and pinned together with the source
  specs, the unresolved gaps of those sources and the finding's state. The rehearsal
  rebuilds and compares that pin again.

If either changed, the plan becomes `STALE` (`CONFLICT`, re-plan), and the change is
recorded as a `plan.stale` audit event. Changes that count:

- a newer snapshot or a new event that changes a case entity's fields or presence;
- a crosswalk review that changes identities;
- an approved source spec revision;
- a new gap on one of the case's sources;
- a newer reconciliation that changed or superseded the finding.

Re-reading a source whose content is unchanged does not count: the pin ignores ingest
metadata such as batch ids and read times. A plan created before this pin existed is
`STALE`. If the case cannot be rebuilt at all, the guard fails closed with
`INCONCLUSIVE`. A missing CAS object (for example removed by retention) is also
`INCONCLUSIVE` (CLI exit 4), not an internal error.

The lab endpoint must be loopback or a host listed in `SF_LAB_ALLOW_HOSTS` (hostnames, IP
addresses or CIDR ranges), and redirects are not followed. Lab calls never use an HTTP(S)
proxy: `HTTP_PROXY` and `HTTPS_PROXY` are ignored, so a proxy cannot see trial tokens or
answer the handshake. The runner resolves the lab host itself, checks every address it gets
and connects only to a checked address, so a changed DNS answer cannot redirect lab traffic
(DNS rebinding). Rules for the addresses:

- `localhost` must resolve to loopback;
- an allowlisted hostname must resolve to loopback, private or link-local addresses, or to
  addresses an IP or CIDR entry of the allowlist covers;
- an IP literal must itself be allowed.

The endpoint must also answer `GET /v1/lab/profile` with the requested profile
and `"network": "isolated"`. Otherwise the rehearsal is refused with `POLICY_DENIED`. Every
other lab call is signed for its project and trial with `SF_LAB_SECRET` (HMAC-SHA256); the
lab refuses unsigned calls and runs of another project. Set the same secret on the control
plane and the lab (Helm: key `SF_LAB_SECRET` of `existingSecret`).

The lab services have no network route out. In Compose they sit alone on the `lab` network
(`internal: true`), which only the api and worker also join; in Helm a NetworkPolicy denies
all lab egress and admits ingress from the api and worker only. `just lab-isolation-check`
starts the Compose lab services and probes from inside the running lab containers: no default
route, no public name resolution, no outbound connection and no access to the core network,
while a runner-side probe reaches both lab profiles and an unsigned call is refused (CI job
`lab-isolation`). The Helm policy is checked as rendered by `just deploy-check`; enforcing
it needs a cluster CNI that implements NetworkPolicy.

The lab never receives case data. Logical ids become `<type>:lab-<token>`, restricted
(pii/secret) and identifier values become tokens of the same value class, source evidence
is dropped and event references are tokenized. If a real value would still reach the lab,
or tokenization would change any rule outcome, the rehearsal is refused and the trial is
`UNKNOWN`. Up to three unaffected entities (matched by the same rule) are sent as controls.

Each rehearsal runs, in separate lab namespaces: the plan (baseline read back first, then
the plan, then the plan again), a fresh rerun, the negative control, a restart halfway
through, the plan in reverse order, and the plan after a newer upstream version arrived.

The verdict is `LAB_VERIFIED` only if **every** check passes:

| Check | Meaning |
|---|---|
| `baseline_mismatch_observed` | the state read back from the lab reproduces the mismatch before the action |
| `controls_unchanged` | the unaffected control entities did not change |
| `unaffected_entities_unchanged` | no entity outside the plan's targets changed |
| `restart_safe` | a handler restart mid-plan followed by re-delivery gives the same state, no duplicate effect |
| `out_of_order_safe` | delivery in another order converges or is refused without damage |
| `newer_version_conflict_safe` | after a newer upstream version, the plan converges or is refused (stale precondition) without damage |
| `target_invariants_pass` | after the action the target entity matches |
| `untouched_invariants_hold` | no other rule or entity broke |
| `no_duplicate_effects` | no idempotency key produced more than one accepted effect |
| `idempotent_repeat` | running the plan again changes nothing |
| `fresh_rerun_identical` | a fresh lab reaches the same final state |
| `negative_control_fails` | a known-bad alternative ran in the lab and is detected as failing (one the lab refused or that changed nothing is "not executed", so the verdict is `UNKNOWN`) |
| `no_live_side_effects` | every outbound record went to a mock target |
| `all_actions_acknowledged` | the lab acknowledged every planned action of the main run and refused none; the planned count comes from the plan, not from the lab. A refused action (for example 409 "nothing to compensate" or a stale pin), or a missing acknowledgement ledger, makes the verdict `UNKNOWN` even when the target matches |
| `actual_lab_adapter` | the run used the lab adapter, not the model |
| `authority_unambiguous` | exactly one approved authority applies to each target field |

The engine derives `authority_unambiguous` from the rules and the before state; a caller
can only add ambiguity, never clear it. Other verdicts, in order of precedence:
`POLICY_DENIED` (a policy rejection in the lab), `NEEDS_REVIEW` (ambiguous authority),
`UNKNOWN` (no baseline mismatch or no targets, or a lab error), `FAILED` (a check failed)
and `MODEL_ONLY` (no actual lab run).

## Lab evidence and the plan manifest

A lab trial stores its verdict, checks, the environment fingerprint (profile, fixture
version, adapter and fault specs), digests of every lab state, a field-level effect diff
(in lab ids; `lab_targets` maps them back) and a CAS artifact with the oracle input, so the
verdict can be re-derived offline. `GET /recovery-plans/{plan}/manifest`
(`stateforensics manifest PLAN_ID`) returns the ValidatedPlan manifest
(`schemas/plan/validated-plan.v1.schema.json`): versions, candidates and rejected
alternatives, the action graph, the latest lab trial, effect diff, checks, limits, rollback,
risks, evidence digests and the read-only validation recipe. It never claims a globally
minimal correction or that a source changed.

## Lab trials are recovery evidence, not experiments

A rehearsal shows that a fix works in the lab. It does not show that the hypothesised cause
produced the mismatch: the fixture's replay adapter copies the authority value whatever the
cause. Investigations therefore list lab trials as recovery evidence
(`evidence: recovery_trial`, `reproduced: false`), and a trial never raises a hypothesis to
`EXPERIMENT_SUPPORTED`.

## Cause-injection experiments

`EXPERIMENT_SUPPORTED` needs a controlled cause-injection experiment:

```sh
stateforensics experiment approve FINDING_ID --hypothesis downstream_processing_failure   # reviewer
stateforensics experiment run FINDING_ID --hypothesis downstream_processing_failure       # developer
stateforensics experiment list FINDING_ID
```

A reviewer other than the requester approves one experiment, bound to the finding's
signature, a hypothesis the investigation raised, a typed lab fault that declares that
hypothesis (default: the profile's first such fault) and the lab profile. The lab provisions
the finding's entity (tokenized) in its pre-fault state, where the invariant holds, with the
same controls as a rehearsal, then delivers the upstream event once with the fault injected
and once without it. The experiment is reproduced only if the injected run shows the same
rule, category and mismatch class as the finding, the control run does not, both started
from the same state and nothing else changed. The next investigation then shows the
hypothesis as `EXPERIMENT_SUPPORTED`, with a reference `trial:<experiment id>`. The support
holds for that lab profile and fixture version only and says nothing about what happened in
production. A fixture that does not model the case reproduces nothing.

| Profile | Faults (hypotheses) |
|---|---|
| `compose-demo@1` | `handler_failure`, `partial_failure` (downstream_processing_failure); `duplicate_delivery` (duplicate_processing, redelivery); `drop_event` (unobserved_events) |
| `shipping-demo@1` | `handler_failure` (downstream_processing_failure); `duplicate_delivery` (duplicate_processing, redelivery); `drop_event` (unobserved_events) |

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
  If a source has none, the call fails with `INCONCLUSIVE` ("pull fresh snapshots first").

The cutoff is the time of the call. The re-reconciliation uses the same inputs as a
reconciliation run: a record with no observation at that cutoff (observed only later)
makes its target `SOURCE_GAP`, and unresolved identities make it `AMBIGUOUS_IDENTITY`, never
"expected record missing". The result names the batch used per source
(`source_batches`) and has a status and, unless verified, a reason:

| Status | Reason | Meaning |
|---|---|---|
| `VERIFIED_CURRENT_STATE` | — | every target invariant passes and no other invariant of the case or plan control regressed |
| `PARTIAL` | `UNAFFECTED_REGRESSION` | every target passes, but another invariant or control that passed at plan time no longer does |
| `PARTIAL` | `STILL_MISMATCHED` / `INCONCLUSIVE` | some targets pass, others are still mismatched / in another category |
| `UNKNOWN` | `STILL_MISMATCHED` | no target passes; a target is still `CONFIRMED_MISMATCH` (CLI exit 3) |
| `UNKNOWN` | `INCONCLUSIVE` | no target passes; a target is in another category (for example `SOURCE_GAP`) |
| `UNKNOWN` | `NOT_EVALUATED` | no target was evaluated |

Former values map as: `RESOLVED` → `VERIFIED_CURRENT_STATE`; `STILL_MISMATCHED` →
`UNKNOWN` (or `PARTIAL`) with reason `STILL_MISMATCHED`; `INCONCLUSIVE` → `UNKNOWN` (or
`PARTIAL`) with reason `INCONCLUSIVE`; `UNKNOWN` → `UNKNOWN` with reason `NOT_EVALUATED`.

`changes` records each target's outcome and field values at plan time and now;
`unaffected` lists the re-checked invariants. It never infers who changed a source or how,
and never calls a repair. CLI exit codes: 0 verified, 3 still mismatched, 4 otherwise.
