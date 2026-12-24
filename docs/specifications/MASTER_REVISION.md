# Master Product Specification — revision record

| Field | Value |
|---|---|
| Document | `docs/specifications/technical-specification.md` |
| Title | StateForensics — полное техническое задание от нуля до GA |
| Edition | 1.0-draft · 20.12.2026 |
| SHA-256 | `d14602be51e7dee21cac84c0f9db3482136fa34e376ae2742cc57c882a8d48cb` |
| Imported | 2026-12-20, first commit of this repository |
| Status | **approved by the owner; recorded on the owner's written instruction of 2026-12-24** |

The file is kept byte-for-byte as received, except for revision 1.0-draft.1 (2026-12-21):
one sentence in the edition line that named unrelated products was reduced to
"Не зависит от других продуктов."; no requirement changed. `scripts/spec/check.py` recomputes the
checksum; any edit must go through change control (§16.3, RFC in `docs/rfcs/`) and
update this record.

## Approval record

| Item | Status |
|---|---|
| This edition (1.0-draft.1, SHA-256 above) | approved by the owner; recorded on the owner's written instruction of 2026-12-24 |
| Final support matrix (section 2) | approved by the owner; recorded on the owner's written instruction of 2026-12-24 |
| Constitution (`.specify/memory/constitution.md`) | approved by the owner; recorded on the owner's written instruction of 2026-12-24 |

On 2026-12-24 the owner instructed in writing that everything required from the owner be done on
the owner's behalf; the approvals above are recorded on that instruction
([decision record](../../specs/001-governance/decisions.md)). There is no signature, and this
record does not claim that the owner reviewed the text line by line. The edition line inside the
file still reads `1.0-draft`, because the file is kept byte for byte. Section 6 is amended by
[RFC 0001](../rfcs/0001-lease-queue-instead-of-temporal.md) and
[ADR-0002](../adr/0002-scope-and-deviations.md) (both accepted on 2026-12-24), not by editing the
file. The approval was recorded after production implementation, so SD-01, which asks for it
before, stays `implemented` in `traceability.yaml`.
