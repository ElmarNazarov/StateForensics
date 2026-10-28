# Events demo (CDC + Kafka)

ERP changes arrive through Debezium (PostgreSQL), warehouse reservations through a Kafka
topic. Both are fixture files here; switch `location` to `kafka://host:9092` for a live
broker (read-only: no consumer group, no committed offsets).

The warehouse handler records the ERP change id it consumed (`causation_id`), so the
evidence graph has an explicit, observed causal edge from the ERP update to the FAILED
handler event — the explanation is `MECHANISM_SUPPORTED`, not a timing guess.

```sh
sh examples/events-demo/run.sh
```
