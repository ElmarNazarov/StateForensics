# StateForensics

<p align="center"><img src="docs/assets/banner.svg" alt="StateForensics: the ERP says 10 units, the warehouse reserved 8; StateForensics reads both read-only, collects evidence, rehearses the fix in a lab and signs a case bundle" width="100%"></p>

<p align="center"><b>StateForensics finds where two business systems disagree, shows which record is wrong and why, and rehearses the fix in an isolated lab, never in production.</b></p>

<p align="center">
  <a href="https://github.com/ElmarNazarov/StateForensics/actions/workflows/ci.yml"><img alt="CI" src="https://github.com/ElmarNazarov/StateForensics/actions/workflows/ci.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/ElmarNazarov/StateForensics/actions/workflows/sdd.yml"><img alt="Spec-driven development gates" src="https://github.com/ElmarNazarov/StateForensics/actions/workflows/sdd.yml/badge.svg"></a>
  <a href="LICENSE"><img alt="Apache 2.0 licence" src="https://img.shields.io/badge/licence-Apache_2.0-15803D?style=flat-square"></a>
  <a href="https://github.com/ElmarNazarov/StateForensics/releases/tag/v0.9.0-rc.1"><img alt="version 0.9.0-rc.1, pre-release" src="https://img.shields.io/badge/version-0.9.0--rc.1_pre--release-D97706?style=flat-square"></a>
  <img alt="production access: read-only" src="https://img.shields.io/badge/production-read--only-1D4ED8?style=flat-square">
</p>

<p align="center">
  <a href="#what-it-does">What it does</a> ·
  <a href="#see-it-in-action">Screenshots</a> ·
  <a href="#demos-you-can-run">Demos</a> ·
  <a href="#key-results">Results</a> ·
  <a href="#quick-start">Quick start</a> ·
  <a href="#what-it-never-does">Safety</a> ·
  <a href="#documentation">Documentation</a> ·
  <a href="README.ru.md">По-русски</a>
</p>

<p align="center">
  <img src="docs/assets/readme/review-en.gif" alt="Animation of a review in the web UI: two read-only sources, a rule approved by a second person, a reconciliation, one confirmed mismatch for order 10482, the evidence graph, a recovery plan with a rejected direct edit, and a lab rehearsal ending in LAB_VERIFIED while production is still mismatched" width="100%">
  <br><sub>A real review in the web UI, one frame per step: the ERP approved 10 units, the warehouse reserved 8. StateForensics confirms the mismatch, shows the evidence, rejects a direct edit of the data, rehearses a safe fix in the lab (<b>LAB_VERIFIED</b>) and still reports production as mismatched, because nobody fixed it there. All data is synthetic.</sub>
</p>

