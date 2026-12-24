# OpenTelemetry traces (OTLP JSON)

- **Adapter ids:** `otlp-json-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

An OTLP JSON trace export file below the import root.

## Read-only guarantees

- File rules as for CSV and JSON.
- Trace and parent-span links are kept as explicit evidence edges, never inferred from timestamps.
- An attribute that would overwrite a span field or another attribute, or whose value has more than one typed member, quarantines the span.

## Configuration (SourceSpec v1)

- `location`
- `eventId.traceField`, `eventId.spanField`, `eventId.parentSpanField` (defaults `trace_id`, `span_id`, `parent_span_id`)
- `keys`, `fields`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/file.go`

## Tests

- `internal/sources/file_parsing_test.go::TestOTLPRefusesAmbiguousJSON`
- `internal/sources/file_parsing_test.go::TestOTLPAttributeConflictIsQuarantined`
- `internal/sources/sources_test.go::TestOTLPSpansKeepTraceLinks`

## Scope

The specification asks for trace import, not a receiver. Its support matrix (section 2)
lists, for streams, "webhook and OTel trace JSON import", and section 10 names the
`adapters/otlp` directory with no receiver role. This adapter therefore reads exported OTLP
JSON trace files; an OTLP/HTTP or OTLP/gRPC receiver, protobuf encoding and OTLP logs or
metrics are outside the specified scope. A deployment that wants pushed telemetry can export
it to files with an OpenTelemetry Collector (`file` exporter, JSON) and import those.

## Limits

- Only exported OTLP JSON trace files are read; the whole file must be one JSON document (a
  second document, a duplicate key or invalid UTF-8 refuses the file).
