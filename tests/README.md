# Cross-cutting test suites

Black-box suites that span packages, next to the package tests under `internal/`. They start a
deployment in-process (`tests/internal/harness`: API over real HTTP, file store or
PostgreSQL, CAS, the reference engine and the in-process lab fixtures, four-eyes review) and
drive it through the public API, the CLI binary or the documented extension points, on the
synthetic `examples/erp-demo` data.

| Directory | What it proves |
|---|---|
| [contract](contract/README.md) | every shared contract suite holds for every implementation |
| [e2e](e2e/README.md) | the CLI binary takes the example from an empty deployment to a verified bundle |
| [security](security/README.md) | cross-project isolation of API and lab, secrets at rest, audit tamper evidence |
| [recovery](recovery/README.md) | worker loss, graceful drain, upgrade from the previous schema |
| [parity](parity/) | REST, CLI, SDKs and MCP agree (`just parity-test`) |

Run: `just test-suites` (CI job `suites`). Tests whose names contain `PG` need
`SF_TEST_PG_DSN` and run in `just go-test-pg` (CI job `postgres`), each on a database of its
own; without the variable they skip.