> **Status: version 0.9.0-rc.1, a [pre-release](https://github.com/ElmarNazarov/StateForensics/releases/tag/v0.9.0-rc.1).** Everything works end to end on synthetic data and is
> covered by tests in CI, but nothing has been accepted by an independent reviewer yet, and some
> targets were missed or not measured. See [Project status](#project-status) and
> [Known limits](docs/guides/known-limits.md).

## What it does

Companies keep the same order, invoice or stock level in several systems: an ERP, a warehouse, a
billing system, an event bus. Sooner or later they disagree. The ERP says *10 units approved*, the
warehouse says *8 reserved*. Someone then spends hours digging through exports and logs, and often
ends up "fixing" the wrong system, or fixing it twice.

StateForensics does that investigation for you, carefully:

1. **It reads, never writes.** You connect your systems with read-only access: files, SQL
   snapshots, REST or OData APIs, CDC streams (Debezium), Kafka or RabbitMQ, webhooks, traces.
   Every record lands in a ledger with its source, position and fingerprint.
2. **You state the rules once.** For example: *the warehouse reservation must equal the ERP
   quantity within 120 seconds of approval, and the ERP is the authority for quantity*. A second
   person approves the rules before they count.
3. **It compares, honestly.** Each difference gets a category. Only `CONFIRMED_MISMATCH` and
   `MATCHED` are verdicts. When data is late, incomplete or the identity is unclear, it says
   *pending*, *gap* or *ambiguous* instead of guessing.
4. **It explains why, with evidence.** An evidence graph links the records and events behind a
   finding. Hypotheses are ranked by how strong their evidence is, and "happened earlier" is never
   presented as "caused it". When the cause is unknown, it says so and lists what is missing.
5. **It rehearses the fix in a lab.** It proposes typed recovery plans (replay an event,
   compensate, backfill), rejects unsafe ones such as editing the data directly, and runs the
   approved plan against an isolated copy with every outbound effect mocked. The lab result is
   `LAB_VERIFIED` or not. It never touches the real system.
6. **It hands over a signed case.** The finding, evidence and plan are exported as a signed bundle
   that anyone can replay offline, without a server, a network or an AI model, and get the same
   answer.

After a person repairs production through their normal change process, StateForensics can re-read
the sources and confirm the state, still read-only.

> **No guessing, no AI verdicts.** Matching, rules and verdicts are deterministic. Optional AI
> assistance is off by default; it may suggest, but it cannot raise a hypothesis above
> `CORRELATED` or decide a verdict.

```mermaid
flowchart LR
  S["Your systems<br/>ERP, warehouse, CDC, Kafka…"] -- read-only --> L["Ledger<br/>every record traced"]
  L --> R{"Approved rules<br/>(four-eyes)"}
  R -->|confirmed| F["Finding<br/>expected 10, observed 8"]
  R -->|late, incomplete, unclear| P["Pending / gap / ambiguous<br/>not a verdict"]
  F --> E["Evidence graph<br/>and ranked hypotheses"]
  E --> PL["Typed recovery plan<br/>unsafe actions rejected"]
  PL --> LAB["Isolated lab<br/>effects mocked"]
  LAB --> V(["LAB_VERIFIED"])
  V --> B["Signed case bundle<br/>offline replay"]
```

**Who it is for**

| You are | StateForensics gives you |
|---|---|
| An integration or backend engineer | The exact records and events behind a mismatch, and a fix that was tried in a lab first |
| A data or operations analyst | One list of real mismatches, kept apart from data that is simply late or incomplete |
| A team lead or manager | An answer to "which system is wrong, and is it safe to fix?" backed by evidence, not opinions |
| An auditor or security officer | Read-only access, four-eyes approvals, a tamper-evident audit trail and signed, replayable cases |

**When to use it:** order, stock, shipment, payment-status or account data that must agree across
systems; after an incident, to find out which records diverged; before a manual repair, to try it
safely first. **When not to:** it is not an ETL tool, not a payment or ERP system, not an accounting
certification, and it will not repair production for you.

## See it in action

Every picture is a real screenshot of the web UI, captured by
[docs/assets/readme/capture](docs/assets/readme/capture/run.sh) while it runs the review of the
synthetic [erp-demo](examples/erp-demo) against the real API, engine and lab fixture. The orders and
people are fictional. The UI also speaks Russian ([README.ru.md](README.ru.md) shows those screens).

<table>
<tr>
<td width="50%" valign="top"><img src="docs/assets/readme/en-06-findings.png" alt="Findings list filtered to CONFIRMED_MISMATCH: one row, order_line 10482|1, expected 10, observed 8"><br><sub><b>The findings.</b> One confirmed mismatch: order 10482, line 1. Other categories (gap, pending, ambiguous) are kept apart from verdicts.</sub></td>
<td width="50%" valign="top"><img src="docs/assets/readme/en-07-finding.png" alt="Finding page: expected 10 with authority erp, observed 8, evidence table with the ERP row and the warehouse event"><br><sub><b>One finding, with proof.</b> Expected 10 (the ERP is the authority), observed 8, and the exact ERP row and warehouse event, each with its position and fingerprint.</sub></td>
</tr>
<tr>
<td width="50%" valign="top"><img src="docs/assets/readme/en-08-investigate.png" alt="Evidence graph with an ERP lane and a warehouse lane, legend, and the divergence point"><br><sub><b>Why it happened.</b> The evidence graph and the divergence point. With no shared identifier between the systems, the only hypothesis is <code>CORRELATED</code>: timing alone is not a cause.</sub></td>
<td width="50%" valign="top"><img src="docs/assets/readme/en-09-plan.png" alt="Recovery plan with rejected candidates: direct mutation forbidden by policy, idempotency unknown"><br><sub><b>A safe plan.</b> The selected candidate replays the reservation event. A direct edit of the data and a re-delivery of unknown idempotency are rejected by policy.</sub></td>
</tr>
<tr>
<td width="50%" valign="top"><img src="docs/assets/readme/en-11-rehearsed.png" alt="Plan after rehearsal: STILL_MISMATCHED for the live state, and lab trials with all checks passing"><br><sub><b>Rehearsed in the lab.</b> The lab trial is <code>LAB_VERIFIED</code>: target fixed, nothing else broken, no duplicates, effects mocked. The live check still says <code>STILL_MISMATCHED</code>, because production was not touched.</sub></td>
<td width="50%" valign="top"><img src="docs/assets/readme/en-10-approve-for-lab.png" alt="Dialog to approve the plan for lab rehearsal with a comment"><br><sub><b>People stay in charge.</b> A second person approves the plan, for the lab only. The approval is scoped and expires.</sub></td>
</tr>
<tr>
<td width="50%" valign="top"><img src="docs/assets/readme/en-04-rules.png" alt="Rule sets page with the field mapping table between ERP and warehouse fields"><br><sub><b>Rules you can read.</b> Before approving, the reviewer sees which field of each system feeds which comparison.</sub></td>
<td width="50%" valign="top"><img src="docs/assets/readme/en-12-audit.png" alt="Audit trail: every action with actor, object and chain hash"><br><sub><b>Everything is audited.</b> Who did what to which object, in a hash-chained trail.</sub></td>
</tr>
</table>

## Demos you can run

Each demo is one command, runs the CLI in a container on synthetic data and checks its own expected
results, so the demos double as end-to-end tests. All five run on every change in the `go` job of
[CI](.github/workflows/ci.yml).

| Demo | One command | What happens |
|---|---|---|
| [ERP and warehouse](examples/erp-demo) | `just example` | **The reference case.** The ERP approved 10 units, the warehouse reserved 8. Confirmed mismatch, explanation, plan, lab rehearsal (`LAB_VERIFIED`), live check (still mismatched), signed bundle and offline replay. Ends with `S1 OK`. |
| [CDC and Kafka](examples/events-demo) | `just example events-demo` | **An explained cause.** Debezium change events and Kafka events carry an explicit causation link, so the explanation is `MECHANISM_SUPPORTED`, not merely correlated. |
| [Late data](examples/late-data) | `just example late-data` | **Patience, not panic.** An event arrives within the allowed delay: first *pending*, then revised to *matched*. No false alarm. |
| [Ambiguous identity](examples/ambiguous) | `just example ambiguous` | **No guessing.** Two records could be the same order; this is reported as ambiguous, never as a mismatch. |
| [1C-style OData](examples/1c-odata-mock) | `just example 1c-odata-mock` | **An ERP API.** A 1C-style OData v3 feed with paging, read through an egress allowlist. |

The same review in the browser: start the team stack ([Quick start](#quick-start)), or run the
keyboard-only review test with `just web-e2e`.

## Key results

Measured with the repository's own benchmarks on **one machine with 8 CPUs and at most 15.6 GiB of memory**, not on the
reference machines or clusters of the specification. Every number links to its artifact in
[benchmarks/results](benchmarks/results). None of it has been checked by an independent reviewer.

**Correctness, on synthetic data**

| What was measured | Result | Target | Artifact |
|---|---|---|---|
| Category agreement on 104 labelled cases (80 public, 24 locked holdout; suite v2, where a partly read feed is a source gap as the specification requires; [versions](benchmarks/README.md#suite-versions-and-locked-holdouts)) | **100 %** (104 of 104; suite v1 with the same engine: 97 of 104) | — | [sfbench](benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md) |
| False `CONFIRMED` where data was incomplete, ambiguous, pending or unknown | **0** (a naive key join: 20) | 0 | [sfbench](benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md) |
| Confirmed-mismatch precision / recall | **1.000** / **1.000** | — | [sfbench](benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md) |
| Correct cause where the evidence supports one | **20 of 20** | ≥ 70 % | [sfbench](benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md) |
| Feasible fixes reaching `LAB_VERIFIED` / false `LAB_VERIFIED` | **8 of 8** / **0** | ≥ 70 % / 0 | [sfbench](benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md) |
| Effects outside the lab | **0** | 0 | [sfbench](benchmarks/results/sfbench-labelled-v2-all-20261224T181453Z.md) |
| Signed bundles that replay offline to the same result | **127 of 127** | ≥ 95 % | [replay](benchmarks/results/replay-all-20261224T153115Z.md) |
| Fuzzy matching precision on the locked holdout | **1.0000** (95 % CI 0.9854–1.0000; recall 0.949) | ≥ 0.95 | [fuzzy](benchmarks/results/sfbench-fuzzy-holdout-20261221T235704Z.md) |

These cases come from the project's own generator, so they test new data, not new kinds of failure.
Suite v2 labels every record of a partly read feed `SOURCE_GAP`, as the specification requires;
the original suite v1 labelled agreeing records there `MATCHED` and stays runnable as history.

To test new kinds of failure, two corpora were written by hand and locked before their first run.
**v1** has 30 cases in 10 failure families the generator does not produce ([method](docs/bench/unseen-holdout.md)):
**blind, the engine gave 8 wrong definitive verdicts out of 49** ([artifact](benchmarks/results/sfbench-unseen-20261222T094354Z.md)).
After the defects were fixed, the latest re-run, which is no longer blind, gives 3 wrong verdicts
out of 32, all on one case whose answer the inputs cannot reveal, and gets 50.6 % of entities right
because it often abstains ([artifact](benchmarks/results/sfbench-unseen-post-fix-20261224T125227Z.md)).
**v2** has 39 cases in 11 families ([method](docs/bench/unseen-holdout-v2.md)): blind 8 wrong out of
68 ([artifact](benchmarks/results/sfbench-unseen-v2-20261224T122509Z.md)); after fixes (not blind) 1 out of 61, again on
a case whose answer is not knowable, with 95.7 % of entities right ([artifact](benchmarks/results/sfbench-unseen-v2-post-fix-20261224T125256Z.md)).
So the target of zero wrong definitive verdicts on a curated suite (SF-NFR-06) is **not met yet**.
Both corpora were written inside the project, not by an outside party.

**Performance and operations**

| Target (requirement) | Measured | Status |
|---|---|---|
| 1M rows per side in ≤ 10 min on 8 vCPU / 32 GiB (SF-NFR-01) | 173.6 s with 8 CPUs and a 12 GiB memory limit, every planted mismatch found ([artifact](benchmarks/results/nfr01-scale-1000000-20261224T153549Z.md)); 197.2 s in an earlier run under higher host load ([artifact](benchmarks/results/nfr01-scale-1000000-20261224T125330Z.md)) | **Met** on a machine smaller than the reference |
| 5k events/s for 15 min on 3 nodes (SF-NFR-03) | 5002.8 events/s for 905 s, no loss ([artifact](benchmarks/results/nfr03-stream-20261221T204504Z.json)) | Single-host simulation, not 3 nodes |
| Event to classification p95 ≤ 10 s (SF-NFR-04) | 8.5 s with 100k background lines ([artifact](benchmarks/results/nfr04-latency-100000-20261221T203346Z.md)); an earlier run on a heavily loaded host: 12.7 s ([artifact](benchmarks/results/nfr04-latency-100000-20261221T201805Z.md)) | Not at the team reference load |
| API p95 ≤ 500 ms at 50 clients (SF-NFR-16) | 92 ms ([artifact](benchmarks/results/nfr16-api-50c-20261221T201939Z.md)) | Met on one node |
| A crashed worker's job is taken over in ≤ 5 min (SF-NFR-17) | 31.1 s ([artifact](benchmarks/results/sfops-20261221T192838Z.md)); on a multi-node kind cluster, all jobs done 99 s after a node was killed ([artifact](benchmarks/results/helm-multinode-20261224T123232Z.json)) | Met |
| Backup RPO ≤ 15 min, restore ≤ 2 h (SF-NFR-18) | PostgreSQL + S3, up to a quarter of the reference data: RPO bound 611 s, restore 81.2 s; full size extrapolated to RPO 652 s, restore 425 s ([artifact](benchmarks/results/nfr18-backup-pg-s3-20261224T122734Z.md)) | Full size extrapolated, not measured |
| Coverage ≥ 85 % of critical engine parts (SF-NFR-19) | Critical set 92.8 %; Go 93.3 %, Rust 91.9 %, web 99.4 %, Python 87.3 % ([artifact](benchmarks/results/coverage-20261224.json)) | Met |

The status of every requirement is in [specs/revision-manifest.json](specs/revision-manifest.json); each
feature folder in [specs/](specs/) lists its requirements and tests.

## Quick start

You need **Docker** and [**just**](https://just.systems). Every compiler runs inside a pinned
container, so nothing else has to be installed on your machine
([ADR-0001](docs/adr/0001-toolchain-and-build-environment.md)).

**Try the reference case on your machine (no server):**

```sh
just example        # builds the engine and the CLI, runs examples/erp-demo, ends with "S1 OK"
```

**Open the web UI (team mode):**

```sh
docker compose -f deploy/compose/docker-compose.yml up --build -d
docker compose -f deploy/compose/docker-compose.yml exec api cat /data/bootstrap-admin.token
# open http://127.0.0.1:8080 and sign in with that token (English and Russian UI)
```

The stack runs PostgreSQL, the API with the web UI, a worker, a connector and the lab fixture. Every
port is bound to 127.0.0.1, and the lab sits on an internal Docker network with no route out. The
[walkthrough](docs/guides/walkthrough.md) is a step-by-step tour of the reference case.

<details>
<summary><b>More: what the reference case prints, CLI exit codes, build and test commands, Kubernetes</b></summary>

<br>

`just example` runs [examples/erp-demo/run.sh](examples/erp-demo/run.sh), which asserts each step:

| Step | Result | Exit code |
|---|---|---|
| `reconcile run` | one `CONFIRMED_MISMATCH` (expected 10, observed 8) | 3 |
| `explain` | evidence graph, partial-order timeline, hypotheses with evidence class | 0 |
| `plan` | typed candidates, direct mutation rejected by policy, `MODEL_ONLY` | 0 |
| `approve` + `rehearse` | `LAB_VERIFIED`: all checks pass, outbound effects mocked | 0 |
| `verify-current-state` | `UNKNOWN`, reason `STILL_MISMATCHED`: nobody fixed production, and we did not either | 3 |
| `export` + `replay` | signed bundle verifies and re-derives the finding offline | 0 |

CLI exit codes: `0` ok, `2` policy or validation, `3` confirmed mismatch or failed verdict,
`4` inconclusive, `5` infrastructure, `130` interrupted. Other scenarios: `just example late-data`
(also `ambiguous`, `events-demo`, `1c-odata-mock`). To use your own binaries, point `SF` at the CLI
and `SF_ENGINE_BIN` at `sf-engine` (or put `sf-engine` next to the CLI):
`SF=bin/linux/stateforensics sh examples/erp-demo/run.sh`.

```sh
just engine          # build the Rust engine sf-engine (rust:1.100) into a Docker volume
just go-build        # bin/linux/stateforensics, bin/linux/stateforensics-{api,worker,connector,mcp,labsvc},
                     # bin/windows/stateforensics.exe
just test            # spec gates, Rust, Go, Python, web
```

Team mode details: files for file sources go in `deploy/compose/imports/` (mounted read-only at
`/imports`). Source credentials are environment variables named `SF_SECRET_<PROJECT>__<NAME>`, scoped
to one project, or files in `/data/secrets/<project-id>/`. Each project needs its own variables, and
the containers must be restarted to see a new one; file secrets need no restart. A `secretRef` in
another `env://` or `file://` form is refused with an error that names the form to use; see
[sources](docs/guides/sources.md).

For Kubernetes, use the Helm chart in [deploy/helm](deploy/helm/stateforensics). Without S3 it
creates a ReadWriteMany volume for `/data`; with S3 (and a signing key from `stateforensics keygen`)
it keeps per-pod `/data` unless `persistence.enabled=true`. It renders a NetworkPolicy that denies
the lab all egress. See [operations](docs/guides/operations.md).

</details>

## What it never does

These are properties of the design, not settings you could forget to switch on:

- **It never writes to your systems.** There is no endpoint, CLI command or MCP tool that writes to
  a source, publishes to a live topic, runs free-form SQL or commands, or applies a fix to a live
  system. Each source is approved with read-only scopes by its owner.
- **Recovery runs only in the lab.** Plans are rehearsed against a model or an isolated fixture on a
  network with no route out, and every outbound message is a mock. `LAB_VERIFIED` means "worked in
  the lab", never "production is fixed".
- **It does not guess.** Late, incomplete or ambiguous data is reported as such, never as a
  confirmed mismatch, and timing is never presented as causation.
- **No real customer data in the project.** All fixtures, demos and benchmarks are synthetic. Your
  raw records stay in your deployment, and exported bundles tokenize identifiers.
- **No AI in the verdict.** AI assistance is optional, off by default, redacted and capped;
  matching, rules and verdicts are deterministic.
- **Nobody approves their own work** in team mode: source scopes, rules, recovery plans and exports
  need a second person (unless a deployment explicitly allows self-approval), and every action is
  recorded in a hash-chained audit trail.

The full threat model is in [docs/security/threat-model.md](docs/security/threat-model.md).

## How it is built

```mermaid
flowchart TB
  subgraph C["Clients"]
    W["Web UI<br/>(English, Russian)"]
    CLI["CLI stateforensics"]
    SDK["Python and<br/>TypeScript SDKs"]
    MCP["MCP server"]
  end
  C --> API["REST API /v1<br/>one permission model, audit"]
  SRC["Your systems<br/>(read-only)"] --> CON["Connectors<br/>files, SQL, OData, CDC, Kafka…"]
  CON --> API
  API --> DB[("Metadata<br/>PostgreSQL or local files")]
  API --> WK["Workers<br/>lease-based job queue"]
  WK --> ENG["Engine (Rust)<br/>matching, rules, evidence graph, plans"]
  WK --> LAB["Recovery lab<br/>isolated, no egress"]
  ENG --> BUN["Signed case bundle"]
```

<details>
<summary><b>Interfaces, repository map and key decisions</b></summary>

<br>

| Surface | Where |
|---|---|
| REST API `/v1` (problem+json, SSE, Idempotency-Key) | [api/openapi.yaml](api/openapi.yaml) (112 operations, drift-tested against the router) |
| CLI `stateforensics` (local or `--server`) | `cmd/cli` |
| MCP server (11 tools, 2 resource templates, cursor-paginated resources; stdio, or Streamable HTTP with per-caller tokens and OAuth protected-resource metadata) | `cmd/mcp`, [integrations](docs/guides/integrations.md) |
| Python SDK (stdlib only) / TypeScript SDK (fetch) | [sdk/python](sdk/python), [sdk/typescript](sdk/typescript) |
| Web UI, English and Russian (keyboard-only Playwright e2e with axe-core) | [apps/web](apps/web) |
| Optional AI assistance (off by default) | [ai/](ai/README.md) |

| Path | Contents |
|---|---|
| `crates/` | The Rust engine `sf-engine`: canonical model, matching, reconciliation, evidence graph, recovery planning, bundles |
| `cmd/`, `internal/` | Go services: API, worker, connector, MCP server, lab service, CLI |
| `adapters/`, `labs/` | Catalog of source adapters and recovery lab profiles |
| `apps/`, `sdk/` | Web UI and its end-to-end tests; Python and TypeScript SDKs |
| `examples/`, `benchmarks/` | Synthetic demo scenarios; benchmark suites and their measured results |
| `deploy/` | Docker image, Compose, Helm, observability |
| `docs/`, `specs/` | Guides, ADRs, RFCs, specification and requirement traceability; feature folders |

Key decisions: Docker-pinned toolchains ([ADR-0001](docs/adr/0001-toolchain-and-build-environment.md)),
scope and deviations from the specification ([ADR-0002](docs/adr/0002-scope-and-deviations.md)), a
lease-based job queue instead of Temporal ([RFC 0001](docs/rfcs/0001-lease-queue-instead-of-temporal.md)),
cutoffs, retention and secret scoping ([ADR-0003](docs/adr/0003-cutoffs-retention-and-secret-scoping.md)),
knowledge-time cutoffs ([ADR-0004](docs/adr/0004-knowledge-time-cutoffs.md)) and a keyed audit chain
([ADR-0005](docs/adr/0005-keyed-audit-chain.md)).

</details>

## Documentation

| Topic | Read |
|---|---|
| First steps | [Walkthrough: a fictional ERP and warehouse](docs/guides/walkthrough.md) · [Examples](examples/README.md) · [По-русски](README.ru.md) |
| Connecting systems | [Sources and connectors](docs/guides/sources.md) · [Writing an adapter or plugin](docs/guides/adapters.md) |
| Rules and review | [Rules, authority and four-eyes review](docs/guides/rules.md) |
| Fixing safely | [Recovery lab: what each verdict means](docs/guides/recovery-lab.md) · [Case bundles and offline replay](docs/guides/bundles.md) |
| Running it | [Operations](docs/guides/operations.md) · [Integrations: API, SDKs, MCP, AI](docs/guides/integrations.md) · [Release and signed artifacts](docs/guides/release.md) |
| Trust | [Threat model](docs/security/threat-model.md) · [SECURITY.md](SECURITY.md) |
| Honest limits | [Known limits](docs/guides/known-limits.md) · [Requirement status](specs/revision-manifest.json) |
| Evidence | [Benchmarks](benchmarks/README.md) · [Measured results](benchmarks/results) · [Unseen-failure holdout](docs/bench/unseen-holdout.md) · [Changelog](CHANGELOG.md) |
| Contributing | [CONTRIBUTING.md](CONTRIBUTING.md) · [Spec process](docs/guides/spec-process.md) · [ADRs](docs/adr) · [RFCs](docs/rfcs/README.md) · [Feature folders](specs/) · [Requirement IDs](specs/revision-manifest.json) |

## Project status

**Version 0.9.0-rc.1, release candidate, published as a [signed pre-release](https://github.com/ElmarNazarov/StateForensics/releases/tag/v0.9.0-rc.1); the final 0.9.0 waits for independent acceptance.** Of the 108 tracked requirements, 94 are verified
by tests or measurements on synthetic data, 12 are implemented but not fully verified, and 2 are
still open: independent acceptance and the release gate that depends on it. No requirement is marked
*accepted*, because acceptance needs an independent reviewer; two independent AI-assisted audits are
recorded as review evidence, not as acceptance. The main gaps, stated plainly:

- Zero wrong definitive verdicts on a curated suite (SF-NFR-06) is **not met**: the hand-authored
  holdouts still show 3 (v1) and 1 (v2), on cases whose answer the inputs cannot reveal.
- Streaming reconciliation re-evaluates the whole ledger per run; it is not incremental per entity
  (SF-FR-18).
- The 3-node streaming target was simulated on one host, latency was not measured at the team
  reference load, and backup at the full reference size is extrapolated, not measured.
- The master specification and constitution are approved by the owner, recorded on the owner's
  written instruction of 2026-12-24, after implementation; no independent person has accepted
  anything yet.
- The Debezium MySQL envelope is tested with fixtures only, and OTLP reads export files only. Real
  customer systems have never been used, and must not be used, as fixtures.
- No release has been tagged or published yet.
- The unseen-failure holdouts were written inside the project, and their post-fix runs are not blind.

The complete list is in [Known limits](docs/guides/known-limits.md), and the status of every
requirement is in [specs/revision-manifest.json](specs/revision-manifest.json).

## Contributing and security

Start with [CONTRIBUTING.md](CONTRIBUTING.md). Every behaviour change starts from its feature folder in [specs/](specs/) and
a failing test. Report vulnerabilities as described in [SECURITY.md](SECURITY.md).

## Licence

Apache License 2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE).
