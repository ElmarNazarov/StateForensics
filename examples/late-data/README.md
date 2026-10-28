# Late data

Shows SF-FR-16: inside the allowed lag a difference is `PENDING_WINDOW`, not a mismatch.
When the late warehouse event arrives, the next reconciliation revises the finding.

```sh
sh examples/late-data/run.sh
```
