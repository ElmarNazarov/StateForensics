# Checklists — Controlled cause-injection lab experiments

- [x] Faults exist only in lab fixtures; no production route, no real payload.
- [x] The lab receives tokenized state only; runs are authenticated per experiment id.
- [x] A reviewer other than the requester approves; rejection and expiry block.
- [x] The approval is bound to finding signature, hypothesis, fault and profile.
- [x] The hypothesis must be one the investigation raised; the fault must declare it.
- [x] A control run without the fault is required.
- [x] The record names profile and fixture version; the note disclaims any historical claim.
- [x] Experiments of an older finding signature are ignored.
- [x] SDK wiring (TypeScript, Python); MCP shows experiments read-only, no new tool.
