# Security policy

StateForensics is designed to never change the systems it reads. A report that any code
path can write to a source, publish to a live topic, execute SQL or commands, or reach the
network from the lab is treated as **critical**.

## Reporting

Until a public repository and contact exist, report privately to the project owner. Do not
open a public issue for a vulnerability. Please include affected versions, reproduction
steps with synthetic data only, and impact.

## Scope

The API, workers, connectors, CLI, MCP server, engine, web UI, SDKs, AI helper, container
image and Helm chart. See the [security model](docs/security/threat-model.md).

## Handling data

Never attach real customer data or credentials to a report. Fixtures in this repository
are synthetic.
