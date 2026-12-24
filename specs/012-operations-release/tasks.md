# Tasks — Operations, scale and release

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-38 — verified (Audit retention defaults to 90 days (SF_AUDIT_DAYS). The PostgreSQL contract, purge, audit-chain and upgrade tests run in the CI job postgres (just go-test-pg); they skip in just test without SF_TEST_PG_DSN. The cross-cutting suites under tests/ run in the CI job suites (just test-suites).)
- [ ] SF-FR-39 — implemented (Worker pools, quotas (with refusal, deferral and usage metrics), separate lab workers, Kafka and an optional ClickHouse index are tested (CI job team-profile against single-node Redpanda and ClickHouse containers). The Helm chart with team quotas is installed on a single-node kind cluster in the CI job helm-kind; it has not been installed on a multi-node or production cluster.)
- [ ] SF-FR-40 — implemented (Tag-triggered pipeline (archives, SBOMs, checksums, cosign keyless signatures, draft release) is prepared but has never run: no tag has been pushed. The workflow file passes actionlint. Tagging and publishing need owner authority (SD-11).)
- [ ] SF-NFR-01 — implemented (Measured 100k rows (and 500k rows: 150.9 s parse+match+compare, exact coverage 1.0) on 8 CPUs / 15.6 GiB. The 1M-row run ran out of memory on that host, so the target is MEASURED_MISSED on this machine and not measured on the 8 vCPU / 32 GiB reference machine.)
- [ ] SF-NFR-03 — implemented (Measured 5002.8 accepted events/s for 905 s with a bounded backlog and no loss, but as a single-Docker-host simulation (3 worker containers sharing one host with the broker and database), not on the 3-node reference cluster.)
- [ ] SF-NFR-04 — implemented (Measured event-to-classification p95 8.5 s (p99 11.0 s) on one local node with 100k background lines per side; not measured at the team reference load (SF-NFR-03 topology).)
- [x] SF-NFR-17 — verified (Measured max 31.1 s over 3 trials (target 300 s) with production lease and reaper timings, one handler run per job, on the file store.)
- [ ] SF-NFR-18 — implemented (Measured only on a small file-store dataset (3000 documents, 1000 CAS objects): backup 3.9 s, restore 1.9 s, RPO bound 604 s, restored state compares equal. PostgreSQL, S3 and reference-size datasets are not measured.)
- [ ] SF-NFR-19 — implemented (Measured: critical engine set 90.5% (target 85%), Rust 91.3%, web 99.3%, Python 87.0%, but Go overall 71.0%. Verified only if the critical-set mapping in scripts/coverage/summarize.py is accepted as the scope of the target.)
- [ ] SF-NFR-22 — implemented (Fresh-clone install recorded by the maintainers (benchmarks/results/clean-install-20261221.json); the README Compose team install from a fresh checkout runs in the CI job compose-clean-install, and the Helm chart is installed on a single-node kind cluster in the CI job helm-kind. No independent clean install by another person yet; no multi-node or production cluster.)
- [x] SF-T-33 — verified (PostgreSQL tests run in the CI job postgres (just go-test-pg), not in just test.)
- [ ] SF-T-34 — implemented (Compose clean install from a fresh checkout (CI job compose-clean-install) and Helm install with helm test on a single-node kind cluster (CI job helm-kind); fresh-clone record by the maintainers in benchmarks/results/clean-install-20261221.json. Missing: an independent install by another person and a signed release (no tag pushed; SD-11).)

## Regression fixes and test coverage

- [x] File store audit pruning: when the audit log rewrite fails after the checkpoint is saved, the in-memory trail drops the pruned events too, so reads and backups match a reload (SF-FR-38; `internal/storage/filestore_store_test.go::TestStoreFileStorePruneRewriteFailureKeepsBackupRestorable`)
- [x] Go behaviour and error-path tests across cmd/ and internal/ (table-driven, synthetic data, fault-injecting store wrappers, httptest fakes for ClickHouse, S3 and the REST API, a scripted read-only SQL driver); Go statement coverage is recorded in `benchmarks/results/coverage-*.json` (SF-NFR-19)
