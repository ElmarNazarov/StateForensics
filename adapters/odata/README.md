# OData v3 and v4 (including 1C publications)

- **Adapter ids:** `odata-v4`, `odata-v3`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

Entity sets of an OData service with server-driven paging.

## Read-only guarantees

- Only `GET`; `$top` is never sent, paging follows `$skiptoken`, `@odata.nextLink` and `__next`.
- Same egress, gap and redaction rules as REST.
- OData v4 `@odata.deltaLink` is followed; removed entries with key properties become deletions, others are quarantined.

## Configuration (SourceSpec v1)

- `location`
- `scope.entitySets`, `scope.entityTypeMap`
- `secretRef`, `auth.type` (`basic` for 1C)
- `completeness`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/http.go`

## Tests

- `internal/sources/sources_test.go::TestODataPaginationAndDelta`
- `internal/sources/sources_test.go::TestODataReadsWholeCollectionWithServerPaging`
- `internal/sources/sources_test.go::TestODataFollowsDeltaLink`
- `internal/sources/sources_test.go::TestODataMissingPageBecomesGap`

## Examples

- `examples/1c-odata-mock`

## Limits

- OData v3 has no delta support; every read is a full read of each entity set.
- Tested against local mocks; no real 1C installation is part of the suite.
