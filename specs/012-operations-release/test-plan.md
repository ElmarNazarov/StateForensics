# Test plan — Operations, scale and release

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-38 | `internal/cas/cas_test.go::TestFSRoundTripAndIntegrity`<br>`internal/storage/store_test.go::TestFileStorePersistsAcrossRestart`<br>`internal/storage/store_test.go::TestPGStoreContract`<br>`internal/service/retention_test.go::TestRetentionPurgeNeverCreatesConfirmedMismatch`<br>`internal/service/retention_test.go::TestRetentionPurgesOnlySupersededHistory`<br>`internal/service/retention_test.go::TestLegacyRetentionGapNeedsFreshCompleteRead` |
| SF-FR-39 |  |
| SF-FR-40 |  |
| SF-NFR-01 |  |
| SF-NFR-03 |  |
| SF-NFR-04 |  |
| SF-NFR-17 |  |
| SF-NFR-18 |  |
| SF-NFR-19 |  |
| SF-NFR-22 |  |
| SF-T-33 | `internal/storage/store_test.go::TestFileStorePersistsAcrossRestart`<br>`internal/storage/store_test.go::TestPGStoreContract`<br>`internal/cas/cas_test.go::TestFSRoundTripAndIntegrity` |
| SF-T-34 |  |
