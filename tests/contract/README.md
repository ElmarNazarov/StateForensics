# Contract suites against every implementation

The suites live next to the code they specify; this package only enumerates the
implementations, so adding a backend, a sample plugin or a lab profile here holds it to the same
contract.

| Test | Proves | Requirements |
|---|---|---|
| `TestStorageContractFileStore` | `storage.RunContract` (CRUD and project scoping, pagination, ledger duplicate/redelivery/conflict semantics, purge, monotonic checkpoints, leases, audit chain, idempotency, backup/restore incl. tampered backups) on the file store in memory and on disk, and the disk store reads back identically after a restart | SF-FR-38, SF-T-33 |
| `TestPGStorageContract` | the same contract on PostgreSQL (needs `SF_TEST_PG_DSN`) | SF-FR-38, SF-T-33 |
| `TestPluginConformanceEveryImplementation` | `plugins.RunSuite` passes in the WebAssembly sandbox for every sample plugin kind (transform, lab adapter), built from source | §17.2 |
| `TestLabFixtureContractEveryProfile` | every built-in lab profile (compose-demo@1, shipping-demo@1): typed, unique adapters; every approved action kind covered; manual correction and direct mutation never execute; unsupported adapter, absent entity and missing idempotency key are typed refusals that leave the run unchanged | SF-FR-29, §8.5 |

The per-adapter positive/negative cases of each lab profile stay in `internal/lab`
(`TestAdapterContracts`).
