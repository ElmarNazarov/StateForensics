# Test plan — Case bundles and offline replay

Positive, negative, missing-information and denial cases are covered where listed.

| Requirement | Tests |
|---|---|
| SF-FR-31 | `crates/artifact/src/bundle.rs::export_policy`<br>`crates/artifact/src/bundle.rs::roundtrip_and_tamper`<br>`crates/engine/tests/dispatch.rs::bundle_roundtrip_via_dispatch`<br>`examples/erp-demo/run.sh` |
| SF-NFR-11 | `examples/erp-demo/run.sh` |
| SF-NFR-12 | `examples/erp-demo/run.sh` |
| SF-T-29 | `crates/artifact/src/bundle.rs::roundtrip_and_tamper`<br>`crates/artifact/src/bundle.rs::export_policy`<br>`crates/engine/tests/dispatch.rs::bundle_roundtrip_via_dispatch`<br>`examples/erp-demo/run.sh` |
