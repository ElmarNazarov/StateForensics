# Contract — experiment endpoints

## POST /v1/projects/{project}/findings/{finding}/experiments/approvals

Permission `plan.approve`. Body:

```json
{"hypothesis_kind": "downstream_processing_failure", "fault": "handler_failure",
 "profile": "compose-demo@1", "decision": "approve", "comment": "lab only"}
```

`fault` and `profile` are optional (defaults: the profile's first fault declaring the
hypothesis; the deployment's lab profile). `201` with the approval
(`subject_kind: experiment`, `scope: lab_experiment`, `input_hash`, `expires_at`). Errors:
`400 INVALID_INPUT` (hypothesis not raised by the investigation, fault does not test it,
unknown lab profile, bad decision), `400 UNSUPPORTED` (fault not implemented by the profile,
no typed fault for the hypothesis, no lab runner), `409 INCONCLUSIVE` (finding is not a
mismatch).

## POST /v1/projects/{project}/findings/{finding}/experiments

Permission `lab.rehearse`; honours `Idempotency-Key`. Body
`{"hypothesis_kind", "fault"?, "profile"?}`. `202` with a job of kind `experiment`; its
result is `{experiment_id, reproduced, finding_id}`. Errors: `403 APPROVAL_REQUIRED` (no valid
approval by another reviewer, or rejected), plus the approval errors above.

## GET /v1/projects/{project}/findings/{finding}/experiments

Permission `evidence.read`. `200 {"items": [Experiment]}` where `Experiment` is
`{id, project_id, finding_id, finding_signature, hypothesis_kind, fault, profile,
fixture_version, status (COMPLETED|ERROR), reproduced, checks, environment, state_digests,
artifact, approval_id, job_id, note, created_by, started_at, finished_at}`.
