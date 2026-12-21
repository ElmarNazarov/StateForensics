# Checklists — Identity and matching

## Identity

- [x] Logical ids are `<entityType>:<key>`; composite parts are escaped (SF-T-11).
- [x] Crosswalk entries are scoped to an entity type and validated on write.
- [x] Approved mappings never overlap in validity for one external id or one logical id.

## Matching

- [x] Exact first; fuzzy is never decisive and goes to review (SF-T-12).
- [x] No record is assigned to two logical ids; result independent of input order.
- [x] Fuzzy needs blocking keys; every block is bounded; caps and limits are reported
      (SF-NFR-02).
- [x] The candidate cap is applied after scoring the whole block.
