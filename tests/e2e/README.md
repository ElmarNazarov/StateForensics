# CLI end to end

`TestCLIFromInitToReplayWithFourEyes` builds `cmd/cli` and runs the binary as three people
against one team deployment on `examples/erp-demo`: `init` → `project add-member` →
`source validate` (register) → `source approve` refused for the author and accepted from a
second admin (four eyes) → `snapshot pull` → `rules apply` / `rules approve` (author refused,
reviewer accepted) → `reconcile run` (exit 3 on the known confirmed mismatch) → `findings` →
`explain` → `plan` → `approve --scope export` (author refused, reviewer accepted) → `export`
→ offline `replay`: exit 4 without the deployment's public key, verified and reproduced with
`--trusted-key`, and a tampered bundle fails.

Requirements: §9 (CLI), §17.1 (exit codes), SF-FR-01 (four-eyes approvals), SF-FR-38
(durable flow), bundle replay (009). The local personal-mode flow (self-approval) stays in
`examples/erp-demo/run.sh` (CI job `go`).
