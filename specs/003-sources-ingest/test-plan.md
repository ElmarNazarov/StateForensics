# Test plan — Read-only sources and ingestion ledger

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-02 | `internal/sources/sources_test.go::TestHTTPEgressDeniedByDefault`<br>`internal/sources/sources_test.go::TestSQLRequiresApprovedTablesAndSecret`<br>`internal/sources/sources_test.go::TestSafeJoinRejectsTraversal` |
| SF-FR-03 | `crates/artifact/src/bundle.rs::rejects_traversal_and_bombs`<br>`internal/sources/sources_test.go::TestCSVQuarantinesMalformedRows`<br>`internal/sources/sources_test.go::TestCSVRejectsDuplicateHeader`<br>`internal/sources/sources_test.go::TestJSONLPreservesNumbersAndQuarantines`<br>`internal/sources/sources_test.go::TestXLSXFormulaCellsQuarantinedAndMacrosRefused` |
| SF-FR-04 | `internal/sources/sources_test.go::TestSQLRequiresApprovedTablesAndSecret`<br>`internal/storage/store_test.go::TestPGStoreContract`<br>`internal/service/sql_snapshot_test.go::TestSQLReSnapshotIsNewObservationNotConflict` |
| SF-FR-05 | `examples/1c-odata-mock/run.sh`<br>`internal/sources/sources_test.go::TestODataMissingPageBecomesGap`<br>`internal/sources/sources_test.go::TestODataPaginationAndDelta` |
| SF-FR-06 | `crates/canonical/src/envelope.rs::redelivery_has_same_content_digest_but_distinct_delivery`<br>`internal/sources/sources_test.go::TestDebeziumFixtureBoundaryAndOffsetGap`<br>`internal/service/ingest_state_test.go::TestStreamingSourceStaysPolledAfterQuarantineAndReadError`<br>`internal/daemon/daemon_test.go::TestConnectorKeepsPollingFailedStreamingSources` |
| SF-FR-07 | `examples/events-demo/run.sh`<br>`internal/api/api_test.go::TestAPIWebhookSignatureAndReplay`<br>`internal/sources/sources_test.go::TestRabbitRefusesNonMirrorQueue`<br>`internal/sources/sources_test.go::TestWebhookSignatureReplayAndStale`<br>`internal/service/webhook_test.go::TestWebhookRetryAfterFailedIngestIsAccepted`<br>`internal/sources/webhook_replay_test.go` |
| SF-FR-09 | `crates/canonical/src/envelope.rs::redelivery_has_same_content_digest_but_distinct_delivery`<br>`crates/engine/src/pipeline.rs`<br>`internal/sources/sources_test.go::TestDebeziumFixtureBoundaryAndOffsetGap` |
| SF-FR-10 | `crates/canonical/src/envelope.rs::undeclared_field_is_quarantined`<br>`crates/canonical/src/envelope.rs::unknown_schema_version_is_quarantined` |
| SF-NFR-09 | `crates/diff/tests/reconcile.rs::source_gap_never_confirms_missing`<br>`internal/service/ingest_state_test.go::TestBatchRevisionIsMonotonicPastListPage` |
| SF-NFR-10 | `crates/canonical/src/envelope.rs::redelivery_has_same_content_digest_but_distinct_delivery` |
| SF-T-02 | `internal/sources/sources_test.go::TestSQLRequiresApprovedTablesAndSecret`<br>`internal/sources/sources_test.go::TestHTTPEgressDeniedByDefault`<br>`internal/sources/sources_test.go::TestSafeJoinRejectsTraversal` |
| SF-T-03 | `internal/sources/sources_test.go::TestCSVQuarantinesMalformedRows`<br>`internal/sources/sources_test.go::TestCSVRejectsDuplicateHeader`<br>`internal/sources/sources_test.go::TestJSONLPreservesNumbersAndQuarantines`<br>`internal/sources/sources_test.go::TestXLSXFormulaCellsQuarantinedAndMacrosRefused`<br>`crates/artifact/src/bundle.rs::rejects_traversal_and_bombs` |
| SF-T-04 | `internal/sources/sources_test.go::TestSQLRequiresApprovedTablesAndSecret`<br>`internal/storage/store_test.go::TestPGStoreContract` |
| SF-T-05 | `internal/sources/sources_test.go::TestODataPaginationAndDelta`<br>`internal/sources/sources_test.go::TestODataMissingPageBecomesGap`<br>`examples/1c-odata-mock/run.sh` |
| SF-T-06 | `internal/sources/sources_test.go::TestDebeziumFixtureBoundaryAndOffsetGap`<br>`crates/canonical/src/envelope.rs::redelivery_has_same_content_digest_but_distinct_delivery` |
| SF-T-07 | `internal/sources/sources_test.go::TestRabbitRefusesNonMirrorQueue`<br>`internal/sources/sources_test.go::TestWebhookSignatureReplayAndStale`<br>`internal/api/api_test.go::TestAPIWebhookSignatureAndReplay`<br>`examples/events-demo/run.sh` |
| SF-T-09 | `crates/engine/src/pipeline.rs`<br>`crates/canonical/src/envelope.rs::redelivery_has_same_content_digest_but_distinct_delivery` |
| SF-T-10 | `crates/canonical/src/envelope.rs::unknown_schema_version_is_quarantined`<br>`crates/canonical/src/envelope.rs::undeclared_field_is_quarantined` |
