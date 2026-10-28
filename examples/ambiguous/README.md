# Ambiguous identity

Two warehouse records collapse onto one key after normalisation. The engine never merges
them silently and never reports a confirmed mismatch on an unresolved identity (SF-FR-10).

```sh
sh examples/ambiguous/run.sh
```
