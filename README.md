# StateForensics

Read-only, self-hosted forensics for state that has drifted between systems. It reads an
ERP, a warehouse system, a CDC stream or an event bus. It reconciles them against approved
invariants and explains each divergence with a typed evidence graph. A candidate fix is
rehearsed in an isolated lab, never against production.

> Русская версия краткого руководства: [README.ru.md](README.ru.md).

```
sources (read-only) ─► ingest ledger ─► canonical events ─► identity ─► invariants
   files, SQL, OData,     checkpoints,     exact decimals,    composite     authority,
   Debezium, Kafka,       gaps,            explicit time,     keys,         windows,
   RabbitMQ mirror,       quarantine       digests            crosswalk     completeness
   webhooks, OTLP                                                                │
                                                                                 ▼
   signed case bundle ◄─ lab rehearsal ◄─ recovery plan ◄─ hypotheses ◄─ evidence graph
   (offline replay)      (mocked effects)  (typed, allowlisted) (evidence-  (causation vs
                                                                classed)     "before")
```

What it will not do: write to a source, publish to a live topic, run free-form SQL or
commands, or apply a fix to a live system. There is no such endpoint, CLI command or MCP
tool. Every capability is read-only or runs inside the lab.

## Quickstart (local, no server)

Requirements: Docker. Every toolchain runs in a pinned container, so builds do not depend
on host-installed compilers ([ADR-0001](docs/adr/0001-toolchain-and-build-environment.md)).
[`just`](https://just.systems) wraps the commands.

```sh
just engine          # build the Rust engine sf-engine (rust:1.100) into a Docker volume
just go-build        # bin/linux/stateforensics, bin/linux/stateforensics-{api,worker,connector,mcp,labsvc},
                     # bin/windows/stateforensics.exe
just test            # spec gates, Rust, Go, Python, web
```

Run the reference scenario. In ERP, order 10482 line 1 is approved for 10 units, but the
warehouse reserved only 8:

```sh
just example         # builds engine and CLI, runs examples/erp-demo in a container, ends with "S1 OK"
just example late-data   # other scenarios: ambiguous, events-demo, late-data, 1c-odata-mock
```

To run a scenario with your own binaries, point `SF` at the CLI and `SF_ENGINE_BIN` at
`sf-engine` (or put `sf-engine` next to the CLI): `SF=bin/linux/stateforensics sh examples/erp-demo/run.sh`.

It prints, and asserts, the following:

| Step | Result | Exit code |
|---|---|---|
| `reconcile run` | one `CONFIRMED_MISMATCH` (expected 10, observed 8) | 3 |
| `explain` | evidence graph, partial-order timeline, hypotheses with evidence class | 0 |
| `plan` | typed candidates, direct mutation rejected by policy, `MODEL_ONLY` | 0 |
| `approve` + `rehearse` | `LAB_VERIFIED`: all checks pass, outbound effects mocked | 0 |
| `verify-current-state` | `UNKNOWN`, reason `STILL_MISMATCHED`: nobody fixed production, and we did not either | 3 |
| `export` + `replay` | signed bundle verifies and re-derives the finding offline | 0 |

CLI exit codes: `0` ok, `2` policy or validation, `3` confirmed mismatch or failed
verdict, `4` inconclusive, `5` infrastructure, `130` interrupted.

More examples are in [examples/](examples/README.md): CDC + Kafka with explicit causation,
late data, ambiguous identity, and a 1C-style OData feed.

## Team mode

```sh
docker compose -f deploy/compose/docker-compose.yml up --build -d
docker compose -f deploy/compose/docker-compose.yml exec api cat /data/bootstrap-admin.token
# open http://127.0.0.1:8080 and sign in with that token (EN/RU UI)
```

The stack runs PostgreSQL, the API with the web UI, a worker, a connector and the lab
fixture. The lab sits on an internal Docker network with no route out. Files for file
sources go in `deploy/compose/imports/` (mounted read-only at `/imports`). Source
credentials are environment variables named `SF_SECRET_<PROJECT>__<NAME>`, scoped to one
project, or files in `/data/secrets/<project-id>/`. Each project needs its own variables,
and the containers must be restarted to see a new one; file secrets need no restart. A
`secretRef` in another `env://` or `file://` form is refused with an error that names the
form to use; see [sources](docs/guides/sources.md).

For Kubernetes, use the Helm chart in [deploy/helm](deploy/helm/stateforensics). Without S3
it creates a ReadWriteMany volume for `/data`; with S3 (and a signing key from
`stateforensics keygen`) it keeps per-pod `/data` unless `persistence.enabled=true`. It renders a NetworkPolicy that denies the lab all egress. See
[operations](docs/guides/operations.md).

## Surfaces

| Surface | Where |
|---|---|
| REST API `/v1` (problem+json, SSE, Idempotency-Key) | [api/openapi.yaml](api/openapi.yaml) (112 operations, drift-tested against the router) |
| CLI `stateforensics` (local or `--server`) | `cmd/cli` |
| MCP server (11 tools, 2 resource templates, cursor-paginated resources; stdio, or Streamable HTTP with per-caller tokens and OAuth protected-resource metadata) | `cmd/mcp`, [integrations](docs/guides/integrations.md) |
| Python SDK (stdlib only) / TypeScript SDK (fetch) | [sdk/python](sdk/python), [sdk/typescript](sdk/typescript) |
| Web UI, English and Russian (keyboard-only Playwright e2e with axe-core) | [apps/web](apps/web) |
| Optional AI assistance (off by default) | [ai/](ai/README.md) |

## Measured, not claimed

Benchmark: the labelled synthetic suite `benchmarks/sfbench`, results committed on 2026-12-19. It has
80 public cases and 24 holdout cases, and the holdout is locked by digest. Artifacts are
in [benchmarks/results](benchmarks/results); see [known limits](docs/guides/known-limits.md#what-the-benchmark-does-and-does-not-show)
for what they do and do not show.

| Metric | StateForensics | Naive key join |
|---|---|---|
| Exact category agreement | 100% (104/104) | n/a |
| False `CONFIRMED` on incomplete, ambiguous, pending or unknown cases | 0 | 20 |
| Correct cause on cases with sufficient evidence | 20/20 | n/a |
| Feasible recovery reaching `LAB_VERIFIED` | 8/8 | n/a |
| False `LAB_VERIFIED` on negative controls | 0 | n/a |
| Effects outside the lab | 0 | n/a |

These numbers come from synthetic data generated by our own templates. The holdout uses
other seeds, not other fault types.

A second holdout of 30 hand-authored cases in 10 failure families the generator does not
produce was locked before its first run ([method](docs/bench/unseen-holdout.md)). Blind,
the engine gave 8 false definitive verdicts out of 49 (5/44 on the cases whose answer the
inputs make knowable). After fixing the defects it found, a re-run, which is no longer blind,
gave 0/38 on the knowable cases. The corpus was written in the project, not by an outside
party.

Performance and operations, measured on one 8-CPU / 15.6 GiB host (not the reference
machines or clusters of the specification):

| Target | Measured | |
|---|---|---|
| SF-NFR-01: 1M rows per side ≤ 10 min (32 GiB reference) | 500k rows in 150.9 s; the 1M run ran out of memory on this host | missed here; reference not run |
| SF-NFR-03: 5k events/s for 15 min on 3 nodes | 5002.8 events/s for 905 s | single-host simulation |
| SF-NFR-04: event-to-classification p95 ≤ 10 s | p95 8.5 s (local node, 100k background lines) | not at team reference load |
| SF-NFR-07: fuzzy precision ≥ 95 % | 1.0000 on the locked holdout (CI 0.9854–1.0000) | met (synthetic labels) |
| SF-NFR-11: fresh replay ≥ 95 % | 105/105 | met |
| SF-NFR-16: API p95 ≤ 500 ms at 50 clients | 92 ms | met |
| SF-NFR-17: lost-lease recovery ≤ 5 min | 31.1 s | met |
| SF-NFR-18: RPO ≤ 15 min / RTO ≤ 2 h | RPO bound 604 s, restore 1.9 s | small dataset only |
| SF-NFR-19: coverage ≥ 85 % on critical engine parts | 90.5 % critical set; Go overall 71.0 % | scope needs acceptance |

See [known limits](docs/guides/known-limits.md) and
[traceability](docs/specifications/traceability-report.md) for the status of every
requirement.

## Documentation

- [Walkthrough: fictional ERP and warehouse](docs/guides/walkthrough.md)
- [Sources and connectors](docs/guides/sources.md): import root, secrets, egress, SQL, OData limits, CDC, webhooks, lateness
- [Rules, authority and review](docs/guides/rules.md): invariant DSL, identity, cutoffs, four-eyes approval
- [Recovery lab](docs/guides/recovery-lab.md): what each verdict means and what it does not
- [Case bundles and offline replay](docs/guides/bundles.md)
- [Operations](docs/guides/operations.md): configuration, backup/restore, retention, metrics
- [Integrations](docs/guides/integrations.md): API, SDKs, MCP, AI providers
- [Writing an adapter or plugin](docs/guides/adapters.md)
- [Release and verifying signed artifacts](docs/guides/release.md)
- [Known limits](docs/guides/known-limits.md) and [security model](docs/security/threat-model.md)
- Decisions: [ADR-0001 toolchain](docs/adr/0001-toolchain-and-build-environment.md),
  [ADR-0002 scope](docs/adr/0002-scope-and-deviations.md),
  [ADR-0003 cutoffs, retention and secret scoping](docs/adr/0003-cutoffs-retention-and-secret-scoping.md),
  [ADR-0004 knowledge-time cutoffs](docs/adr/0004-knowledge-time-cutoffs.md)
- Specification: [technical specification](docs/specifications/technical-specification.md)
  (kept byte-for-byte; see the [revision record](docs/specifications/MASTER_REVISION.md)),
  [requirements](docs/specifications/requirements.yaml), [feature folders](specs/)

## License

Apache-2.0. See [LICENSE](LICENSE), [SECURITY.md](SECURITY.md) and
[CONTRIBUTING.md](CONTRIBUTING.md).
