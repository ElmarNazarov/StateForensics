# 1C:Enterprise OData (mock)

A synthetic OData v3 publication shaped like 1C `standard.odata` (verbose JSON, `__next`
paging, Cyrillic field names) is compared with a warehouse feed. The connector only issues
GET requests to an allowlisted host (`SF_ALLOW_HOSTS`), follows pagination and records a
gap if a page cannot be read.

The connector authenticates with a project-scoped secret. `onec.source.yaml` holds the
placeholder `secretRef: env://SF_SECRET_PROJECT__ONEC_TOKEN`; `run.sh` replaces `PROJECT` with the
project it creates and sets a synthetic token that the mock also requires. Source secrets
must be `SF_SECRET_<PROJECT>__*` variables (or `file://<name>` under
`$SF_DATA_DIR/secrets/<project-id>/`); other forms such as `env://ONEC_TOKEN`,
`env://SF_ONEC_TOKEN` or the unscoped `env://SF_SECRET_ONEC_TOKEN` are refused with an error
that names this project's variable, `env://SF_SECRET_<PROJECT>__ONEC_TOKEN`.

Point `location` at a real publication (`https://host/base/odata/standard.odata`) with a
read-only 1C user and `secretRef: env://SF_SECRET_<PROJECT>__ONEC_TOKEN` once the source owner
approves the read scope. `<PROJECT>` is the project id upper-cased with every other character turned into `_`
(project `prj_01abc` → `SF_SECRET_PRJ_01ABC__ONEC_TOKEN`); a project can name only its own
env secrets.

```sh
sh examples/1c-odata-mock/run.sh
```
