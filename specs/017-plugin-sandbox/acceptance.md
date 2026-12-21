# Acceptance — Plugin sandbox, registry and scheduled alerts

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Measured vs planned

- Measured (tests): sandbox isolation, determinism, limits, registry/approval, S10 alerts.
- Not measured: plugin throughput and sandbox overhead under load (no benchmark).

## Open gaps

- Connector plugins remain refused (adapters are built in).
- Alerts are pull-based only; push delivery is deliberately absent (ADR-0003 §4).
