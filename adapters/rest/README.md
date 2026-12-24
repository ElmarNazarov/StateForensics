# REST (JSON over HTTP)

- **Adapter ids:** `rest-v1`
- **Status:** supported
- **Capabilities:** see `SupportedAdapters` in `internal/sources/connector.go`

JSON collections from an HTTP API, page by page.

## Read-only guarantees

- Only `GET` is issued (plus the OAuth2 client-credentials token request).
- Every host, redirect and `next` link must be in `SF_ALLOW_HOSTS`; `https` to `http` downgrades are refused.
- A page that cannot be read, or a `200` page without its collection array (an error document from a proxy, say), is recorded as a gap, never as an empty page. Elements that are not objects are quarantined.
- Credentials and tokens are redacted from errors and gaps.

## Configuration (SourceSpec v1)

- `location`: base URL (no credentials, no credential-like query parameters)
- `scope.entitySets`, `scope.entityTypeMap`
- `secretRef` and `auth.type` (`bearer`, `basic`, `oauth2-client-credentials`), `auth.tokenUrl`, `auth.scopes`
- `completeness`: `declared-complete`, otherwise reads are `heuristic`
- `delta`: the incremental-token protocol. `delta.tokenField` names the response field that carries the opaque token (default `delta_token`); exactly one of `delta.queryParam` or `delta.header` says where the next pull sends it back. A header that carries credentials or protocol (`Authorization`, `Cookie`, `Host`, ...) is refused.

Delta reads:

- A response with a `deltaLink` / `delta_link` URL is followed by the next pull (no declaration needed).
- With `delta` declared, the opaque token of the last page is stored in the checkpoint and sent back on the next pull; each response rotates it.
- `410 Gone` means the token expired: the collection is read again in full in the same pull, and the boundary records the reset.
- Any other `4xx` refusal of the token (except `401`, `403`, `429`) is a gap: the changes since the previous read are unknown. The next pull reads the collection in full and closes the gap. The token never appears in gaps or errors.
- Without `delta` the token is recorded in the batch boundary but not sent, and the collection is re-read in full.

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
- `internal/sources/rest_delta_test.go::TestRESTSendsOpaqueDeltaTokenAsQueryParam`
- `internal/sources/rest_delta_test.go::TestRESTSendsOpaqueDeltaTokenAsHeader`
- `internal/sources/rest_delta_test.go::TestRESTDeltaTokenNeedsDeclaration`
- `internal/sources/rest_delta_test.go::TestRESTDeltaDeclarationValidated`
- `internal/sources/http_page_test.go::TestHTTPPageWithoutCollectionIsGap`
- `internal/sources/http_page_test.go::TestHTTPNonObjectElementIsReject`
- `internal/sources/egress_test.go::TestHTTPRedirectToDisallowedHostRefused`
- `internal/sources/egress_test.go::TestHTTPRedirectSchemeDowngradeRefused`
- `internal/sources/egress_test.go::TestHTTPNextLinkSchemeDowngradeRefused`

## Limits

- Tested against local HTTP test servers only; no third-party API is part of the suite.
