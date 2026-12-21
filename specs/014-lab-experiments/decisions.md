# Decisions — Controlled cause-injection lab experiments

## D-014-1: Separate approval kind

A cause-injection experiment changes the evidence class of a hypothesis, so it needs its own
reviewer decision: approval `subject_kind: experiment`, `scope: lab_experiment`, input hash
over finding id, finding signature, hypothesis, fault and profile. A plan's
`lab_rehearsal` approval does not authorize an experiment.

## D-014-2: Reproduction means the same violation class, not the same values

The injected run must produce the same rule, category and mismatch class
(`actual_lt_expected`, `actual_gt_expected`, `differs`, `one_side_missing`) as the case. The
exact values need not match: a handler failure that reserves nothing reproduces "reserved
below the approved quantity" for any quantity. This is what §8.4 asks for ("reproduced effect
under matching preconditions") and keeps the claim narrow.

## D-014-3: The control run is mandatory

Without a fault-free control from the same pre-fault state, an experiment could "reproduce"
a violation the fixture always produces. `control_not_reproduced` and
`matching_preconditions` are required checks.

## D-014-4: A fixture that cannot model the system reproduces nothing

The pre-fault state must hold the invariant (`pre_fault_consistent`). A profile whose
pre-fault transformation does not touch the rule's sources (for example `shipping-demo@1`
applied to an ERP/warehouse case) leaves the mismatch in place, so the experiment completes
with `reproduced: false`; it never supports the hypothesis.

## D-014-5: Scope of the claim

The experiment note and the hypothesis statement name the profile and fixture version and
say the result is not a claim about what happened historically. Experiments of an earlier
finding signature are ignored.
