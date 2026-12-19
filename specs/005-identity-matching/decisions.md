# Decisions — Identity and matching

Feature-level decisions. Project-wide decisions are ADRs in `docs/adr/`.

## D-005-1 Crosswalk revisions are validated when written

`AddCrosswalk` (used by the crosswalk revision API and by match-candidate approval, so
there is no unvalidated write path) refuses an entry whose logical id
lacks the `<entityType>:` prefix, names an entity type no rule set of the project declares,
or whose entity type does not map the entry's source (the last two only once the project
has a rule set, so a crosswalk can be prepared before rules). Bounds must be RFC 3339 or
`YYYY-MM-DD` and `validFrom < validTo`. Among approved entries, overlapping validity is
refused when one `(source, namespace, externalId)` maps to two logical ids, or when two
external ids of one source and namespace map to one logical id; only conflicts that involve
an entry of the new revision are reported, so a legacy conflict does not block unrelated
edits. Candidate, rejected and retired entries never conflict. The engine keeps its
normalisation of bare legacy entries for revisions stored before these checks.

*Why:* the admitted limit "crosswalk prefix" let a mapping apply to the wrong entity type
or two mappings apply at once.

## D-005-2 Fuzzy candidates are bounded without truncating before scoring

Unmatched records are processed in `record_ref` order. The pool is the block's records of
other sources. A pool above `maxBlockSize` (default 1000, at most 100000) is not scored and
the record stays unmatched (`fuzzy_block_over_limit`, limit kind `block_cap`). Otherwise
every pool record is scored, candidates above the threshold are ranked (score, then logical
id), the ambiguity margin is computed over the full ranking, and only then the list is cut
to `maxCandidates` (limit kind `candidate_cap`, with the pool size). With fuzzy enabled and
no blocking keys there is no block at all: each unmatched record gets a
`no_blocking_keys` limit and no candidates. Limits are part of the match digest.

*Why:* truncating the pool before scoring could hide the best candidate and make the margin
wrong; a global block is the quadratic cross join SF-NFR-02 forbids.

## D-005-3 Matching policy objects are closed

`FuzzyCfg`, `FuzzyFeature`, `ParentRef`, `MatchingSpec`, `EntityTypeSpec` and source
bindings refuse unknown fields; `validate_rules` checks feature kinds, positive weights,
`threshold`/`margin` in 0..1, `maxCandidates` 1..1000 and `maxBlockSize` 1..100000.
