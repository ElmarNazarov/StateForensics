# Tasks — Operations, scale and release

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-38 — verified
- [ ] SF-FR-39 — implemented (OIDC, RBAC and Helm exist; the ClickHouse/Kafka production profile is not built.)
- [ ] SF-FR-40 — planned (No signed release; requires owner authority (SD-11).)
- [ ] SF-NFR-01 — implemented (Not measured: no 1M-row run on the reference machine.)
- [ ] SF-NFR-03 — planned (Team streaming throughput not measured; no 3-node reference cluster.)
- [ ] SF-NFR-04 — planned (Latency target not measured.)
- [ ] SF-NFR-17 — implemented (Lease reaper exists; recovery time not measured.)
- [ ] SF-NFR-18 — implemented (Backup/restore commands exist; RPO/RTO not measured.)
- [ ] SF-NFR-19 — implemented (Coverage not measured.)
- [ ] SF-NFR-22 — implemented (No independent clean install yet.)
- [x] SF-T-33 — verified
- [ ] SF-T-34 — implemented (Helm chart lints; Compose stack and signed release not yet run end to end.)
