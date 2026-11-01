# Walkthrough: a fictional ERP and warehouse

All data in this guide is synthetic. It follows [examples/erp-demo](../../examples/erp-demo),
which you can run end to end with `sh examples/erp-demo/run.sh`.

## 1. The situation

ERP approved order 10482 line 1 for **10** units. Two minutes later the warehouse should
hold a reservation of 10. It holds **8**. Nobody knows whether the warehouse missed an
event, applied a partial update or was never told.

## 2. Create a local workspace

```sh
export SF_IMPORT_ROOT=examples/erp-demo
stateforensics init --name erp-demo
```

Local mode needs no server. Data lives in `.stateforensics/` (or `--data-dir`), and the CLI
issues itself a local token. A single person works alone in local mode, so that person may
approve their own rules and plans. Team mode requires a different reviewer.

## 3. Onboard the two sources (read-only)

```sh
stateforensics source validate --spec erp.source.yaml        # schema, sample, PII preview
stateforensics source validate --spec warehouse.source.yaml
stateforensics source approve erp                            # owner accepts read scopes
stateforensics source approve warehouse
stateforensics snapshot pull --source erp
stateforensics snapshot pull --source warehouse
```

Each record lands in an ingest ledger with its batch, offset and digest. A malformed row is
quarantined with its reason; it is never dropped and never guessed. A file is only
`declared-complete` if its SourceSpec says so. Otherwise a missing record can never become
a confirmed mismatch.

## 4. Reconcile

```sh
stateforensics reconcile run --spec rules.json --cutoff 2026-12-19T12:00:00Z
echo $?     # 3 = at least one confirmed mismatch (use --fail-on none in scripts that only report)
stateforensics findings --status confirmed
```

`rules.json` maps both sources onto the logical entity `order_line` (key `order_no`,
`line`). It declares ERP as the authority for `quantity` while the line is `APPROVED`. It
states the invariant *warehouse reserved = authoritative quantity, after 120 s*. See
[rules](rules.md).

## 5. Explain

```sh
stateforensics explain <finding-id>
```

You get three things:

- the evidence graph, whose edges keep identity, explicit causation, partition order and
  mere "happened before" apart;
- a timeline that is a partial order, not a wall-clock sort;
- ranked hypotheses, each with an evidence class (`OBSERVED_FACT`, `EXPERIMENT_SUPPORTED`,
  `MECHANISM_SUPPORTED`, `CORRELATED` or `UNKNOWN`), supporting references, missing
  evidence and what to check next.

When the evidence does not support a cause, it says so.

## 6. Plan and rehearse

```sh
stateforensics plan <finding-id>          # typed candidates; direct mutation is rejected by policy
stateforensics approve <plan-id>          # reviewer decision, scoped to lab_rehearsal, expiring
stateforensics rehearse <plan-id>         # isolated lab fixture; outbound effects are mocks
```

`LAB_VERIFIED` means that, in the lab, every guard passed. The guards are: baseline
reproduced, target invariant passes, no other invariant breaks, no duplicate effects,
idempotent repeat, fresh rerun identical, negative control fails, and nothing left the lab.
It does **not** mean production is fixed. See [recovery lab](recovery-lab.md).

## 7. Check the live state, read-only

```sh
stateforensics verify-current-state <plan-id>    # RESOLVED | STILL_MISMATCHED | INCONCLUSIVE
```

After a person repairs production through their own change process, this re-reads the
sources and reconciles again. It never calls a repair.

## 8. Hand the case over

```sh
stateforensics approve <plan-id> --scope export
stateforensics export <plan-id> --out case.zip
stateforensics replay case.zip                 # offline: no server, no network, no model
```

See [bundles](bundles.md).
