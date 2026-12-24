---
status: verified
---
# 014 Controlled cause-injection lab experiments

Status: see `specs/revision-manifest.json` (SF-FR-22 and SF-T-21 are mapped to this
folder; they were mapped to `007-evidence-investigation` before).

## Scope

Make `EXPERIMENT_SUPPORTED` reachable through a controlled, versioned lab intervention
(§8.4): an approved typed lab fault reproduces the finding's invariant violation from a
synthetic pre-fault state under matching preconditions, while a control run without the
fault does not. The result supports the hypothesis for that lab profile and fixture version
only; it is never a historical claim.

## Requirements

- **SF-FR-22** — Causal verification  
  Acceptance: distinguish observed correlation, mechanism supported, experimental support,
  unknown; interventions lab only
- **SF-T-21** — controlled synthetic intervention supports declared mechanism with
  experiment, no historical claim (FR22)
- Related: **SF-NFR-08** (007, cause support on a labelled holdout), **SF-FR-28** (008,
  isolated lab with synthetic state), **SF-NFR-13** (008, read-only, no production effect).

## Behaviour

1. A reviewer approves one experiment: finding (bound to its signature), hypothesis kind
   (one the latest investigation raised), typed lab fault (one the profile declares for that
   hypothesis; default: the first such fault by id) and lab profile. Approval kind
   `experiment`, scope `lab_experiment`, expiring like plan approvals. The reviewer must differ
   from the requester unless local self-approval is enabled; a rejection blocks.
2. A developer starts the experiment (job kind `experiment`, permission `lab.rehearse`).
   The approval is re-checked when the job runs; a changed finding signature is a conflict.
3. The service rebuilds the case, captures unaffected controls and tokenizes the case and
   control views (same rules as rehearsals, `specs/008-recovery-lab/decisions.md` D-008-1).
4. The lab runs two isolated runs from the same provisioned state, the target in its
   pre-fault (undelivered) state: one delivers the upstream event with the fault injected,
   one without (control).
5. The engine `experiment` oracle checks: the case outcome is a mismatch; the target holds the
   invariant in both pre-fault states; both runs started from the same state; the lab
   acknowledged the fault in the injected run only; the injected run shows the same rule,
   category and mismatch class as the case; the control run does not; unaffected entities did
   not change; every outbound effect is mocked. `reproduced` is true only if every check
   passes.
6. The experiment record keeps hypothesis, finding id and signature, fault, profile, fixture
   version, approval, checks, environment fingerprint, state digests and a CAS evidence
   artifact.
7. The next investigation reports completed experiments of the current signature to the
   explain step: a reproduced one raises the hypothesis to `EXPERIMENT_SUPPORTED` with ref
   `trial:<experiment id>` and a statement saying it is not a historical fact. Recovery
   trials stay recovery evidence (`reproduced: false`).

## Interfaces

- REST: `POST/GET /v1/projects/{project}/findings/{finding}/experiments`,
  `POST /v1/projects/{project}/findings/{finding}/experiments/approvals`
  (`contracts/experiments-api.md`).
- SDK: TypeScript `approveExperiment`, `runExperiment`, `experiments`; Python
  `approve_experiment`, `run_experiment`, `experiments`.
- MCP: `get_evidence_timeline` includes the finding's experiments (read-only).
- CLI: `stateforensics experiment approve|run|list FINDING_ID --hypothesis K [--fault F]
  [--profile P]`.
- Lab: `POST /v1/lab/{run}/reset` with `pre_fault`, `POST /v1/lab/{run}/deliver/{lab id}`
  (`specs/008-recovery-lab/contracts/lab-http.md`).

## Out of scope

- Any write to a production source, publication to a live topic, or free-form SQL/commands
  (CONTRIBUTING.md hard rules). Faults exist only in lab fixtures.
- Counterfactual claims about what happened in production.
- New MCP tools: the §9 tool list is fixed. Experiments are returned by the read-only
  `get_evidence_timeline`; approving or starting one stays a human/REST/CLI/SDK action.

## Readiness

Feature readiness before coding (SD-03); `just spec-check` verifies every ticked item.

- [x] Specify — this file lists the requirement IDs, scope and non-goals
- [x] Clarify — blocking questions are resolved in `decisions.md` (or none were raised)
- [x] Plan — `plan.md`
- [x] Checklist — review checklist (`checklists.md` where present, otherwise this list)
- [x] Tasks — `tasks.md`
- [x] Test plan — `test-plan.md` names the acceptance tests
- [x] Acceptance — `acceptance.md`
- [x] Analyze — `just spec-check` passes (no orphan IDs, references resolve)
