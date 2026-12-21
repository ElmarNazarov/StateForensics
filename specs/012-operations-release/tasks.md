# Tasks — Operations, scale and release

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-38 — verified
- [ ] SF-FR-39 — implemented (OIDC, RBAC and Helm exist; the ClickHouse/Kafka production profile is not built.)
- [ ] SF-FR-40 — implemented (Tag-triggered release workflow builds archives, SBOMs and checksums and signs them with cosign keyless into a draft release: `.github/workflows/release.yml`, `docs/guides/release.md`. Not executed: tagging and publishing need owner authority (SD-11).)
- [ ] SF-NFR-01 — implemented (Not measured: no 1M-row run on the reference machine.)
- [ ] SF-NFR-03 — planned (Team streaming throughput not measured; no 3-node reference cluster.)
- [ ] SF-NFR-04 — planned (Latency target not measured.)
- [ ] SF-NFR-17 — implemented (Lease reaper exists; recovery time not measured.)
- [ ] SF-NFR-18 — implemented (Backup/restore commands exist; RPO/RTO not measured.)
- [ ] SF-NFR-19 — implemented (Measured: critical set 90.5% vs 85% target; Go overall 71.0%, Rust 91.3%. Artifact `benchmarks/results/coverage-20261221.json`, `just coverage`, CI job `coverage` with regression floors.)
- [ ] SF-NFR-22 — implemented (Automated clean install from a fresh clone recorded in `benchmarks/results/clean-install-20261221.json`: found and fixed a broken `just go-build`, added `just example`; an independent person's install is still needed.)
- [x] SF-T-33 — verified
- [ ] SF-T-34 — implemented (Helm chart lints; Compose stack and signed release not yet run end to end.)
