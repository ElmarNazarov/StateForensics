# Benchmark results by requirement

Index of the measured artifacts in [`benchmarks/results/`](../../benchmarks/results/), one row
per non-functional requirement (SF-NFR-01…22). The method and the full numbers are in each
artifact and in [`benchmarks/README.md`](../../benchmarks/README.md); this page only maps them
to requirements and states what they do and do not show.

Status values:

- **measured**: an artifact meets the target, on the setup it names;
- **measured, not on the reference setup**: an artifact meets the target, but on a smaller or
  simulated setup than the specification's reference (for example one Docker host instead of
  three nodes);
- **measured-missed**: measured, and the target was not met;
- **not measured**: no benchmark artifact. Several of these requirements are properties
  checked by tests instead; the tests are listed in the `test-plan.md` of each
  feature folder under [`specs/`](../../specs/).

All data is synthetic. Results from 2026-12-19 to 2026-12-24, pinned containers, linux/amd64;
the Docker host had 20 logical CPUs and 15.6 GiB memory (below the 32 GiB reference) and was
shared with other work (the CPU and memory limits and the load average are in each artifact).

| Requirement | Target (short) | Measured | Status | Artifact |
|---|---|---|---|---|
| SF-NFR-01 | 1M rows per side, parse + exact match + compare ≤ 10 min on 8 vCPU / 32 GiB | 1M: 173.6 s (an earlier run under higher host load: 197.2 s), exact-match coverage 999,000/999,000, 1,000/1,000 planted mismatches, peak RSS service + engine 7.3 GiB; 500k: 99.6 s; 250k: 46.1 s; 100k: 17.4 s | **measured, not on the reference setup** (8 CPUs with a 12 GiB container limit on a 15.6 GiB host: smaller than the reference, which it still meets) | [`nfr01-scale-1000000-20261224T153549Z.md`](../../benchmarks/results/nfr01-scale-1000000-20261224T153549Z.md), [`nfr01-scale-1000000-20261224T125330Z.md`](../../benchmarks/results/nfr01-scale-1000000-20261224T125330Z.md), [`nfr01-scale-500000-20261224T124948Z.md`](../../benchmarks/results/nfr01-scale-500000-20261224T124948Z.md) |
| SF-NFR-02 | bounded fuzzy candidates, no full cross join | caps enforced (≤ 5 candidates in the fuzzy suite) | not measured (property tests) | — |
| SF-NFR-03 | 5k events/s for 15 min, 3-node reference | 5002.8 accepted events/s over 905 s, bounded backlog (max 27,604), no loss | **measured, not on the reference setup** (one Docker host, 3 worker containers) | [`nfr03-stream-20261221T204504Z.json`](../../benchmarks/results/nfr03-stream-20261221T204504Z.json) |
| SF-NFR-04 | event-to-classification p95 ≤ 10 s at reference load | p95 8,520 ms (load 14); p95 12,668 ms under heavy host load (load 286) | **measured, not on the reference setup** (local profile; missed under contention) | [`nfr04-latency-100000-20261221T203346Z.md`](../../benchmarks/results/nfr04-latency-100000-20261221T203346Z.md), [`nfr04-latency-100000-20261221T201805Z.md`](../../benchmarks/results/nfr04-latency-100000-20261221T201805Z.md) |
| SF-NFR-05 | same inputs, same digests | — | not measured (determinism tests) | — |
| SF-NFR-06 | 0 false definitive matches on a curated ambiguous/negative suite, 0 false LAB_VERIFIED | generated labelled suite v2, 104 cases: 104/104 exact, 0 false CONFIRMED (naive baseline: 20), 0 false LAB_VERIFIED (suite v1 with the same engine: 97/104, only the relabelled `partial_feed` records differ). Hand-authored unseen holdouts after their fixes (not blind): v1 3/32 false definitive (all U-11), v2 1/61 (V-06); both labelled not knowable from their inputs. Blind: v1 8/49, v2 8/68 | **measured-missed** on the curated unseen holdouts; **measured** on the generated suite | [`sfbench-labelled-v2-all-20261224T181453Z.md`](../../benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md), [`sfbench-all-20261224T181505Z.md`](../../benchmarks/results/sfbench-all-20261224T181505Z.md) (v1), [`sfbench-unseen-post-fix-20261224T125227Z.md`](../../benchmarks/results/sfbench-unseen-post-fix-20261224T125227Z.md), [`sfbench-unseen-v2-post-fix-20261224T125256Z.md`](../../benchmarks/results/sfbench-unseen-v2-post-fix-20261224T125256Z.md) |
| SF-NFR-07 | exact coverage ≥ 95 %; fuzzy precision ≥ 95 % | exact coverage 1.0000; fuzzy top-1 precision 1.0000 on all 10 cases (95 % CI 0.9943–1.0000) and on the locked holdout (CI 0.9854–1.0000); recall 0.9447 | **measured** (synthetic labels) | [`sfbench-fuzzy-all-20261221T235653Z.md`](../../benchmarks/results/sfbench-fuzzy-all-20261221T235653Z.md), [`sfbench-fuzzy-holdout-20261221T235704Z.md`](../../benchmarks/results/sfbench-fuzzy-holdout-20261221T235704Z.md) |
| SF-NFR-08 | cause support ≥ 70 % on eligible holdout | cause 20/20 on the generated cases including the locked generated holdout; abstained 6/6. Unseen holdouts check abstention only: v1 abstained on 3/5 abstain-labelled focus entities (2 had no finding), v2 on 3/3 | **measured**, on generator-family faults only | [`sfbench-labelled-v2-all-20261224T181453Z.md`](../../benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md), [`labelled-v2-holdout.lock`](../../benchmarks/labelled-v2-holdout.lock), [`holdout.lock`](../../benchmarks/holdout.lock), [`sfbench-unseen-v2-post-fix-20261224T125256Z.md`](../../benchmarks/results/sfbench-unseen-v2-post-fix-20261224T125256Z.md) |
| SF-NFR-09 | no false missing on incomplete feeds | 0 false CONFIRMED on pending / gap cases; on labelled suite v2 every entity of a partly read feed is `SOURCE_GAP` as labelled (`pending_late_gap` 20/20 exact) | **measured** (synthetic suite) | [`sfbench-labelled-v2-all-20261224T181453Z.md`](../../benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md), [`sfbench-all-20261219T112024Z.md`](../../benchmarks/results/sfbench-all-20261219T112024Z.md) (v1) |
| SF-NFR-10 | at-least-once, idempotent per source | — | not measured (tests) | — |
| SF-NFR-11 | ≥ 95 % fresh replay certified | 127/127 exportable findings exported and certified on the current engine (earlier 105/105) | **measured** (bundles of this deployment, not independent installs) | [`replay-all-20261224T153115Z.md`](../../benchmarks/results/replay-all-20261224T153115Z.md), [`replay-all-20261221T201706Z.md`](../../benchmarks/results/replay-all-20261221T201706Z.md) |
| SF-NFR-12 | offline replay without LLM or live connectors | — | not measured (example `examples/erp-demo/run.sh`) | — |
| SF-NFR-13 | zero production mutations or unauthorized egress | 0 live side effects in the benchmark | not measured as a benchmark (threat tests) | [`sfbench-all-20261219T112024Z.md`](../../benchmarks/results/sfbench-all-20261219T112024Z.md) (side effects row) |
| SF-NFR-14 | cross-project isolation, zero canary leaks | — | not measured (tests) | — |
| SF-NFR-15 | auditable approvals, retention, revoke | — | not measured (tests) | — |
| SF-NFR-16 | metadata API p95 ≤ 500 ms at 50 clients | p95 92.0 ms, p99 194.7 ms, 0 errors in 128,733 requests | **measured, not on the reference setup** (one node, file store; PostgreSQL not measured) | [`nfr16-api-50c-20261221T201939Z.md`](../../benchmarks/results/nfr16-api-50c-20261221T201939Z.md) |
| SF-NFR-17 | lost lease recovered ≤ 5 min, no duplicate effects | 31.0–31.1 s over 3 trials, one handler run each (file store); multi-node kind cluster with PostgreSQL: core node running an in-flight job killed, job re-queued and finished on a surviving node, all 6 jobs done 99 s after the kill | **measured** (file store; multi-node on kind, one Docker host) | [`sfops-20261221T192838Z.md`](../../benchmarks/results/sfops-20261221T192838Z.md), [`helm-multinode-20261224T123232Z.json`](../../benchmarks/results/helm-multinode-20261224T123232Z.json) |
| SF-NFR-18 | RPO ≤ 15 min, RTO ≤ 2 h | PostgreSQL + S3 CAS + S3 backup bucket at 5 %, 10 % and 25 % of the declared reference dataset (25 %: 500k ledger events, 71 MB CAS, 349 MB database): backup 11.3 s, restore into a fresh deployment 81.2 s, RPO bound 611 s, ledger / document / CAS digests equal, audit chain verified with signed anchors. Extrapolated to the reference size (2M ledger events, 286 MB CAS): RPO bound 652 s, RTO 425 s, 1.08 GB metadata snapshot, about 8 GiB peak heap. Earlier file-store run: backup 3.9 s, restore 1.9 s on 3,000 documents | **measured, not on the reference setup** (one Docker host; the reference size is extrapolated, not measured; the specification states no backup dataset size, so the reference is declared from the SF-NFR-01 workload) | [`nfr18-backup-pg-s3-20261224T122734Z.md`](../../benchmarks/results/nfr18-backup-pg-s3-20261224T122734Z.md), [`sfops-20261221T192838Z.md`](../../benchmarks/results/sfops-20261221T192838Z.md) |
| SF-NFR-19 | coverage ≥ 85 % on the critical engine set | critical set 92.84 %, Go 93.29 %, Rust 91.85 %, web 99.44 %, Python 87.30 % | **measured** (every component above the target) | [`coverage-20261224.json`](../../benchmarks/results/coverage-20261224.json) |
| SF-NFR-20 | keyboard, EN/RU, explicit states | — | not measured (Playwright + axe-core job `web-e2e`) | — |
| SF-NFR-21 | SBOM, licences, no open critical/high findings | — | not measured (CI job `supply-chain`) | — |
| SF-NFR-22 | independent clean install | fresh-clone install by the maintainers, each step's exit code; Helm chart installed on single-node and multi-node kind clusters in CI | **measured** by the maintainers only; no independent install, no production cluster | [`clean-install-20261221.json`](../../benchmarks/results/clean-install-20261221.json), [`helm-multinode-20261224T123232Z.json`](../../benchmarks/results/helm-multinode-20261224T123232Z.json) |

