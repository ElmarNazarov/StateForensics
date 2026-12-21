# Test plan — Plugin sandbox, registry and scheduled alerts

| Area | Tests |
|---|---|
| Manifest preflight, capabilities | `internal/plugins/sandbox_test.go::TestManifestPreflight` |
| Transform execution and contract validation | `internal/plugins/sandbox_test.go::TestTransformRunsInSandbox` |
| No filesystem/network/environment; determinism | `internal/plugins/sandbox_test.go::TestSandboxIsIsolatedAndDeterministic` |
| Time, CPU, memory and output limits; crash; cancel | `internal/plugins/sandbox_test.go::TestSandboxEnforcesLimits` |
| Foreign imports and non-WebAssembly artifacts | `internal/plugins/sandbox_test.go::TestSandboxRefusesForeignImportsAndInvalidModules` |
| Digest pinning | `internal/plugins/sandbox_test.go::TestDigestPinFailsClosed` |
| Contract suite and reproducible digest | `internal/plugins/sandbox_test.go::TestConformanceSuiteIsReproducible` |
| Lab-adapter plugins in the lab profile | `internal/plugins/labprofile_test.go::TestLabProfileRunsAdapterPlugin` |
| Registry and approval workflow | `internal/service/plugins_test.go::TestPluginRegistryAndApprovalWorkflow` |
| Transform during ingest, quarantine, fail closed | `internal/service/plugins_test.go::TestIngestAppliesApprovedTransformPlugin` |
| S10 alert content, sanitization, suspension, pagination, counters | `internal/service/schedule_alerts_test.go::TestS10ScheduledReconciliationProducesSanitizedAlert` |
| Skipped-slot alerts and budget | `internal/service/schedule_alerts_test.go::TestS10ScheduleBudgetAndSkippedSlotAlerts` |
| Schedule governance (approved rules, current authority) | `internal/service/authz_test.go::TestSchedulesRunOnlyApprovedRulesUnderCurrentAuthority` |
| Alerts over REST, SSE and /metrics | `internal/api/alerts_test.go::TestScheduleAlertsAreServedByListStreamAndMetrics` |
| OpenAPI covers the new routes | `internal/api/routes_test.go::TestOpenAPICoversEveryRoute` |
