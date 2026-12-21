# Test plan: Knowledge-time completeness

Kinds: positive (P), negative (N), missing information (M), denial (D), property (Pr).

| Behaviour | Kind | Test |
|---|---|---|
| Stale snapshot never confirms; a later read covering the cutoff does | N, P | `crates/diff/tests/reconcile.rs::stale_snapshot_never_confirms`<br>`internal/service/knowledge_time_test.go::TestStaleSnapshotNeverConfirms` |
| Allowed lateness alone keeps a finding pending | N | `crates/diff/tests/reconcile.rs::allowed_lateness_alone_keeps_finding_pending` |
| `INFRA_ERROR` distinct from `SOURCE_GAP` | P, N | `crates/diff/tests/reconcile.rs::infra_error_source_yields_infra_error_not_source_gap`<br>`internal/service/knowledge_time_test.go::TestInfraFailureYieldsInfraError`<br>`internal/sources/sources_test.go::TestHTTPUnreachableSourceIsInfraError` |
| Gap scoped to an entity type | P, N | `crates/diff/tests/reconcile.rs::entity_type_scoped_gap_affects_only_rules_reading_that_type`<br>`internal/service/knowledge_time_test.go::TestQuarantineGapScopedToEntityType` |
| Event without `event_time` known from its observed time | M | `crates/engine/tests/dispatch.rs::event_without_event_time_is_known_from_its_observed_time` |
| `known_at` reproduces what was known; future `known_at` refused; nothing known before the first read | P, D, M | `internal/service/knowledge_time_test.go::TestKnownAtReproducesWhatWasKnown` |
| Gap history as of `known_at` | P, N | `internal/service/knowledge_time_test.go::TestGapHistoryAsOfKnowledgeTime` |
| Attestation needs evidence and a second approver, and is bounded to an interval | D, N, P | `internal/service/knowledge_time_test.go::TestGapAttestationNeedsEvidenceAndSecondApprover` |
| Gap closed by a full read with a boundary | P, N | `internal/service/knowledge_time_test.go::TestGapClosedByFullReadWithBoundary`<br>`internal/service/knowledge_time_test.go::TestHTTPFailedPageReReadClosesGap`<br>`internal/service/retention_test.go::TestLegacyRetentionGapNeedsFreshCompleteRead`<br>`internal/service/retention_test.go::TestLegacyRetentionGapOnStreamNeedsResnapshotAfterGap` |
| Gap write failure stops the read before the checkpoint | N | `internal/service/knowledge_time_test.go::TestGapWriteFailureStopsReadBeforeCheckpoint` |
| Cross-batch ledger conflict (SF-T-09); checkpoint reset denial, idempotence, forward-skip gap, audit | N, D, P | `internal/service/knowledge_time_test.go::TestCrossBatchLedgerConflictQuarantinesAndBlocksAbsence` |
| Debezium snapshot in progress is partial | M | `internal/service/knowledge_time_test.go::TestDebeziumSnapshotInProgressIsPartial` |
| Stream watermark = start of the caught-up read; partial before the end | P, N | `internal/sources/sources_test.go::TestStreamWatermarkIsReadStartOfCaughtUpRead` |
| Retention before the read is a gap | N | `internal/sources/sources_test.go::TestStreamRetentionBeforeReadIsGap` |
| OData reads the whole collection (no `$top`, location query kept) | P | `internal/sources/sources_test.go::TestODataReadsWholeCollectionWithServerPaging` |
| API read heuristic unless declared | N | `internal/sources/sources_test.go::TestHTTPWithoutDeclarationIsHeuristic`<br>`internal/sources/sources_test.go::TestODataPaginationAndDelta` |
| A failed page is re-read by the next read | P | `internal/sources/sources_test.go::TestHTTPNewReadRestartsCollectionAfterFailedPage` |
| `Retry-After` honoured | P | `internal/sources/sources_test.go::TestHTTPHonoursRetryAfter` |
| Delta links followed (deletions, `@id`-only quarantined, expiry) | P, M | `internal/sources/sources_test.go::TestODataFollowsDeltaLink` |
| REST delta link URLs followed; opaque token falls back to a full read | P, N | `internal/sources/sources_test.go::TestRESTFollowsDeltaLink` |
| Retention horizon scoped to an entity type; legacy and untyped horizons cover the source | P, N | `internal/service/knowledge_time_test.go::TestRetentionHorizonScopedToEntityType` |
| Failing streams polled with backoff; failure count reset by a good read | P, N | `internal/daemon/daemon_test.go::TestStreamBackoff`<br>`internal/daemon/daemon_test.go::TestConnectorBacksOffFailingStreamingSources`<br>`internal/service/knowledge_time_test.go::TestFailedReadsCountedAndResetOnSuccess` |
| Basic and OAuth2 auth, refresh on 401, token URL allowlist, no leak | P, D | `internal/sources/sources_test.go::TestHTTPBasicAndOAuth2ClientCredentials` |
| 1C mock end to end (Basic auth, server paging) | P | `examples/1c-odata-mock/run.sh` |
