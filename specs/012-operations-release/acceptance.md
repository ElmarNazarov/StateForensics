# Acceptance — Operations, scale and release

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- SF-FR-39: **implemented** — OIDC, RBAC and Helm exist; the ClickHouse/Kafka production profile is not built.
- SF-FR-40: **implemented** — Signed-release pipeline prepared (`.github/workflows/release.yml`); the owner tags and publishes (SD-11).
- SF-NFR-01: **implemented** — Not measured: no 1M-row run on the reference machine.
- SF-NFR-03: **planned** — Team streaming throughput not measured; no 3-node reference cluster.
- SF-NFR-04: **planned** — Latency target not measured.
- SF-NFR-17: **implemented** — Lease reaper exists; recovery time not measured.
- SF-NFR-18: **implemented** — Backup/restore commands exist; RPO/RTO not measured.
- SF-NFR-19: **implemented** — Measured 90.5% on the critical set (target 85%); the critical-set mapping in `scripts/coverage/summarize.py` needs reviewer acceptance.
- SF-NFR-22: **implemented** — Fresh-clone install recorded (`benchmarks/results/clean-install-20261221.json`); an independent install by another person is still required.
- SF-T-34: **implemented** — Helm chart lints; Compose stack and signed release not yet run end to end.
