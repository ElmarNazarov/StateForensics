# Acceptance — Team profile

No item is `accepted` yet: acceptance needs an independent reviewer (SD-08).

## Open gaps

- The SF-NFR-03 artifact is a single-Docker-host simulation (three worker containers sharing
  one host with the broker, the database and unrelated workloads), not the 3-node reference
  cluster of the specification.
- The Helm team profile is verified by render and lint checks only; it has not been installed
  on a real cluster.
- Kafka and ClickHouse are verified against local single-node containers, not production
  clusters.
