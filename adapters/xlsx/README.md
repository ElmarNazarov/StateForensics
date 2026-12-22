# XLSX workbooks

- **Adapter ids:** `xlsx-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Sheets of an `.xlsx` workbook below the import root; every sheet in `scope.tables` is read.

## Read-only guarantees

- Macro-enabled workbooks are refused and formula cells are quarantined, so no workbook logic is evaluated.
- Zip-bomb limits on the archive, plus the usual import-root rules.

## Configuration (SourceSpec v1)

- `location`
- `scope.tables` (sheet names) and `scope.entityTypeMap` (sheet to entity type)
- `limits.maxRows`, `limits.maxBytes`, `limits.maxColumns`
- `keys`, `fields`, `time`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/file.go`

## Tests

- `internal/sources/sources_test.go::TestXLSXFormulaCellsQuarantinedAndMacrosRefused`
- `internal/sources/encoding_test.go::TestXLSXSheetsRouteEntityTypes`
- `internal/sources/encoding_test.go::TestRowLimitAppliesToJSONAndXLSX`
