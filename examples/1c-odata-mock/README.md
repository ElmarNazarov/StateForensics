# 1C:Enterprise OData (mock)

A synthetic OData v3 publication shaped like 1C `standard.odata` (verbose JSON, `__next`
paging, Cyrillic field names) is compared with a warehouse feed. The connector only issues
GET requests to an allowlisted host (`SF_ALLOW_HOSTS`), follows pagination and records a
gap if a page cannot be read.

The connector authenticates with `secretRef: env://SF_SECRET_ONEC_TOKEN`; `run.sh` sets a
synthetic token that the mock also requires. Source secrets must be `SF_SECRET_*` variables
(or `file://<name>` under `$SF_DATA_DIR/secrets/<project-id>/`); the older form
`env://SF_ONEC_TOKEN` is refused with an error that names the new one.

Point `location` at a real publication (`https://host/base/odata/standard.odata`) with a
read-only 1C user, set `SF_SECRET_ONEC_TOKEN` in the server environment, and approve the
scope as the owner.

```sh
sh examples/1c-odata-mock/run.sh
```