## Reproducing

Every recipe runs in pinned containers (ADR-0001) and writes a new timestamped artifact to
`benchmarks/results/`; nothing reaches a network outside the Docker host.

| Recipe | Requirements | Notes |
|---|---|---|
| `just bench` (split `public`, `holdout` or `all`) | SF-NFR-06, -08, -09 | labelled suite v2 (default); refuses to run if the generator changed the locked holdout |
| `just bench-v1` | SF-NFR-06, -08, -09 | original labelled suite v1 (`benchmarks/holdout.lock`), kept as historical evidence |
| `just bench-fuzzy` | SF-NFR-07 | `-fuzzy-threshold` for the sensitivity run |
| `just bench-replay` | SF-NFR-11 | |
| `just bench-ops` | SF-NFR-17, -18 | file store |
| `just bench-backup-drill` (scales, default `0.05,0.1,0.25`) | SF-NFR-18 | PostgreSQL, S3 CAS and S3 backup bucket in throwaway containers; extrapolates to the declared reference size |
| `just bench-scale 1000000` | SF-NFR-01 | ran within a 12 GiB container limit; `SF_BENCH_CPUS` (default 8) and `SF_BENCH_MEMORY` set the container limits |
| `just bench-latency` | SF-NFR-04 | |
| `just bench-api` | SF-NFR-16 | |
| `sh benchmarks/stream/run.sh` | SF-NFR-03 | see [`benchmarks/stream/README.md`](../../benchmarks/stream/README.md) |
| `just coverage-record` | SF-NFR-19 | `just coverage` checks the floors in CI |

Compare a new artifact with the one in the table by its `environment` block (CPUs, memory
limit, load average, commit) before drawing conclusions; a run on a busier or smaller host is
not comparable.

## Not measured yet

- SF-NFR-01 on the 8 vCPU / 32 GiB reference machine itself (met on a smaller host).
- SF-NFR-03 and SF-NFR-04 on a real 3-node team topology.
- SF-NFR-16 on PostgreSQL.
- SF-NFR-18 at the full reference size (measured up to 25 %, extrapolated beyond) and on
  separate hosts for the deployment and the backup bucket.
- SF-NFR-06 and SF-NFR-08 on cases written by someone outside the project; the two unseen
  holdouts were hand-authored in-project.
