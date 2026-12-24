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

## D-005-4 Legal form is a separate attribute of an organisation name

The default `jaro_winkler` feature compares organisation names. Both names are normalised
(lower case, dots removed, other punctuation as spaces, whitespace collapsed); a trailing
token that is a known legal-form spelling (LLC, Ltd/Limited, PLC, Inc, Corp, GmbH, AG, KG, SA,
SARL, SRL, SpA, BV, NV, Oy, OOO, AO, PAO), preceded by a non-empty trading name, becomes a
canonical legal-form attribute. Jaro-Winkler is computed over the trading names. When both
names carry a legal form and the canonical forms differ, the similarity is multiplied by
`LEGAL_FORM_MISMATCH_FACTOR` (0.5): same trading name, different legal form means a
different legal entity (a sister company), not a typo. A missing legal form on either side is
unknown and not penalised, so a payer typed without its form still matches, and when two
sister companies are both in the block such a record has no clear winner and is held for
review (`fuzzy_margin_insufficient`). `param: "raw"` keeps the previous plain lower-case
Jaro-Winkler over the whole string (for fields that are not organisation names); any other
parameter is refused by rule validation. The comparison is symmetric and deterministic; block
caps, candidate caps and fail-closed behaviour are unchanged, and amount tolerance is not
touched (a payment net of a bank fee beyond the declared tolerance stays a miss; no implicit
fee allowance).

*Why:* the fuzzy suite (SF-NFR-07) measured top-1 precision 0.9472 with the plain string
similarity; every false proposal was a sister company whose name differed only in the legal
form, which plain Jaro-Winkler scores above 0.9. Measured after the change:
`benchmarks/results/sfbench-fuzzy-all-20261221T235653Z.md` and
`benchmarks/results/sfbench-fuzzy-holdout-20261221T235704Z.md`.

## D-005-5 Look-alike keys are ambiguous, not missing; NFC only when approved

Key text is compared exactly; §8.2 allows normalisation only when approved. Two logical ids
assigned by key whose key parts are canonically equivalent (NFC) or confusable (UTS #39
skeleton) are therefore not merged. They are reported as `canonically_equivalent_key` or
`confusable_key` conflicts (with `stats.confusable`), and the pipeline treats both identities
as ambiguous, so reconciliation yields `AMBIGUOUS_IDENTITY` instead of a confirmed missing
record. A group is reported only when at least one key part is non-ASCII: ASCII look-alikes
(`O`/`0`, `l`/`1`) are ordinary distinct identifiers. Crosswalk-assigned ids are not checked
(the crosswalk is an approved mapping). The new approved key normalisation `nfc` composes
key parts to NFC, so a contract that declares it treats canonically equivalent spellings as
one key (a collision inside one source is still a `key_collision`).

*Why:* the unseen-failure holdout (`docs/bench/unseen-holdout.md`, U-07, U-08) confirmed a
homoglyph key (Cyrillic Ka) and an NFD key as missing records.

## D-005-6 Numeric key parts compare by value

A numeric key part is keyed by its normalised value, so `7` and `7.00` are one key (the
source text is kept on the record). Decimal tolerances in matching use exact, checked
arithmetic.
