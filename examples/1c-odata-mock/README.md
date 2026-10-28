# 1C:Enterprise OData (mock)

A synthetic OData v3 publication shaped like 1C `standard.odata` (verbose JSON, `__next`
paging, Cyrillic field names) is compared with a warehouse feed. The connector only issues
GET requests to an allowlisted host (`SF_ALLOW_HOSTS`), follows pagination and records a
gap if a page cannot be read.

Point `location` at a real publication (`https://host/base/odata/standard.odata`) with a
read-only 1C user and `secretRef: env://SF_ONEC_TOKEN` once the owner approves the scope.

```sh
sh examples/1c-odata-mock/run.sh
```
