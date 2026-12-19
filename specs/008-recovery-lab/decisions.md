# Decisions — Recovery planning and lab rehearsal

No ADR number was assigned for this work package; the decisions are recorded here.

## D-008-1: The lab receives tokenized state, not case data

The lab may be a remote host on `SF_LAB_ALLOW_HOSTS`. Real projected case state (business
keys, restricted values, event ids) must not reach it. The service tokenizes logical ids,
restricted (pii/secret) values and identifier-class values with an HMAC keyed by the project
salt and the plan (or experiment) id, keeps value classes, drops evidence and tokenizes event
references. Tokens are keyed on the value alone so equal values stay equal across sources.
Two checks fail closed: a canary check (no real id, evidence reference or restricted value of
four or more characters remains in the payload) and an outcome-preservation check (every
rule outcome — category and mismatch class — of the targets and controls is the same on the
real and the tokenized state). A tokenization that changes an ordering comparison on a
restricted value therefore refuses the lab run instead of producing a wrong verdict.

Alternative rejected: synthesizing fresh values per value class. It cannot guarantee the
same rule outcome without re-implementing the rule semantics outside the engine.

## D-008-2: Per-trial HMAC instead of mTLS for runner → lab calls

Each call carries `X-SF-Lab-Project`, `X-SF-Lab-Trial` and
`Authorization: Bearer hex(HMAC-SHA256(SF_LAB_SECRET, "sf-lab/v1\n"+project+"\n"+trial))`.
A run id must start with `<trial>-` and a run is visible only to the project that created it.
The secret is shared by the control plane and the lab deployment (Compose default for local
demos only, Helm `existingSecret`). The profile handshake stays unauthenticated (it carries no
data). mTLS would need a CA per deployment; it can be added on top later.

## D-008-3: Baseline, controls and negative control are lab facts

`baseline_mismatch_observed` is computed on the state read back from the lab and must match
the provisioned outcome; without it the verdict is `UNKNOWN`. Controls are MATCHED entities
of the same rule and entity type chosen by a keyed hash (deterministic per plan, at most 3).
A negative control that the lab refused or that changed nothing is reported as not executed
and yields `UNKNOWN`, never a pass.

## D-008-4: Restart, reorder and newer-version runs

Every rehearsal also runs: first half of the plan, handler restart (in-memory state lost,
durable ledger kept), whole plan again; the plan in reverse order (dependencies refused with
409 count as a safe refusal); and a newer upstream version of every target before the plan
pinned to the baseline authority version (a 409 refusal with unchanged state is safe). A
failure in any of them is `FAILED`.

## D-008-5: verify-current-state vocabulary

The spec's post-human statuses `VERIFIED_CURRENT_STATE / PARTIAL / UNKNOWN` replace the
former `RESOLVED / STILL_MISMATCHED / INCONCLUSIVE / UNKNOWN`. The former meanings survive as
the `reason` (see spec.md for the mapping). `PARTIAL` means some but not all target
invariants pass, or every target passes while another invariant of the case or a plan
control regressed (`UNAFFECTED_REGRESSION`).

## D-008-6: Catalog validated at plan time

The rule schema keeps `catalog` as an object; the engine op `validate_catalog` checks it when
a plan is created. Rule-set creation does not validate the catalog yet (a later change can call
the same op from `CreateRuleSet`).

## D-008-7: Bounds

Synthesis bounds are hard maxima (10 candidates, 100 actions, 1,000 entities, 1,800 s, 2
labs); a catalog `constraints` block can only lower them. The service additionally bounds a
lab rehearsal or experiment with `LabTimeout` (default and maximum 30 minutes) and
`MaxLabs` concurrent lab runs (default and maximum 2).
