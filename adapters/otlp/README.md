# OpenTelemetry traces (OTLP JSON)

- **Adapter ids:** `otlp-json-v1`
- **Status:** partial
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

An OTLP JSON trace export file below the import root.

## Read-only guarantees

- File rules as for CSV and JSON.
- Trace and parent-span links are kept as explicit evidence edges, never inferred from timestamps.

## Configuration (SourceSpec v1)

- `location`
- `eventId.traceField`, `eventId.spanField`, `eventId.parentSpanField` (defaults `trace_id`, `span_id`, `parent_span_id`)
- `keys`, `fields`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/file.go`

## Tests

- `internal/sources/sources_test.go::TestOTLPSpansKeepTraceLinks`

## Limits

- Partial: only exported OTLP JSON files are read. There is no OTLP/gRPC or OTLP/HTTP receiver and no protobuf encoding.
