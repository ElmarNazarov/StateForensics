# JSON and JSON Lines

- **Adapter ids:** `json-v1`, `jsonl-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

A JSON array or a JSON Lines file below the import root.

## Read-only guarantees

- One JSON value per record: trailing data, invalid UTF-8, duplicate keys and field-name collisions (`{"a.b":..,"a":{"b":..}}`) are quarantined with the raw bytes, never repaired or resolved silently.
- Same file rules as CSV: read-only open, import-root confinement, protected paths refused.
- Numbers are kept as their JSON text, so no float rounding happens before the engine.
- Lines that do not parse are quarantined with the raw digest.

## Configuration (SourceSpec v1)

- `location`
- `limits.maxRows`, `limits.maxBytes`
- `completeness`
- `scope.entityType`, `keys`, `fields`, `time`, `eventId` (including `eventId.causationField`)

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/file.go`

## Tests

- `internal/sources/file_parsing_test.go::TestJSONLStrictDecodingQuarantines`
- `internal/sources/file_parsing_test.go::TestJSONArrayStrict`
- `internal/sources/jsonstrict_test.go::TestDecodeStrictRefusesTrailingDataInvalidUTF8AndDuplicateKeys`
- `internal/sources/jsonstrict_test.go::TestFlattenStrictCollisionIsAnError`
- `internal/sources/sources_test.go::TestJSONLPreservesNumbersAndQuarantines`
- `internal/sources/encoding_test.go::TestRowLimitAppliesToJSONAndXLSX`
- `internal/sources/protected_test.go::TestFileSourceRefusesProtectedPaths`

## Examples

- `examples/late-data`
- `examples/ambiguous`
