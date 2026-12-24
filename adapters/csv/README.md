# CSV

- **Adapter ids:** `csv-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

A CSV file below the import root (`SF_IMPORT_ROOT`, or `--import-root` in local CLI mode).

## Read-only guarantees

- A malformed row is quarantined with its line number and raw bytes. A cell that looks like a formula (`=` or `@`, or `+`/`-` followed by a letter or containing `(` or `!`) quarantines its row, as XLSX formula cells do; `-5` and `+7 999 ...` stay values.
- Opens the file read-only; absolute paths, `..`, symlinked directories and the reserved entries of the data directory are refused.
- Numbers stay text and ids keep leading zeros; typing is done by the engine.
- Malformed rows and duplicate headers are quarantined with a reason and the raw digest, never dropped silently.

## Configuration (SourceSpec v1)

- `location`: path relative to the import root
- `format.encoding`: `utf-8` (default), `windows-1251` or `latin1`
- `limits.maxRows`, `limits.maxBytes`, `limits.maxColumns`
- `completeness`: `declared-complete` or `snapshot-boundary` when the file is a full export
- `scope.entityType`, `keys`, `fields`, `time`, `eventId`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/file.go`
- `internal/sources/util.go`

## Tests

- `internal/sources/file_parsing_test.go::TestCSVParseErrorInFirstFieldIsQuarantined`
- `internal/sources/file_parsing_test.go::TestCSVRejectRawHoldsRowBytes`
- `internal/sources/file_parsing_test.go::TestCSVFormulaLikeCellsQuarantined`
- `internal/sources/sources_test.go::TestCSVQuarantinesMalformedRows`
- `internal/sources/sources_test.go::TestCSVRejectsDuplicateHeader`
- `internal/sources/encoding_test.go::TestCSVDeclaredEncodingDecodesToUTF8`
- `internal/sources/sources_test.go::TestSafeJoinRejectsTraversal`
- `internal/sources/safejoin_test.go::TestSafeJoinRejectsSymlinkedDirectory`
- `internal/sources/protected_test.go::TestFileSourceRefusesProtectedPaths`

## Examples

- `examples/erp-demo`
