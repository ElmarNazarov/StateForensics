# Test plan — API, CLI, SDK, MCP and web UI

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-33 | `apps/web/lib/web.test.ts` |
| SF-FR-34 | `internal/api/routes_test.go::TestOpenAPICoversEveryRoute`<br>`internal/mcpserver/mcpserver_test.go::TestToolErrorsUseStableCodesAndScopesAreEnforced`<br>`internal/mcpserver/mcpserver_test.go::TestToolSurfaceIsExactAndHasNoDangerousTools`<br>`sdk/python/tests/test_client.py`<br>`sdk/typescript/test/client.test.ts` |
| SF-FR-35 | `internal/api/routes_test.go::TestOpenAPICoversEveryRoute`<br>`internal/mcpserver/mcpserver_test.go::TestToolErrorsUseStableCodesAndScopesAreEnforced`<br>`internal/mcpserver/mcpserver_test.go::TestToolSurfaceIsExactAndHasNoDangerousTools`<br>`sdk/python/tests/test_client.py`<br>`sdk/typescript/test/client.test.ts` |
| SF-FR-37 | `internal/api/routes_test.go::TestOpenAPICoversEveryRoute`<br>`internal/mcpserver/mcpserver_test.go::TestToolErrorsUseStableCodesAndScopesAreEnforced`<br>`internal/mcpserver/mcpserver_test.go::TestToolSurfaceIsExactAndHasNoDangerousTools`<br>`sdk/python/tests/test_client.py`<br>`sdk/typescript/test/client.test.ts` |
| SF-NFR-16 |  |
| SF-NFR-20 | `apps/web/lib/web.test.ts` |
| SF-T-31 | `apps/web/lib/web.test.ts` |
| SF-T-32 | `internal/mcpserver/mcpserver_test.go::TestToolSurfaceIsExactAndHasNoDangerousTools`<br>`internal/mcpserver/mcpserver_test.go::TestToolErrorsUseStableCodesAndScopesAreEnforced`<br>`internal/api/routes_test.go::TestOpenAPICoversEveryRoute`<br>`sdk/python/tests/test_client.py`<br>`sdk/typescript/test/client.test.ts` |
