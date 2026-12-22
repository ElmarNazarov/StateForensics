# Tasks — Operations, scale and release

Checked = implemented and verified by the tests listed in the test plan.

- [x] SF-FR-38 — verified (The PostgreSQL contract, purge and audit-chain tests run in the CI job postgres (just go-test-pg); they skip in just test without SF_TEST_PG_DSN.)
- [ ] SF-FR-39 — implemented (Worker pools, quotas, separate lab workers, Kafka and an optional ClickHouse index are tested (CI job team-profile against single-node Redpanda and ClickHouse containers). The Helm team profile is render- and lint-checked only and has not been installed on a real cluster.)
- [ ] SF-FR-40 — implemented (Tag-triggered pipeline (archives, SBOMs, checksums, cosign keyless signatures, draft release) is prepared but has never run: no tag has been pushed. GitHub marks release.yml as a failed run with a workflow-file error on pushes to main, which needs investigating before the first tag. Tagging and publishing need owner authority (SD-11).)
- [ ] SF-NFR-01 — implemented (Measured 100k rows (and 500k rows: 150.9 s parse+match+compare, exact coverage 1.0) on 8 CPUs / 15.6 GiB. The 1M-row run ran out of memory on that host, so the target is MEASURED_MISSED on this machine and not measured on the 8 vCPU / 32 GiB reference machine.)
- [ ] SF-NFR-03 — implemented (Measured 5002.8 accepted events/s for 905 s with a bounded backlog and no loss, but as a single-Docker-host simulation (3 worker containers sharing one host with the broker and database), not on the 3-node reference cluster.)
- [ ] SF-NFR-04 — implemented (Measured event-to-classification p95 8.5 s (p99 11.0 s) on one local node with 100k background lines per side; not measured at the team reference load (SF-NFR-03 topology).)
- [x] SF-NFR-17 — verified (Measured max 31.1 s over 3 trials (target 300 s) with production lease and reaper timings, one handler run per job, on the file store.)
- [ ] SF-NFR-18 — implemented (Measured only on a small file-store dataset (3000 documents, 1000 CAS objects): backup 3.9 s, restore 1.9 s, RPO bound 604 s, restored state compares equal. PostgreSQL, S3 and reference-size datasets are not measured.)
- [ ] SF-NFR-19 — implemented (Measured: critical engine set 90.5% (target 85%), Rust 91.3%, web 99.3%, Python 87.0%, but Go overall 71.0%. Verified only if the critical-set mapping in scripts/coverage/summarize.py is accepted as the scope of the target.)
- [ ] SF-NFR-22 — implemented (Fresh-clone install recorded by the maintainers (benchmarks/results/clean-install-20261221.json; it found and fixed a broken just go-build). No independent clean install by another person yet, and the Helm chart has not been installed on a cluster.)
- [x] SF-T-33 — verified (PostgreSQL tests run in the CI job postgres (just go-test-pg), not in just test.)
- [ ] SF-T-34 — implemented (Fresh-clone install with Compose recorded by the maintainers (benchmarks/results/clean-install-20261221.json); Helm only lint- and template-checked; no independent install, no cluster install, no signed release yet.)
