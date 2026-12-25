# Tasks — Team profile

Checked = implemented and verified by the tests listed in the test plan.

- [x] Worker pools (core, lab) and `SF_WORKER_POOLS`
- [x] Per-project and per-pool running quotas, per-project queued quota
- [x] Kafka resume from checkpoint by partition, read-only checks on a live broker
- [x] No overlapping ingest jobs per source
- [x] Page-level PostgreSQL ledger append
- [x] Optional ClickHouse index with rebuild and tenant scoping
- [x] Compose team overlay, Helm lab worker / quotas / ClickHouse values, deploy-check
- [x] Helm lab worker secret scope and NetworkPolicy, placement and topology spread values
- [x] Multi-node kind check with Calico: spread, isolation probes, secret scope, node loss
- [x] PostgreSQL session guards: idle-in-transaction timeout and keepalives, so locks of a lost node are released
- [x] Multi-node check: cluster DNS spread over nodes, so the node-loss drill does not also take all of CoreDNS down
- [x] SF-NFR-03 measurement harness and a measured single-host artifact
- [ ] SF-NFR-03 on a real 3-node reference cluster
