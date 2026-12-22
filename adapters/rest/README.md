# REST (JSON over HTTP)

- **Adapter ids:** `rest-v1`
- **Status:** partial
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

JSON collections from an HTTP API, page by page.

## Read-only guarantees

- Only `GET` is issued (plus the OAuth2 client-credentials token request).
- Every host, redirect and `next` link must be in `SF_ALLOW_HOSTS`; `https` to `http` downgrades are refused.
- A page that cannot be read is recorded as an `unreadable_page` gap, never as an empty page.
- Credentials and tokens are redacted from errors and gaps.

## Configuration (SourceSpec v1)

- `location`: base URL (no credentials, no credential-like query parameters)
- `scope.entitySets`, `scope.entityTypeMap`
- `secretRef` and `auth.type` (`bearer`, `basic`, `oauth2-client-credentials`), `auth.tokenUrl`, `auth.scopes`
- `completeness`: `declared-complete`, otherwise reads are `heuristic`

Schema: `schemas/source/source-spec.v1.schema.json`. Full reference: [sources guide](../../docs/guides/sources.md).

## Implementation

- `internal/sources/http.go`
- `internal/sources/egress.go`

## Tests

- `internal/sources/sources_test.go::TestHTTPWithoutDeclarationIsHeuristic`
- `internal/sources/sources_test.go::TestHTTPNewReadRestartsCollectionAfterFailedPage`
- `internal/sources/sources_test.go::TestHTTPHonoursRetryAfter`
- `internal/sources/sources_test.go::TestHTTPBasicAndOAuth2ClientCredentials`
- `internal/sources/sources_test.go::TestHTTPUnreachableSourceIsInfraError`
- `internal/sources/sources_test.go::TestHTTPEgressDeniedByDefault`
- `internal/sources/sources_test.go::TestHTTPReReadsFinishedCollection`
- `internal/sources/sources_test.go::TestRESTFollowsDeltaLink`
- `internal/sources/egress_test.go::TestHTTPRedirectToDisallowedHostRefused`
- `internal/sources/egress_test.go::TestHTTPRedirectSchemeDowngradeRefused`
- `internal/sources/egress_test.go::TestHTTPNextLinkSchemeDowngradeRefused`

## Limits

- Partial: a `deltaLink` / `delta_link` URL is followed, but an opaque `delta_token` is only recorded in the batch boundary and not sent back, so such sources are re-read in full (the capability list in `internal/sources/connector.go` names `incremental-token`).
- Tested against local HTTP test servers only; no third-party API is part of the suite.
