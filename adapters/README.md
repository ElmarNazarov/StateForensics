# Source adapters

One directory per source adapter named in section 10 of the
master specification (the list is in `layout` of `specs/revision-manifest.json`), plus `webhook`, which the
code registers but the section 10 tree does not list. Each README says what the adapter
reads, its read-only guarantees, its configuration keys, where the code lives and which tests
cover it.

The adapters are built into the connector process; their Go code lives in
`internal/sources/` and is not moved here. This directory is the catalog.

| Directory | Adapter ids | Status |
|---|---|---|
| [csv](csv/README.md) | `csv-v1` | supported |
| [json](json/README.md) | `json-v1`, `jsonl-v1` | supported |
| [xlsx](xlsx/README.md) | `xlsx-v1` | supported |
| [postgres](postgres/README.md) | `postgres-snapshot-v1` | supported |
| [mysql](mysql/README.md) | `mysql-snapshot-v1` | supported |
| [rest](rest/README.md) | `rest-v1` | supported |
| [odata](odata/README.md) | `odata-v4`, `odata-v3` | supported |
| [debezium](debezium/README.md) | `debezium-postgres-v1`, `debezium-mysql-v1` | partial (PostgreSQL live-tested; MySQL fixtures only) |
| [kafka](kafka/README.md) | `kafka-v1` | supported |
| [rabbitmq](rabbitmq/README.md) | `rabbitmq-mirror-v1` | supported |
| [otlp](otlp/README.md) | `otlp-json-v1` | supported |
| [webhook](webhook/README.md) | `webhook-v1` | supported |

Statuses:

- **supported**: implemented, and its read-only guarantees are covered by tests (against a
  throwaway live service where the protocol needs one: PostgreSQL, MySQL, Kafka, RabbitMQ,
  Debezium).
- **partial**: implemented, but part of the specified scope is missing or tested only with
  fixtures. The adapter README says what is missing.
- **not implemented**: named by the specification, with no code.

`just spec-check` runs `scripts/spec/layout.py`, which fails when this catalog and the adapter
ids registered in `internal/sources/connector.go` (`SupportedAdapters`) drift apart, when a
directory listed in the specification is missing, or when a path or test named in a README
does not exist.

Writing a new adapter: [docs/guides/adapters.md](../docs/guides/adapters.md).
