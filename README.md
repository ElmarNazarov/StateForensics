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
just engine          # build the Rust engine (rust:1.100)
just go-build        # build the CLI and services into bin/
just test            # spec gates, Rust, Go, Python, web
```

Run the reference scenario. In ERP, order 10482 line 1 is approved for 10 units, but the
warehouse reserved only 8:

```sh
sh examples/erp-demo/run.sh      # with SF=path/to/stateforensics
```

It prints, and asserts, the following:

| Step | Result | Exit code |
|---|---|---|
| `reconcile run` | one `CONFIRMED_MISMATCH` (expected 10, observed 8) | 3 |
| `explain` | evidence graph, partial-order timeline, hypotheses with evidence class | 0 |
| `plan` | typed candidates, direct mutation rejected by policy, `MODEL_ONLY` | 0 |
| `approve` + `rehearse` | `LAB_VERIFIED`: all checks pass, outbound effects mocked | 0 |
| `verify-current-state` | `STILL_MISMATCHED`: nobody fixed production, and we did not either | 3 |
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
and the containers must be restarted to see a new one; file secrets need no restart. An
older `secretRef` is refused with an error that names the project's variable; see
[sources](docs/guides/sources.md).

For Kubernetes, use the Helm chart in [deploy/helm](deploy/helm/stateforensics). Without S3
it creates a ReadWriteMany volume for `/data`; with S3 (and a signing key from
`stateforensics keygen`) it keeps per-pod `/data` unless `persistence.enabled=true`. It renders a NetworkPolicy that denies the lab all egress. See
[operations](docs/guides/operations.md), which also lists the upgrade steps for operators
of earlier builds.

## Surfaces

| Surface | Where |
|---|---|
| REST API `/v1` (problem+json, SSE, Idempotency-Key) | [api/openapi.yaml](api/openapi.yaml) (80 operations, drift-tested against the router) |
| CLI `stateforensics` (local or `--server`) | `cmd/cli` |
| MCP server (11 tools, 2 resource templates; stdio, or Streamable HTTP with per-caller tokens) | `cmd/mcp`, [integrations](docs/guides/integrations.md) |
| Python SDK (stdlib only) / TypeScript SDK (fetch) | [sdk/python](sdk/python), [sdk/typescript](sdk/typescript) |
| Web UI, English and Russian | [apps/web](apps/web) |
| Optional AI assistance (off by default) | [ai/](ai/README.md) |

## Measured, not claimed

Benchmark: the labelled synthetic suite `benchmarks/sfbench`, results committed on 2026-12-19. It has
80 public cases and 24 holdout cases, and the holdout is locked by digest. Artifacts are
in [benchmarks/results](benchmarks/results). The committed artifact was produced before
the audit fixes of the same day; the re-runs after each fix round reported the same
numbers but were not committed (see [known limits](docs/guides/known-limits.md#what-the-benchmark-does-and-does-not-show)).

| Metric | StateForensics | Naive key join |
|---|---|---|
| Exact category agreement | 100% (104/104) | n/a |
| False `CONFIRMED` on incomplete, ambiguous, pending or unknown cases | 0 | 20 |
| Correct cause on cases with sufficient evidence | 20/20 | n/a |
| Feasible recovery reaching `LAB_VERIFIED` | 8/8 | n/a |
| False `LAB_VERIFIED` on negative controls | 0 | n/a |
| Effects outside the lab | 0 | n/a |

These numbers come from synthetic data generated by our own templates. The holdout uses
other seeds, not other fault types. Throughput, latency and the 1M-row batch target have
**not** been measured yet. See [known limits](docs/guides/known-limits.md) and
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
- [Known limits](docs/guides/known-limits.md) and [security model](docs/security/threat-model.md)
- Decisions: [ADR-0001 toolchain](docs/adr/0001-toolchain-and-build-environment.md),
  [ADR-0002 scope](docs/adr/0002-scope-and-deviations.md),
  [ADR-0003 audit-driven hardening](docs/adr/0003-audit-driven-hardening.md) (cutoffs,
  retention, secret scoping)
- Specification: [technical specification](docs/specifications/technical-specification.md)
  (original, unchanged), [requirements](docs/specifications/requirements.yaml),
  [feature folders](specs/)

## License

Apache-2.0, as proposed in the specification. The owner approves it before any
publication. See [LICENSE](LICENSE), [SECURITY.md](SECURITY.md) and
[CONTRIBUTING.md](CONTRIBUTING.md).
