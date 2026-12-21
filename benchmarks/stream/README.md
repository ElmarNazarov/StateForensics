# Stream throughput benchmark (SF-NFR-03)

SF-NFR-03: 5k synthetic events/s sustained for 15 minutes on a 3-node reference cluster, payload
1 KiB with 10 logical fields; measure accepted throughput and backlog, no unbounded queue.

`sh benchmarks/stream/run.sh` starts the stack in `docker-compose.yml` and runs
`benchmarks/streambench`:

- a single-node Redpanda broker and a PostgreSQL 17 container, both local and thrown away;
- **three core worker containers** (`SF_WORKER_POOLS=core`, 4 CPUs and 1 GiB each, one job at a
  time) standing in for three nodes, and one connector (polls every 2 s);
- the driver creates a project with three `kafka-v1` sources (one topic each, 4 partitions),
  produces synthetic events at a fixed rate (about 1 KiB, 10 logical fields: event id, event
  time and eight business fields), and every 10 s counts **accepted** events (durably appended
  to the PostgreSQL ledger) and **backlog** (acknowledged by the broker minus accepted).

The ingest path is the production one: connector → lease queue → worker → `kafka-v1` read
from the checkpoint → engine normalisation → page-level ledger append → checkpoint commit.
Producing happens only in the driver, against the local broker.

## Result (measured, 2026-12-21)

Reference artifact: `benchmarks/results/nfr03-stream-20261221T204504Z.json` (docker stats:
`nfr03-stream-docker-stats-20261221T202808Z.jsonl`, worker warnings:
`nfr03-stream-warnings-20261221T202808Z.log`).

| Metric | Value |
|---|---|
| Measured window (after 60 s warm-up) | 908 s |
| Offered rate | 5000 events/s |
| Sustained accepted rate | **5002.8 events/s** |
| 10 s window rate p50 / p05 / min | 5081 / 4167 / 3467 events/s |
| Max backlog | 27 604 events (about 5.5 s of input) |
| Backlog trend over the window | +0.6 events/s (bounded) |
| Drain after the producer stopped | ≤ 10 s (one sampling interval) |
| Produced = accepted, produce failures | 4 828 605 = 4 828 605, 0 |
| Worker CPU, average of 1-min samples | 39 % / 39 % / 26 % of one core |

All five gates in the artifact hold (sustained ≥ 99 % of target, bounded backlog, drained,
no loss, window ≥ 15 min).

An earlier run (`nfr03-stream-20261221T202655Z.json`, 4999 events/s, same gates met) used two
jobs per worker; with three sources one worker container then stayed idle, so it showed two
active workers, not three. The stack now runs one job per worker. In both runs workers that
started at the same moment raced on the schema migration and restarted once; migrations are
now serialised with a PostgreSQL advisory lock (`TestPGMigrateConcurrently`).

## What this does not show

- **Single host, not three nodes.** The workers, connector, broker and database share one
  Docker host (20 CPUs, 16 GiB) that was also running 23 to 30
  unrelated containers (counted in the artifact). Network hops between containers are local.
- **Target, not capacity.** The producer offered exactly 5000 events/s; the platform kept up,
  but the run does not measure the maximum rate. Per-window rates dip while ingest jobs start
  (the connector polls every 2 s; a job reads up to 16 pages of 5000).
- Single-node broker and database with default durability; no replication.
- The NFR-04 latency target (event to classification) is not measured here: no reconciliation
  runs during the stream.
