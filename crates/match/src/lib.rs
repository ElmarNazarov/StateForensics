//! Identity model and match engine (spec §8.2, SF-FR-11/12).
//!
//! Order of evaluation: approved crosswalk → composite key. Key collisions and crosswalk
//! conflicts become `Ambiguous`. Fuzzy scoring only produces *review candidates*; a fuzzy
//! score never makes an identity decisive (SF-NFR-06: zero false definitive matches).

use rayon::prelude::*;
use serde::{Deserialize, Serialize};
use sf_canonical::Value;
use std::collections::{BTreeMap, BTreeSet};
use unicode_normalization::UnicodeNormalization;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MatchRecord {
    pub record_ref: String,
    pub source: String,
    /// Normalized source key string (joined key values).
    pub external_id: String,
    /// Canonical fields after field mapping (logical field names).
    pub fields: MatchFields,
}

/// Fields of a match record: a sorted list in one allocation (a large run has one record per
/// source record, SF-NFR-01), read and written as a JSON object like a `BTreeMap`.
#[derive(Debug, Clone, Default, PartialEq)]
pub struct MatchFields(Vec<(String, Value)>);

impl MatchFields {
    pub fn get(&self, k: &str) -> Option<&Value> {
        self.0.binary_search_by(|(n, _)| n.as_str().cmp(k)).ok().map(|i| &self.0[i].1)
    }

    /// Insert or replace a field.
    pub fn insert(&mut self, k: String, v: Value) {
        match self.0.binary_search_by(|(n, _)| n.as_str().cmp(&k)) {
            Ok(i) => self.0[i].1 = v,
            Err(i) => self.0.insert(i, (k, v)),
        }
    }

    pub fn iter(&self) -> impl Iterator<Item = (&String, &Value)> {
        self.0.iter().map(|(k, v)| (k, v))
    }
}

impl From<BTreeMap<String, Value>> for MatchFields {
    fn from(m: BTreeMap<String, Value>) -> Self {
        MatchFields(m.into_iter().collect())
    }
}

/// Later pairs replace earlier ones with the same name (as collecting into a map does).
impl FromIterator<(String, Value)> for MatchFields {
    fn from_iter<I: IntoIterator<Item = (String, Value)>>(it: I) -> Self {
        it.into_iter().collect::<BTreeMap<String, Value>>().into()
    }
}

impl Serialize for MatchFields {
    fn serialize<S: serde::Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.collect_map(self.0.iter().map(|(k, v)| (k, v)))
    }
}

impl<'de> Deserialize<'de> for MatchFields {
    fn deserialize<D: serde::Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        BTreeMap::<String, Value>::deserialize(d).map(Into::into)
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct SourceMapping {
    /// Logical key fields as found in this source (after field mapping).
    #[serde(default)]
    pub key: Vec<String>,
    #[serde(default, rename = "useCrosswalk")]
    pub use_crosswalk: bool,
    /// Approved key normalisation per key field: trim | upper | lower | nfc | none.
    #[serde(default)]
    pub normalize: BTreeMap<String, String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ParentRef {
    #[serde(rename = "entityType")]
    pub entity_type: String,
    pub key: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct EntityTypeCfg {
    pub name: String,
    pub key: Vec<String>,
    #[serde(default)]
    pub regulated: bool,
    #[serde(default)]
    pub parent: Option<ParentRef>,
    pub sources: BTreeMap<String, SourceMapping>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct CrosswalkEntry {
    pub source: String,
    #[serde(default)]
    pub namespace: String,
    #[serde(rename = "externalId")]
    pub external_id: String,
    #[serde(rename = "logicalId")]
    pub logical_id: String,
    pub status: String,
    #[serde(default, rename = "validFrom")]
    pub valid_from: Option<String>,
    #[serde(default, rename = "validTo")]
    pub valid_to: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FuzzyFeature {
    pub field: String,
    pub kind: String,
    #[serde(default = "one")]
    pub weight: f64,
    #[serde(default)]
    pub param: Option<String>,
}
fn one() -> f64 {
    1.0
}

/// Fuzzy candidate policy (review only). Candidates are scored over the whole blocking
/// block of a record (other sources only), then the best `maxCandidates` above `threshold`
/// are kept: the cap never decides which candidates are scored. A block larger than
/// `maxBlockSize` is not scored at all (the record stays unmatched with an explicit limit
/// entry), and without blocking keys there is no block (fuzzy is refused at rule validation
/// and does nothing at run time): no global all-pairs comparison (SF-NFR-02).
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct FuzzyCfg {
    #[serde(default)]
    pub enabled: bool,
    #[serde(default, rename = "blockingKeys")]
    pub blocking_keys: Vec<String>,
    #[serde(default)]
    pub features: Vec<FuzzyFeature>,
    #[serde(default = "thr")]
    pub threshold: f64,
    #[serde(default = "mar")]
    pub margin: f64,
    #[serde(default = "cap", rename = "maxCandidates")]
    pub max_candidates: usize,
    #[serde(default = "block_cap", rename = "maxBlockSize")]
    pub max_block_size: usize,
}
fn thr() -> f64 {
    0.9
}
fn mar() -> f64 {
    0.05
}
fn cap() -> usize {
    50
}
fn block_cap() -> usize {
    1000
}

/// Supported fuzzy feature kinds.
pub const FUZZY_FEATURE_KINDS: &[&str] = &["jaro_winkler", "exact", "decimal_close", "date_within_days"];

impl FuzzyCfg {
    /// Configuration errors (empty when usable). Checked by rule validation.
    pub fn problems(&self) -> Vec<String> {
        let mut out = Vec::new();
        if !self.enabled {
            return out;
        }
        if self.blocking_keys.is_empty() {
            out.push("fuzzy matching needs at least one blocking key (no global all-pairs comparison)".into());
        }
        if self.features.is_empty() {
            out.push("fuzzy matching needs at least one feature".into());
        }
        for f in &self.features {
            if !FUZZY_FEATURE_KINDS.contains(&f.kind.as_str()) {
                out.push(format!("fuzzy feature {}: unknown kind '{}'", f.field, f.kind));
            }
            if f.kind == "jaro_winkler" && f.param.as_deref().is_some_and(|p| p != "raw") {
                out.push(format!("fuzzy feature {}: jaro_winkler takes no parameter except 'raw'", f.field));
            }
            if !(f.weight.is_finite() && f.weight > 0.0) {
                out.push(format!("fuzzy feature {}: weight must be positive", f.field));
            }
        }
        if !(0.0..=1.0).contains(&self.threshold) || !(0.0..=1.0).contains(&self.margin) {
            out.push("fuzzy threshold and margin must be within 0..=1".into());
        }
        if self.max_candidates == 0 || self.max_candidates > 1000 {
            out.push("fuzzy maxCandidates must be within 1..=1000".into());
        }
        if self.max_block_size == 0 || self.max_block_size > 100_000 {
            out.push("fuzzy maxBlockSize must be within 1..=100000".into());
        }
        out
    }
}

/// A record whose fuzzy candidates were limited: `candidate_cap` (more candidates above the
/// threshold than `maxCandidates`; the best ones were kept), `block_cap` (block larger than
/// `maxBlockSize`; nothing scored) or `no_blocking_keys` (fuzzy enabled without blocking
/// keys; nothing scored).
#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct FuzzyLimit {
    pub record_ref: String,
    pub kind: String,
    /// Records of other sources in the record's block (all scored, except for `block_cap`).
    pub pool: usize,
    /// Candidates kept for review.
    pub kept: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MatchInput {
    pub entity_type: EntityTypeCfg,
    pub records: Vec<MatchRecord>,
    #[serde(default)]
    pub crosswalk: Vec<CrosswalkEntry>,
    #[serde(default)]
    pub fuzzy: Option<FuzzyCfg>,
    /// Evaluation instant for crosswalk validity (RFC 3339). Explicit for determinism.
    #[serde(default)]
    pub as_of: Option<String>,
    /// Config of `entity_type.parent`'s entity type, so a child's parent ref is resolved with the
    /// parent's own per-source key mapping, normalisation and crosswalk (not raw child values).
    #[serde(default)]
    pub parent_entity_type: Option<EntityTypeCfg>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
pub struct Candidate {
    pub record_ref: String,
    pub logical_id: String,
    pub score: f64,
    pub components: BTreeMap<String, f64>,
}

#[derive(Debug, Clone, PartialEq, Serialize, Deserialize)]
#[serde(tag = "status", rename_all = "snake_case")]
pub enum Assignment {
    Matched { logical_id: String, method: String },
    Ambiguous { reason: String, candidates: Vec<String> },
    Unmatched { reason: String },
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Conflict {
    pub kind: String,
    pub logical_id: String,
    pub records: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct MatchStats {
    pub records: usize,
    pub matched: usize,
    pub ambiguous: usize,
    pub unmatched: usize,
    pub fuzzy_candidates: usize,
    pub fuzzy_limit_hits: usize,
    /// Logical ids reported as `confusable_key` or `canonically_equivalent_key` conflicts.
    #[serde(default)]
    pub confusable: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct MatchOutput {
    pub assignments: BTreeMap<String, Assignment>,
    /// logical id → source → record refs
    pub entities: BTreeMap<String, BTreeMap<String, Vec<String>>>,
    pub parents: BTreeMap<String, String>,
    pub conflicts: Vec<Conflict>,
    pub review_queue: Vec<Candidate>,
    pub stats: MatchStats,
    /// Records whose fuzzy candidates were limited, by record ref.
    #[serde(default)]
    pub fuzzy_limits: Vec<FuzzyLimit>,
    pub digest: String,
}

fn norm_key(v: &Value, how: Option<&str>) -> Option<String> {
    if v.is_missing() {
        return None;
    }
    // A numeric key part is its number: a unit declared on one source's key column must not
    // split the logical id.
    let s = match v {
        // By value, not spelling: 7 and 7.00 are one number (trailing zeros dropped).
        Value::Dec { v, .. } => v.normalize().to_string(),
        _ => v.to_string(),
    };
    Some(match how {
        Some("trim") => s.trim().to_string(),
        Some("upper") => s.trim().to_uppercase(),
        Some("lower") => s.trim().to_lowercase(),
        // Unicode canonical composition (NFC): canonically equivalent spellings of one key
        // (precomposed or combining characters) become one string.
        Some("nfc") => s.nfc().collect(),
        _ => s,
    })
}

/// Logical ids assigned by key whose key parts look alike: canonically equivalent (NFC) or
/// confusable (UTS #39 skeleton), with at least one non-ASCII part among them. Pure ASCII
/// look-alikes (O and 0, l and 1) are ordinary distinct identifiers and are not reported.
/// Returns (kind, logical ids) per group: `canonically_equivalent_key` when every member has
/// the same NFC form, else `confusable_key`. Nothing is computed when every key is ASCII.
fn lookalike_keys(keys: &BTreeMap<String, Vec<String>>) -> Vec<(&'static str, BTreeSet<String>)> {
    if keys.values().flatten().all(|p| p.is_ascii()) {
        return vec![];
    }
    let skeleton = |parts: &[String]| parts.iter().map(|p| unicode_security::skeleton(p).collect::<String>()).collect::<Vec<_>>().join(KEY_SEP);
    let mut groups: BTreeMap<String, BTreeSet<&String>> = BTreeMap::new();
    for (lid, parts) in keys {
        groups.entry(skeleton(parts)).or_default().insert(lid);
    }
    let nfc = |parts: &[String]| parts.iter().map(|p| p.nfc().collect::<String>()).collect::<Vec<_>>();
    groups
        .into_values()
        .filter(|lids| lids.len() > 1 && lids.iter().any(|l| keys[*l].iter().any(|p| !p.is_ascii())))
        .map(|lids| {
            let forms: BTreeSet<Vec<String>> = lids.iter().map(|l| nfc(&keys[*l])).collect();
            (if forms.len() == 1 { "canonically_equivalent_key" } else { "confusable_key" }, lids.into_iter().cloned().collect())
        })
        .collect()
}

/// Logical id `<entity type>:<part>|<part>...`. Each part escapes `\` and `|` with a
/// backslash, so distinct key tuples never serialise to the same id (ids whose parts contain
/// neither character keep their established form).
pub fn logical_id_for(entity_type: &str, parts: &[String]) -> String {
    let esc: Vec<String> = parts.iter().map(|p| p.replace('\\', "\\\\").replace('|', "\\|")).collect();
    format!("{}:{}", entity_type, esc.join("|"))
}

/// Separator of source key parts (matches `sf_canonical::KEY_SEP`).
const KEY_SEP: &str = "\u{1f}";

/// Approved crosswalk entries valid at `as_of` that map to the given entity type: the logical
/// id must be `<entity type>:...`. An entry for another entity type of the same source never
/// attaches a record of this one.
fn crosswalk_index<'a>(entries: &'a [CrosswalkEntry], entity_type: &str, as_of: Option<&str>) -> BTreeMap<(&'a str, &'a str), BTreeSet<&'a str>> {
    let prefix = format!("{entity_type}:");
    let mut xw: BTreeMap<(&str, &str), BTreeSet<&str>> = BTreeMap::new();
    for e in entries.iter().filter(|e| crosswalk_valid(e, as_of) && e.logical_id.starts_with(&prefix)) {
        xw.entry((e.source.as_str(), e.external_id.as_str())).or_default().insert(e.logical_id.as_str());
    }
    xw
}

fn crosswalk_valid(e: &CrosswalkEntry, as_of: Option<&str>) -> bool {
    if e.status != "approved" {
        return false;
    }
    // Instants, not strings: offsets and date-only bounds compare correctly. An entry whose
    // bound cannot be parsed is never applied (fail closed: the record stays unmatched).
    let bound = |b: &Option<String>| b.as_deref().map(sf_canonical::parse_instant);
    let (from, to) = (bound(&e.valid_from), bound(&e.valid_to));
    if matches!(from, Some(None)) || matches!(to, Some(None)) {
        return false;
    }
    let Some(t) = as_of.and_then(sf_canonical::parse_instant) else { return e.valid_to.is_none() };
    let after_start = from.flatten().is_none_or(|f| f <= t);
    let before_end = to.flatten().is_none_or(|to| t < to);
    after_start && before_end
}

/// What a match run returns besides the assignments.
#[derive(Debug, Clone)]
pub struct RunOptions {
    /// Fill `MatchOutput::entities` (records per logical id and source). A caller that reads
    /// only the assignments leaves it out: one entry per logical id of the run.
    pub entities: bool,
}

impl Default for RunOptions {
    fn default() -> Self {
        RunOptions { entities: true }
    }
}

pub fn run(input: &MatchInput) -> MatchOutput {
    run_with(input, &RunOptions::default())
}

/// Key parts of the record's logical id when it is assigned by key.
fn key_parts_of(et: &EntityTypeCfg, map: &SourceMapping, r: &MatchRecord) -> Option<Vec<String>> {
    let keys = if map.key.is_empty() { &et.key } else { &map.key };
    keys.iter().map(|k| r.fields.get(k).and_then(|v| norm_key(v, map.normalize.get(k).map(String::as_str)))).collect()
}

pub fn run_with(input: &MatchInput, opts: &RunOptions) -> MatchOutput {
    let et = &input.entity_type;
    let mut assignments: BTreeMap<String, Assignment> = BTreeMap::new();
    let mut stats = MatchStats { records: input.records.len(), ..Default::default() };
    // Whether any key part is not ASCII: only then can two keys look alike (see below).
    let mut non_ascii = false;

    // Approved crosswalk index for this entity type: (source, external id) → logical ids.
    let xw = crosswalk_index(&input.crosswalk, &et.name, input.as_of.as_deref());
    let parent_et = input.parent_entity_type.as_ref().filter(|p| et.parent.as_ref().is_some_and(|r| r.entity_type == p.name));
    let parent_xw = parent_et.map(|p| crosswalk_index(&input.crosswalk, &p.name, input.as_of.as_deref())).unwrap_or_default();

    for r in &input.records {
        let Some(map) = et.sources.get(&r.source) else {
            assignments.insert(r.record_ref.clone(), Assignment::Unmatched { reason: "source_not_mapped".into() });
            continue;
        };
        let a = if map.use_crosswalk {
            match xw.get(&(r.source.as_str(), r.external_id.as_str())) {
                Some(ids) if ids.len() == 1 => Assignment::Matched { logical_id: ids.iter().next().unwrap().to_string(), method: "crosswalk".into() },
                Some(ids) => Assignment::Ambiguous { reason: "crosswalk_conflict".into(), candidates: ids.iter().map(|s| s.to_string()).collect() },
                None => Assignment::Unmatched { reason: "no_approved_crosswalk".into() },
            }
        } else {
            match key_parts_of(et, map, r) {
                Some(p) => {
                    let lid = logical_id_for(&et.name, &p);
                    let method = if p.len() > 1 { "composite" } else { "exact" };
                    non_ascii |= p.iter().any(|s| !s.is_ascii());
                    Assignment::Matched { logical_id: lid, method: method.into() }
                }
                None => Assignment::Unmatched { reason: "missing_key".into() },
            }
        };
        assignments.insert(r.record_ref.clone(), a);
    }

    // Key parts of each logical id assigned by key (not by crosswalk), first record first.
    // Only needed when some part is not ASCII (look-alike keys below).
    let mut key_parts: BTreeMap<String, Vec<String>> = BTreeMap::new();
    if non_ascii {
        for r in &input.records {
            if let Some(map) = et.sources.get(&r.source).filter(|m| !m.use_crosswalk)
                && let Some(p) = key_parts_of(et, map, r)
            {
                key_parts.entry(logical_id_for(&et.name, &p)).or_insert(p);
            }
        }
    }

    // Collision detection: distinct external ids from the same source on one logical id.
    // Sorted by (logical id, source, external id, record ref): the groups and their members
    // in the order of a map of sets, without one set per record.
    let by_ref: BTreeMap<&str, &MatchRecord> = input.records.iter().map(|r| (r.record_ref.as_str(), r)).collect();
    let mut matched: Vec<(&str, &str, &str, &str)> = assignments
        .iter()
        .filter_map(|(rref, a)| match a {
            Assignment::Matched { logical_id, .. } => {
                let r = by_ref[rref.as_str()];
                Some((logical_id.as_str(), r.source.as_str(), r.external_id.as_str(), rref.as_str()))
            }
            _ => None,
        })
        .collect();
    matched.sort_unstable();
    let mut conflicts = Vec::new();
    for group in matched.chunk_by(|a, b| (a.0, a.1) == (b.0, b.1)) {
        if group.iter().any(|m| m.2 != group[0].2) {
            conflicts.push(Conflict { kind: "key_collision".into(), logical_id: group[0].0.to_string(), records: group.iter().map(|m| m.3.to_string()).collect() });
        }
    }
    drop(matched);
    for c in &conflicts {
        for rr in &c.records {
            assignments.insert(rr.clone(), Assignment::Ambiguous { reason: "key_collision".into(), candidates: vec![c.logical_id.clone()] });
        }
    }

    // Look-alike keys (SF-FR-11, §8.2): two logical ids whose keys are canonically equivalent
    // or confusable may be one entity spelled two ways. They are not merged (normalisation
    // applies only when approved) and not left as two proven-distinct entities either: each
    // is reported, and reconciliation treats its identity as ambiguous.
    for (kind, lids) in lookalike_keys(&key_parts) {
        for lid in &lids {
            let records: Vec<String> = assignments.iter().filter(|(_, a)| matches!(a, Assignment::Matched { logical_id, .. } if logical_id == lid)).map(|(r, _)| r.clone()).collect();
            if records.is_empty() {
                continue;
            }
            stats.confusable += 1;
            conflicts.push(Conflict { kind: kind.into(), logical_id: lid.clone(), records });
        }
    }

    // Bounded fuzzy candidates for unmatched records (review only).
    let mut review_queue = Vec::new();
    let mut fuzzy_limits = Vec::new();
    if input.fuzzy.as_ref().is_some_and(|f| f.enabled && f.blocking_keys.is_empty()) {
        // Fail closed: no blocking key means no block, never one global block.
        for (rref, _) in assignments.iter().filter(|(_, a)| matches!(a, Assignment::Unmatched { .. })) {
            stats.fuzzy_limit_hits += 1;
            fuzzy_limits.push(FuzzyLimit { record_ref: rref.clone(), kind: "no_blocking_keys".into(), pool: 0, kept: 0 });
        }
    }
    if let Some(fz) = input.fuzzy.as_ref().filter(|f| f.enabled && !f.blocking_keys.is_empty()) {
        let mut targets: BTreeMap<String, &MatchRecord> = BTreeMap::new();
        for (rref, a) in &assignments {
            if let Assignment::Matched { logical_id, .. } = a {
                targets.entry(logical_id.clone()).or_insert(by_ref[rref.as_str()]);
            }
        }
        let block_of = |r: &MatchRecord| -> Option<Vec<String>> { fz.blocking_keys.iter().map(|k| r.fields.get(k).and_then(|v| norm_key(v, Some("lower")))).collect() };
        let mut blocks: BTreeMap<Vec<String>, Vec<(&String, &MatchRecord)>> = BTreeMap::new();
        for (lid, r) in &targets {
            if let Some(b) = block_of(r) {
                blocks.entry(b).or_default().push((lid, r));
            }
        }
        // Record-ref order (not input order), so the review queue and the digest do not
        // depend on how the records were delivered.
        let mut unmatched: Vec<&MatchRecord> = input.records.iter().filter(|r| matches!(assignments.get(&r.record_ref), Some(Assignment::Unmatched { .. }))).collect();
        unmatched.sort_by(|a, b| a.record_ref.cmp(&b.record_ref));
        unmatched.dedup_by(|a, b| a.record_ref == b.record_ref);
        // Per unmatched record: the block's targets from other sources, all scored (up to the
        // block cap), ranked by score then logical id, then the best `max_candidates` above
        // the threshold kept. The margin test uses the full ranking.
        enum Scored {
            Candidates { above: Vec<Candidate>, pool: usize },
            BlockOverCap { pool: usize },
        }
        let scored: Vec<(String, Scored)> = unmatched
            .par_iter()
            .map(|r| {
                let Some(b) = block_of(r) else { return (r.record_ref.clone(), Scored::Candidates { above: vec![], pool: 0 }) };
                let pool: Vec<&(&String, &MatchRecord)> = blocks.get(&b).map(Vec::as_slice).unwrap_or(&[]).iter().filter(|(_, t)| t.source != r.source).collect();
                if pool.len() > fz.max_block_size {
                    return (r.record_ref.clone(), Scored::BlockOverCap { pool: pool.len() });
                }
                let mut above: Vec<Candidate> = pool.iter().map(|(lid, t)| score(r, t, lid, fz)).filter(|c| c.score >= fz.threshold).collect();
                above.sort_by(|a, b| b.score.total_cmp(&a.score).then_with(|| a.logical_id.cmp(&b.logical_id)));
                (r.record_ref.clone(), Scored::Candidates { above, pool: pool.len() })
            })
            .collect();
        for (rref, sc) in scored {
            let (all_above, pool) = match sc {
                Scored::BlockOverCap { pool } => {
                    stats.fuzzy_limit_hits += 1;
                    fuzzy_limits.push(FuzzyLimit { record_ref: rref.clone(), kind: "block_cap".into(), pool, kept: 0 });
                    assignments.insert(rref.clone(), Assignment::Unmatched { reason: "fuzzy_block_over_limit".into() });
                    continue;
                }
                Scored::Candidates { above, pool } => (above, pool),
            };
            if all_above.is_empty() {
                continue;
            }
            // Margin over the full ranking: a runner-up beyond the cap still counts.
            let clear_winner = all_above.len() == 1 || all_above[0].score - all_above[1].score >= fz.margin;
            if all_above.len() > fz.max_candidates {
                stats.fuzzy_limit_hits += 1;
                fuzzy_limits.push(FuzzyLimit { record_ref: rref.clone(), kind: "candidate_cap".into(), pool, kept: fz.max_candidates });
            }
            let above: Vec<&Candidate> = all_above.iter().take(fz.max_candidates).collect();
            let reason = if !clear_winner {
                "fuzzy_margin_insufficient"
            } else if et.regulated {
                "fuzzy_regulated_requires_review"
            } else {
                "fuzzy_requires_review"
            };
            stats.fuzzy_candidates += above.len();
            assignments.insert(rref.clone(), Assignment::Ambiguous { reason: reason.into(), candidates: above.iter().map(|c| c.logical_id.clone()).collect() });
            review_queue.extend(above.into_iter().cloned());
        }
    }

    // Entities and parents.
    let mut entities: BTreeMap<String, BTreeMap<String, Vec<String>>> = BTreeMap::new();
    let mut parents = BTreeMap::new();
    let mut unresolved_parents: Vec<(String, String)> = Vec::new();
    for (rref, a) in &assignments {
        match a {
            Assignment::Matched { logical_id, .. } => {
                let r = by_ref[rref.as_str()];
                if opts.entities {
                    entities.entry(logical_id.clone()).or_default().entry(r.source.clone()).or_default().push(rref.clone());
                }
                if let Some(p) = &et.parent {
                    match parent_ref(p, r, parent_et, &parent_xw) {
                        Ok(Some(pid)) => {
                            parents.insert(logical_id.clone(), pid);
                        }
                        Ok(None) => {}
                        Err(()) => unresolved_parents.push((logical_id.clone(), rref.clone())),
                    }
                }
                stats.matched += 1;
            }
            Assignment::Ambiguous { .. } => stats.ambiguous += 1,
            Assignment::Unmatched { .. } => stats.unmatched += 1,
        }
    }
    // A child whose parent ref cannot be resolved is reported, never attached to a guessed parent.
    let mut unresolved: BTreeMap<String, Vec<String>> = BTreeMap::new();
    for (lid, rref) in unresolved_parents {
        if !parents.contains_key(&lid) {
            unresolved.entry(lid).or_default().push(rref);
        }
    }
    for (lid, records) in unresolved {
        conflicts.push(Conflict { kind: "unresolved_parent".into(), logical_id: lid, records });
    }
    let digest = match_digest(&assignments, &conflicts, &review_queue, &fuzzy_limits);
    MatchOutput { assignments, entities, parents, conflicts, review_queue, stats, fuzzy_limits, digest }
}

/// `sha256_ref(&(assignments, conflicts, review_queue, fuzzy_limits))`, streamed: one
/// assignment per record of the run, so the whole document is never built in memory
/// (SF-NFR-01).
fn match_digest(assignments: &BTreeMap<String, Assignment>, conflicts: &[Conflict], review_queue: &[Candidate], fuzzy_limits: &[FuzzyLimit]) -> String {
    let mut h = sf_canonical::CanonicalHasher::new();
    h.raw("[{");
    for (i, (rref, a)) in assignments.iter().enumerate() {
        if i > 0 {
            h.raw(",");
        }
        h.key(rref);
        h.value(a);
    }
    h.raw("},");
    h.value(conflicts);
    h.raw(",");
    h.value(review_queue);
    h.raw(",");
    h.value(fuzzy_limits);
    h.raw("]");
    h.finish()
}

/// Parent logical id of a child record. With the parent's config, the ref uses the parent's
/// key mapping for the child's source: its approved crosswalk when that source uses one,
/// otherwise its key normalisation. `Ok(None)`: the child lacks the parent key fields.
/// `Err(())`: the parent key cannot be resolved (no single approved crosswalk entry, or no
/// parent binding for the child's source while the parent's key is normalised or
/// crosswalked elsewhere, so the raw values may not be its key).
fn parent_ref(p: &ParentRef, r: &MatchRecord, parent_et: Option<&EntityTypeCfg>, parent_xw: &BTreeMap<(&str, &str), BTreeSet<&str>>) -> Result<Option<String>, ()> {
    let vals: Option<Vec<&Value>> = p.key.iter().map(|k| r.fields.get(k).filter(|v| !v.is_missing())).collect();
    let Some(vals) = vals else { return Ok(None) };
    let pmap = parent_et.and_then(|pe| pe.sources.get(&r.source).map(|m| (pe, m)));
    if let Some(pe) = parent_et
        && pmap.is_none()
        && pe.sources.values().any(|m| m.use_crosswalk || m.normalize.values().any(|h| !h.is_empty() && h != "none"))
    {
        return Err(());
    }
    let crosswalked = pmap.is_some_and(|(_, m)| m.use_crosswalk);
    let parts: Option<Vec<String>> = vals
        .iter()
        .enumerate()
        .map(|(i, v)| {
            let how = pmap.and_then(|(pe, m)| {
                let pkeys = if m.key.is_empty() { &pe.key } else { &m.key };
                pkeys.get(i).and_then(|pk| m.normalize.get(pk)).map(String::as_str)
            });
            norm_key(v, if crosswalked { None } else { how })
        })
        .collect();
    let Some(parts) = parts else { return Ok(None) };
    if !crosswalked {
        return Ok(Some(logical_id_for(&p.entity_type, &parts)));
    }
    // Crosswalk external ids carry the source's spelling of the key. A numeric part is
    // compared by its number (the child's value has lost its spelling: '007' is 7), and every
    // numerically equal entry counts, so two spellings mapped to different parents stay unresolved.
    let ids: BTreeSet<&str> = if vals.iter().any(|v| matches!(v, Value::Dec { .. })) {
        parent_xw.iter().filter(|((src, ext), _)| *src == r.source && ext_matches(ext, &vals, &parts)).flat_map(|(_, ids)| ids.iter().copied()).collect()
    } else {
        parent_xw.get(&(r.source.as_str(), parts.join(KEY_SEP).as_str())).cloned().unwrap_or_default()
    };
    match ids.len() {
        1 => Ok(ids.into_iter().next().map(str::to_string)),
        _ => Err(()),
    }
}

/// A crosswalk external id names the key values: numeric parts by number (a trailing unit in
/// the spelling is ignored), other parts by their text.
fn ext_matches(ext: &str, vals: &[&Value], parts: &[String]) -> bool {
    let ext_parts: Vec<&str> = ext.split(KEY_SEP).collect();
    ext_parts.len() == vals.len()
        && ext_parts.iter().zip(vals.iter().zip(parts)).all(|(e, (v, p))| match v {
            Value::Dec { v: d, .. } => e.split_whitespace().next().and_then(|n| rust_decimal::Decimal::from_str_exact(n).ok()).is_some_and(|n| n == *d),
            _ => e == p,
        })
}

/// Legal-form spellings (lower case, dots removed) and their canonical form. A legal form is
/// a separate attribute of an organisation name: two companies whose trading names agree but
/// whose legal forms differ are distinct legal entities (sister companies), not a typo.
const LEGAL_FORMS: &[(&str, &str)] = &[
    ("llc", "LLC"),
    ("ltd", "LTD"),
    ("limited", "LTD"),
    ("plc", "PLC"),
    ("inc", "INC"),
    ("incorporated", "INC"),
    ("corp", "CORP"),
    ("corporation", "CORP"),
    ("gmbh", "GMBH"),
    ("ag", "AG"),
    ("kg", "KG"),
    ("sa", "SA"),
    ("sarl", "SARL"),
    ("srl", "SRL"),
    ("spa", "SPA"),
    ("bv", "BV"),
    ("nv", "NV"),
    ("oy", "OY"),
    ("ooo", "OOO"),
    ("ao", "AO"),
    ("pao", "PAO"),
];

/// Factor applied to the trading-name similarity when both names carry a legal form and the
/// canonical forms differ. With it a sister company can never reach the usual review
/// thresholds on the name alone (it scores at most half of an identical name).
pub const LEGAL_FORM_MISMATCH_FACTOR: f64 = 0.5;

/// An organisation name split into its normalised trading name and canonical legal form.
#[derive(Debug, Clone, PartialEq)]
pub struct OrgName {
    /// Lower case, dots removed, other punctuation as spaces, whitespace collapsed; without
    /// the trailing legal form.
    pub base: String,
    /// Canonical legal form of the last token, if it is one and a trading name precedes it.
    pub form: Option<&'static str>,
}

impl OrgName {
    pub fn parse(s: &str) -> OrgName {
        let cleaned: String = s.to_lowercase().chars().filter(|c| *c != '.').map(|c| if c.is_alphanumeric() { c } else { ' ' }).collect();
        let tokens: Vec<&str> = cleaned.split_whitespace().collect();
        if let Some((last, head)) = tokens.split_last().filter(|(_, head)| !head.is_empty())
            && let Some((_, canon)) = LEGAL_FORMS.iter().find(|(spelling, _)| spelling == last)
        {
            return OrgName { base: head.join(" "), form: Some(canon) };
        }
        OrgName { base: tokens.join(" "), form: None }
    }
}

/// Legal-form-aware name similarity (the default `jaro_winkler` feature): Jaro-Winkler over
/// the normalised trading names; a missing legal form on either side is unknown (no
/// penalty); two different canonical legal forms scale the similarity by
/// [`LEGAL_FORM_MISMATCH_FACTOR`]. Symmetric and deterministic.
pub fn name_similarity(a: &str, b: &str) -> f64 {
    let (x, y) = (OrgName::parse(a), OrgName::parse(b));
    let s = strsim::jaro_winkler(&x.base, &y.base);
    match (x.form, y.form) {
        (Some(p), Some(q)) if p != q => s * LEGAL_FORM_MISMATCH_FACTOR,
        _ => s,
    }
}

fn score(r: &MatchRecord, t: &MatchRecord, lid: &str, fz: &FuzzyCfg) -> Candidate {
    let mut comps = BTreeMap::new();
    let mut total = 0.0;
    let mut wsum = 0.0;
    for f in &fz.features {
        let a = r.fields.get(&f.field).unwrap_or(&Value::Absent);
        let b = t.fields.get(&f.field).unwrap_or(&Value::Absent);
        let s = feature(a, b, &f.kind, f.param.as_deref());
        comps.insert(f.field.clone(), s);
        total += s * f.weight;
        wsum += f.weight;
    }
    let score = if wsum > 0.0 { (total / wsum * 1e6).round() / 1e6 } else { 0.0 };
    Candidate { record_ref: r.record_ref.clone(), logical_id: lid.to_string(), score, components: comps }
}

fn feature(a: &Value, b: &Value, kind: &str, param: Option<&str>) -> f64 {
    if a.is_missing() || b.is_missing() {
        return 0.0;
    }
    match kind {
        "exact" => (a == b) as u8 as f64,
        "jaro_winkler" if param == Some("raw") => strsim::jaro_winkler(&a.to_string().to_lowercase(), &b.to_string().to_lowercase()),
        "jaro_winkler" => name_similarity(&a.to_string(), &b.to_string()),
        "decimal_close" => match (a.as_decimal(), b.as_decimal()) {
            (Some((x, ux)), Some((y, uy))) if ux == uy => {
                let tol = param.and_then(sf_canonical::parse_decimal_exact).unwrap_or_default();
                // Overflow of the difference: the values are far apart, never a panic.
                x.checked_sub(y).is_some_and(|d| d.abs() <= tol) as u8 as f64
            }
            _ => 0.0,
        },
        "date_within_days" => {
            let days: i64 = param.and_then(|p| p.parse().ok()).unwrap_or(0);
            let parse = |v: &Value| match v {
                Value::Time { v } => Some(v.date_naive()),
                Value::Str { v } => chrono::NaiveDate::parse_from_str(v, "%Y-%m-%d").ok(),
                _ => None,
            };
            match (parse(a), parse(b)) {
                (Some(x), Some(y)) => ((x - y).num_days().abs() <= days) as u8 as f64,
                _ => 0.0,
            }
        }
        _ => 0.0,
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn rec(r: &str, src: &str, ext: &str, fields: &[(&str, Value)]) -> MatchRecord {
        MatchRecord { record_ref: r.into(), source: src.into(), external_id: ext.into(), fields: fields.iter().map(|(k, v)| (k.to_string(), v.clone())).collect() }
    }

    fn et(sources: &[(&str, SourceMapping)]) -> EntityTypeCfg {
        EntityTypeCfg { name: "order".into(), key: vec!["order_no".into()], regulated: false, parent: None, sources: sources.iter().map(|(s, m)| (s.to_string(), m.clone())).collect() }
    }

    fn two_sources(a: &str, b: &str, m: SourceMapping) -> MatchOutput {
        run(&MatchInput {
            entity_type: et(&[("erp", m.clone()), ("wms", m)]),
            records: vec![rec("e1", "erp", a, &[("order_no", Value::id(a))]), rec("w1", "wms", b, &[("order_no", Value::id(b))])],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        })
    }

    /// Keys that differ only by a confusable character of another script stay two
    /// entities but are reported as a `confusable_key` conflict naming both.
    #[test]
    fn confusable_keys_are_reported() {
        let out = two_sources("KND-4410", "\u{41a}ND-4410", SourceMapping::default());
        assert_eq!(out.entities.len(), 2);
        let c: Vec<&Conflict> = out.conflicts.iter().filter(|c| c.kind == "confusable_key").collect();
        assert_eq!(c.len(), 2, "{:?}", out.conflicts);
        assert_eq!(c.iter().map(|c| c.logical_id.as_str()).collect::<BTreeSet<_>>(), BTreeSet::from(["order:KND-4410", "order:\u{41a}ND-4410"]));
        assert_eq!(out.stats.confusable, 2);
    }

    /// SF-FR-11 / SF-FR-12: a numeric key part is its number. "7" declared as an integer in one
    /// source and "7.00" declared as a decimal in another are one logical entity, not two
    /// entities that each look missing from the other source.
    #[test]
    fn numeric_key_parts_ignore_trailing_zeros() {
        let d = |s: &str| Value::dec(rust_decimal::Decimal::from_str_exact(s).unwrap(), None);
        let out = run(&MatchInput {
            entity_type: et(&[("erp", SourceMapping::default()), ("wms", SourceMapping::default())]),
            records: vec![rec("e1", "erp", "7", &[("order_no", d("7"))]), rec("w1", "wms", "7.00", &[("order_no", d("7.00"))]), rec("w2", "wms", "70", &[("order_no", d("70"))])],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        });
        assert_eq!(out.entities.len(), 2, "{:?}", out.entities);
        let seven = &out.entities["order:7"];
        assert_eq!(seven.get("erp").map(Vec::len), Some(1), "{seven:?}");
        assert_eq!(seven.get("wms").map(Vec::len), Some(1), "{seven:?}");
        assert!(out.entities.contains_key("order:70"), "{:?}", out.entities);
    }

    /// Canonically equivalent keys (NFC and NFD) are reported as `canonically_equivalent_key`.
    #[test]
    fn canonically_equivalent_keys_are_reported() {
        let out = two_sources("CAF\u{c9}-12", "CAFE\u{301}-12", SourceMapping::default());
        assert!(out.conflicts.iter().all(|c| c.kind == "canonically_equivalent_key") && out.conflicts.len() == 2, "{:?}", out.conflicts);
    }

    /// The approved `nfc` normalisation merges canonically equivalent keys into one entity.
    #[test]
    fn nfc_normalisation_merges_equivalent_keys() {
        let m = SourceMapping { normalize: [("order_no".to_string(), "nfc".to_string())].into(), ..Default::default() };
        let out = two_sources("CAF\u{c9}-12", "CAFE\u{301}-12", m);
        assert_eq!(out.entities.len(), 1, "{:?}", out.entities);
        assert!(out.conflicts.is_empty());
    }

    /// ASCII-only look-alikes (O/0, l/1) are ordinary distinct identifiers, and keys that are
    /// identical in a non-Latin script are one entity: neither is reported.
    #[test]
    fn ascii_lookalikes_and_identical_non_latin_keys_are_not_reported() {
        assert!(two_sources("A-10", "A-1O", SourceMapping::default()).conflicts.is_empty());
        assert!(two_sources("l-1", "1-l", SourceMapping::default()).conflicts.is_empty());
        let out = two_sources("\u{417}\u{410}\u{41a}-7", "\u{417}\u{410}\u{41a}-7", SourceMapping::default());
        assert!(out.conflicts.is_empty() && out.entities.len() == 1);
    }

    #[test]
    fn composite_key_matches_across_sources() {
        let cfg = EntityTypeCfg { key: vec!["order_no".into(), "line".into()], ..et(&[("erp", SourceMapping::default()), ("wms", SourceMapping::default())]) };
        let out = run(&MatchInput {
            entity_type: cfg,
            records: vec![rec("e1", "erp", "1|1", &[("order_no", Value::id("1")), ("line", Value::id("1"))]), rec("w1", "wms", "1|1", &[("order_no", Value::id("1")), ("line", Value::id("1"))])],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        });
        assert_eq!(out.entities.len(), 1);
        assert_eq!(out.entities["order:1|1"].len(), 2);
        assert!(matches!(&out.assignments["e1"], Assignment::Matched { method, .. } if method == "composite"));
    }

    #[test]
    fn leading_zero_ids_are_distinct_entities() {
        let out = run(&MatchInput {
            entity_type: et(&[("erp", SourceMapping::default()), ("wms", SourceMapping::default())]),
            records: vec![rec("e1", "erp", "0042", &[("order_no", Value::id("0042"))]), rec("w1", "wms", "42", &[("order_no", Value::id("42"))])],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        });
        assert_eq!(out.entities.len(), 2);
    }

    #[test]
    fn normalisation_collision_is_ambiguous_not_merged() {
        let m = SourceMapping { normalize: [("order_no".to_string(), "upper".to_string())].into(), ..Default::default() };
        let out = run(&MatchInput {
            entity_type: et(&[("erp", m)]),
            records: vec![rec("a", "erp", "ab", &[("order_no", Value::id("ab"))]), rec("b", "erp", "AB", &[("order_no", Value::id("AB"))])],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        });
        assert!(matches!(&out.assignments["a"], Assignment::Ambiguous { reason, .. } if reason == "key_collision"));
        assert_eq!(out.conflicts.len(), 1);
        assert!(out.entities.is_empty());
    }

    #[test]
    fn crosswalk_versions_and_conflicts() {
        let m = SourceMapping { use_crosswalk: true, ..Default::default() };
        let xw = |ext: &str, lid: &str, status: &str, from: Option<&str>, to: Option<&str>| CrosswalkEntry {
            source: "1c".into(),
            namespace: "doc".into(),
            external_id: ext.into(),
            logical_id: lid.into(),
            status: status.into(),
            valid_from: from.map(Into::into),
            valid_to: to.map(Into::into),
        };
        let input = MatchInput {
            entity_type: et(&[("1c", m)]),
            records: vec![rec("r1", "1c", "ZK-1", &[]), rec("r2", "1c", "ZK-2", &[]), rec("r3", "1c", "ZK-3", &[])],
            crosswalk: vec![
                xw("ZK-1", "order:1", "approved", Some("2026-01-01"), Some("2026-06-01")),
                xw("ZK-1", "order:9", "approved", Some("2026-06-01"), None),
                xw("ZK-2", "order:2", "approved", None, None),
                xw("ZK-2", "order:3", "approved", None, None),
                xw("ZK-3", "order:4", "proposed", None, None),
            ],
            fuzzy: None,
            as_of: Some("2026-03-01".into()),
            parent_entity_type: None,
        };
        let out = run(&input);
        assert_eq!(out.assignments["r1"], Assignment::Matched { logical_id: "order:1".into(), method: "crosswalk".into() });
        assert!(matches!(&out.assignments["r2"], Assignment::Ambiguous { reason, .. } if reason == "crosswalk_conflict"));
        assert!(matches!(&out.assignments["r3"], Assignment::Unmatched { .. }));
        let later = run(&MatchInput { as_of: Some("2026-07-01".into()), ..input.clone() });
        assert_eq!(later.assignments["r1"], Assignment::Matched { logical_id: "order:9".into(), method: "crosswalk".into() });
        // Validity compares instants: 2026-05-31T23:00-05:00 is 2026-06-01T04:00Z, after the switch.
        let offset = run(&MatchInput { as_of: Some("2026-05-31T23:00:00-05:00".into()), ..input.clone() });
        assert_eq!(offset.assignments["r1"], Assignment::Matched { logical_id: "order:9".into(), method: "crosswalk".into() });
        let before = run(&MatchInput { as_of: Some("2026-06-01T01:00:00+02:00".into()), ..input.clone() });
        assert_eq!(before.assignments["r1"], Assignment::Matched { logical_id: "order:1".into(), method: "crosswalk".into() });
        // An entry with an unparsable bound is never used.
        let mut bad = input.clone();
        bad.crosswalk[0].valid_to = Some("soon".into());
        assert!(matches!(&run(&bad).assignments["r1"], Assignment::Unmatched { .. }));
    }

    #[test]
    fn fuzzy_never_decisive_and_bounded() {
        let mx = SourceMapping { use_crosswalk: true, ..Default::default() };
        let fz = FuzzyCfg {
            enabled: true,
            blocking_keys: vec!["city".into()],
            features: vec![FuzzyFeature { field: "name".into(), kind: "jaro_winkler".into(), weight: 1.0, param: None }],
            threshold: 0.8,
            margin: 0.05,
            max_candidates: 2,
            max_block_size: 1000,
        };
        let mut records = vec![rec("x", "crm", "C-1", &[("name", Value::str("Acme Ltd")), ("city", Value::str("Riga"))])];
        for i in 0..5 {
            records.push(rec(&format!("t{i}"), "erp", &format!("{i}"), &[("order_no", Value::id(format!("{i}"))), ("name", Value::str("Acme Ltd")), ("city", Value::str("Riga"))]));
        }
        let out = run(&MatchInput { entity_type: et(&[("erp", SourceMapping::default()), ("crm", mx)]), records, crosswalk: vec![], fuzzy: Some(fz), as_of: None, parent_entity_type: None });
        match &out.assignments["x"] {
            Assignment::Ambiguous { reason, candidates } => {
                assert_eq!(reason, "fuzzy_margin_insufficient");
                assert!(candidates.len() <= 2);
            }
            other => panic!("expected ambiguous, got {other:?}"),
        }
        assert_eq!(out.stats.fuzzy_limit_hits, 1);
    }

    /// The benchmark-shaped policy: payer name (weight 2) and amount within 0.01 (weight 1).
    fn payer_cfg() -> FuzzyCfg {
        FuzzyCfg {
            enabled: true,
            blocking_keys: vec!["day".into()],
            features: vec![
                FuzzyFeature { field: "customer".into(), kind: "jaro_winkler".into(), weight: 2.0, param: None },
                FuzzyFeature { field: "amount".into(), kind: "decimal_close".into(), weight: 1.0, param: Some("0.01".into()) },
            ],
            threshold: 0.9,
            margin: 0.05,
            max_candidates: 5,
            max_block_size: 1000,
        }
    }

    fn payer_run(payer: &str, orders: &[(&str, &str)]) -> MatchOutput {
        let dec = |s: &str| Value::dec(rust_decimal::Decimal::from_str_exact(s).unwrap(), None);
        let mut records = vec![rec("p", "legacy", "LG-1", &[("customer", Value::str(payer)), ("amount", dec("100.00")), ("day", Value::str("2026-11-02"))])];
        for (no, name) in orders {
            records.push(rec(&format!("o{no}"), "erp", no, &[("order_no", Value::id(*no)), ("customer", Value::str(*name)), ("amount", dec("100.00")), ("day", Value::str("2026-11-02"))]));
        }
        let legacy = SourceMapping { use_crosswalk: true, ..Default::default() };
        run(&MatchInput { entity_type: et(&[("erp", SourceMapping::default()), ("legacy", legacy)]), records, crosswalk: vec![], fuzzy: Some(payer_cfg()), as_of: None, parent_entity_type: None })
    }

    /// Legal forms are read from the last token only, spelled variants share one canonical
    /// form, and a bare legal form is a name, not a form.
    #[test]
    fn legal_form_is_a_separate_canonical_attribute() {
        let p = OrgName::parse("Arden  Foods L.L.C.");
        assert_eq!((p.base.as_str(), p.form), ("arden foods", Some("LLC")));
        assert_eq!(OrgName::parse("ARDEN FOODS LIMITED").form, OrgName::parse("Arden Foods Ltd.").form);
        assert_eq!(OrgName::parse("Arden Foods").form, None);
        assert_eq!(OrgName::parse("Ltd").base, "ltd");
        assert_eq!(OrgName::parse("Ltd").form, None);
        assert_eq!(OrgName::parse("Limited Edition Foods").form, None, "only a trailing token is a legal form");
    }

    /// SF-NFR-07: a sister company (same trading name, another legal form) is a different
    /// legal entity: it is not a candidate even with the same amount on the same day.
    #[test]
    fn fuzzy_legal_form_mismatch_is_not_a_candidate() {
        let out = payer_run("Arden Foods Ltd", &[("1", "Arden Foods LLC")]);
        assert!(out.review_queue.is_empty(), "{:?}", out.review_queue);
        assert!(matches!(&out.assignments["p"], Assignment::Unmatched { .. }), "{:?}", out.assignments["p"]);
        // With the true company present it is the clear winner, the sister is not proposed.
        let out = payer_run("ARDEN FOODS LIMITED.", &[("1", "Arden Foods LLC"), ("2", "Arden Foods Ltd")]);
        let ids: Vec<&str> = out.review_queue.iter().map(|c| c.logical_id.as_str()).collect();
        assert_eq!(ids, vec!["order:2"]);
        assert!(matches!(&out.assignments["p"], Assignment::Ambiguous { reason, .. } if reason == "fuzzy_requires_review"), "{:?}", out.assignments["p"]);
    }

    /// A payer typed without its legal form is unknown, not a mismatch: it still matches, and
    /// when both sister companies are in the block nothing tells them apart, so the record is
    /// held for review without a clear winner (never resolved by the legal form it lacks).
    #[test]
    fn fuzzy_missing_legal_form_is_unknown_not_mismatch() {
        let out = payer_run("Arden Foods", &[("1", "Arden Foods GmbH")]);
        assert_eq!(out.review_queue.len(), 1);
        assert_eq!(out.review_queue[0].components["customer"], 1.0);
        let out = payer_run("Arden Foods", &[("1", "Arden Foods GmbH"), ("2", "Arden Foods BV")]);
        assert!(matches!(&out.assignments["p"], Assignment::Ambiguous { reason, .. } if reason == "fuzzy_margin_insufficient"), "{:?}", out.assignments["p"]);
    }

    /// `param: "raw"` keeps plain lower-case Jaro-Winkler over the whole string (opt-out for
    /// fields that are not organisation names); any other parameter is refused.
    #[test]
    fn jaro_winkler_raw_param_and_validation() {
        let s = |a: &str, b: &str, p: Option<&str>| feature(&Value::str(a), &Value::str(b), "jaro_winkler", p);
        assert_eq!(s("Acme Ltd", "Acme LLC", Some("raw")), strsim::jaro_winkler("acme ltd", "acme llc"));
        assert!(s("Acme Ltd", "Acme LLC", None) <= LEGAL_FORM_MISMATCH_FACTOR);
        let mut cfg = payer_cfg();
        assert!(cfg.problems().is_empty(), "{:?}", cfg.problems());
        cfg.features[0].param = Some("raw".into());
        assert!(cfg.problems().is_empty());
        cfg.features[0].param = Some("fuzzy".into());
        assert!(cfg.problems().iter().any(|p| p.contains("jaro_winkler")), "{:?}", cfg.problems());
    }

    fn fuzzy_cfg(max_candidates: usize, max_block_size: usize) -> FuzzyCfg {
        FuzzyCfg {
            enabled: true,
            blocking_keys: vec!["city".into()],
            features: vec![FuzzyFeature { field: "name".into(), kind: "jaro_winkler".into(), weight: 1.0, param: None }],
            threshold: 0.8,
            margin: 0.05,
            max_candidates,
            max_block_size,
        }
    }

    /// SF-FR-12 / SF-NFR-02: every target of the block is scored before the candidate cap
    /// applies, so the best candidate is never dropped because of its position in the block.
    #[test]
    fn fuzzy_scores_whole_block_before_capping() {
        let mx = SourceMapping { use_crosswalk: true, ..Default::default() };
        let mut records = vec![rec("x", "crm", "C-1", &[("name", Value::str("Zeta Logistics")), ("city", Value::str("Riga"))])];
        // Ten weak (but above-threshold) targets sort before the exact one by logical id.
        for i in 0..10 {
            records.push(rec(&format!("t{i}"), "erp", &format!("0{i}"), &[("order_no", Value::id(format!("0{i}"))), ("name", Value::str("Zeta Logistic")), ("city", Value::str("Riga"))]));
        }
        records.push(rec("best", "erp", "99", &[("order_no", Value::id("99")), ("name", Value::str("Zeta Logistics")), ("city", Value::str("Riga"))]));
        let out =
            run(&MatchInput { entity_type: et(&[("erp", SourceMapping::default()), ("crm", mx)]), records, crosswalk: vec![], fuzzy: Some(fuzzy_cfg(2, 1000)), as_of: None, parent_entity_type: None });
        let Assignment::Ambiguous { candidates, .. } = &out.assignments["x"] else { panic!("{:?}", out.assignments["x"]) };
        assert_eq!(candidates.len(), 2);
        assert_eq!(candidates[0], "order:99", "best candidate ranked first: {candidates:?}");
        assert_eq!(out.fuzzy_limits, vec![FuzzyLimit { record_ref: "x".into(), kind: "candidate_cap".into(), pool: 11, kept: 2 }]);
        assert_eq!(out.stats.fuzzy_limit_hits, 1);
    }

    /// A block over `maxBlockSize` is not scored: the record stays unmatched with an explicit
    /// limit entry (no partial, order-dependent candidate list). Without blocking keys there
    /// is no global block either.
    #[test]
    fn fuzzy_block_over_cap_and_missing_blocking_keys_fail_closed() {
        let mx = SourceMapping { use_crosswalk: true, ..Default::default() };
        let mut records = vec![rec("x", "crm", "C-1", &[("name", Value::str("Acme Ltd")), ("city", Value::str("Riga"))])];
        for i in 0..5 {
            records.push(rec(&format!("t{i}"), "erp", &format!("{i}"), &[("order_no", Value::id(format!("{i}"))), ("name", Value::str("Acme Ltd")), ("city", Value::str("Riga"))]));
        }
        let cfg = || et(&[("erp", SourceMapping::default()), ("crm", mx.clone())]);
        let out = run(&MatchInput { entity_type: cfg(), records: records.clone(), crosswalk: vec![], fuzzy: Some(fuzzy_cfg(2, 3)), as_of: None, parent_entity_type: None });
        assert_eq!(out.assignments["x"], Assignment::Unmatched { reason: "fuzzy_block_over_limit".into() });
        assert_eq!(out.fuzzy_limits, vec![FuzzyLimit { record_ref: "x".into(), kind: "block_cap".into(), pool: 5, kept: 0 }]);
        assert!(out.review_queue.is_empty());
        let no_keys = FuzzyCfg { blocking_keys: vec![], ..fuzzy_cfg(2, 1000) };
        assert!(!no_keys.problems().is_empty());
        let out = run(&MatchInput { entity_type: cfg(), records, crosswalk: vec![], fuzzy: Some(no_keys), as_of: None, parent_entity_type: None });
        assert!(matches!(out.assignments["x"], Assignment::Unmatched { .. }));
        assert!(out.review_queue.is_empty());
        assert_eq!(out.fuzzy_limits[0].kind, "no_blocking_keys");
        // Unknown policy keys are refused, not ignored.
        assert!(serde_json::from_value::<FuzzyCfg>(serde_json::json!({"enabled": true, "blockingKeys": ["city"], "maxCandidate": 5})).is_err());
    }

    #[test]
    fn deterministic_digest() {
        let mk = || MatchInput {
            entity_type: et(&[("erp", SourceMapping::default())]),
            records: (0..50).map(|i| rec(&format!("r{i}"), "erp", &format!("{i}"), &[("order_no", Value::id(format!("{i}")))])).collect(),
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        };
        assert_eq!(run(&mk()).digest, run(&mk()).digest);
        // The streamed digest is the digest of the whole output document.
        let mut input = mk();
        input.records.push(rec("dup", "erp", "dup", &[("order_no", Value::id("7"))]));
        input.records.push(rec("nokey", "erp", "nokey", &[]));
        let o = run(&input);
        assert!(!o.conflicts.is_empty());
        assert_eq!(o.digest, sf_canonical::sha256_ref(&(&o.assignments, &o.conflicts, &o.review_queue, &o.fuzzy_limits)));
    }

    /// Composite parts containing the separator must not collide across sources.
    #[test]
    fn composite_parts_with_separator_do_not_collide() {
        let cfg = EntityTypeCfg { key: vec!["order_no".into(), "line".into()], ..et(&[("erp", SourceMapping::default()), ("wms", SourceMapping::default())]) };
        let out = run(&MatchInput {
            entity_type: cfg,
            records: vec![
                rec("e1", "erp", "1|2\u{1f}3", &[("order_no", Value::id("1|2")), ("line", Value::id("3"))]),
                rec("w1", "wms", "1\u{1f}2|3", &[("order_no", Value::id("1")), ("line", Value::id("2|3"))]),
            ],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        });
        assert_eq!(out.entities.len(), 2, "{:?}", out.entities.keys().collect::<Vec<_>>());
        assert_eq!(logical_id_for("order", &["1".into(), "1".into()]), "order:1|1", "plain ids keep their established form");
        assert_ne!(logical_id_for("o", &["a\\".into(), "|b".into()]), logical_id_for("o", &["a\\|".into(), "b".into()]));
    }

    /// A unit on one source's numeric key column does not split the logical id.
    #[test]
    fn numeric_key_unit_does_not_split_identity() {
        let seven = |u: Option<&str>| Value::dec(rust_decimal::Decimal::from(7), u);
        let out = run(&MatchInput {
            entity_type: et(&[("erp", SourceMapping::default()), ("wms", SourceMapping::default())]),
            records: vec![rec("e1", "erp", "7", &[("order_no", seven(Some("pcs")))]), rec("w1", "wms", "7", &[("order_no", seven(None))])],
            crosswalk: vec![],
            fuzzy: None,
            as_of: None,
            parent_entity_type: None,
        });
        assert_eq!(out.entities.keys().collect::<Vec<_>>(), vec!["order:7"]);
    }

    fn xw_entry(src: &str, ext: &str, lid: &str) -> CrosswalkEntry {
        CrosswalkEntry { source: src.into(), namespace: String::new(), external_id: ext.into(), logical_id: lid.into(), status: "approved".into(), valid_from: None, valid_to: None }
    }

    /// A crosswalk entry for another entity type never attaches records of this one.
    #[test]
    fn crosswalk_is_scoped_to_entity_type() {
        let m = SourceMapping { use_crosswalk: true, ..Default::default() };
        let ship = EntityTypeCfg { name: "shipment".into(), ..et(&[("1c", m)]) };
        let out =
            run(&MatchInput { entity_type: ship, records: vec![rec("r1", "1c", "ZK-1", &[])], crosswalk: vec![xw_entry("1c", "ZK-1", "order:1")], fuzzy: None, as_of: None, parent_entity_type: None });
        assert!(matches!(&out.assignments["r1"], Assignment::Unmatched { reason } if reason == "no_approved_crosswalk"), "{:?}", out.assignments["r1"]);
        assert!(out.entities.is_empty());
    }

    /// The child's parent ref uses the parent's own key normalisation and crosswalk.
    #[test]
    fn parent_ref_uses_parent_normalisation_and_crosswalk() {
        let upper = SourceMapping { normalize: [("order_no".to_string(), "upper".to_string())].into(), ..Default::default() };
        let parent = et(&[("erp", upper), ("1c", SourceMapping { use_crosswalk: true, ..Default::default() })]);
        let child = EntityTypeCfg {
            name: "order_line".into(),
            key: vec!["order_no".into(), "line".into()],
            regulated: false,
            parent: Some(ParentRef { entity_type: "order".into(), key: vec!["order_no".into()] }),
            sources: [("erp".to_string(), SourceMapping::default()), ("1c".to_string(), SourceMapping::default())].into(),
        };
        let out = run(&MatchInput {
            entity_type: child,
            records: vec![
                rec("l1", "erp", "ab12\u{1f}1", &[("order_no", Value::id("ab12")), ("line", Value::id("1"))]),
                rec("l2", "1c", "ZK-1\u{1f}1", &[("order_no", Value::id("ZK-1")), ("line", Value::id("1"))]),
                rec("l3", "1c", "ZK-9\u{1f}1", &[("order_no", Value::id("ZK-9")), ("line", Value::id("1"))]),
            ],
            crosswalk: vec![xw_entry("1c", "ZK-1", "order:AB12")],
            fuzzy: None,
            as_of: None,
            parent_entity_type: Some(parent),
        });
        assert_eq!(out.parents["order_line:ab12|1"], "order:AB12");
        assert_eq!(out.parents["order_line:ZK-1|1"], "order:AB12");
        assert!(!out.parents.contains_key("order_line:ZK-9|1"), "no approved crosswalk → no fabricated parent ref");
        assert!(out.conflicts.iter().any(|c| c.kind == "unresolved_parent" && c.logical_id == "order_line:ZK-9|1"));
    }

    /// A child from a source the parent has no binding for cannot borrow a
    /// normalisation; when the parent normalises or crosswalks its key elsewhere, the ref is
    /// unresolved (never a raw-value guess that detaches the child).
    #[test]
    fn parent_ref_without_parent_binding_for_source() {
        let upper = SourceMapping { normalize: [("order_no".to_string(), "upper".to_string())].into(), ..Default::default() };
        let child = |srcs: &[&str]| EntityTypeCfg {
            name: "order_line".into(),
            key: vec!["order_no".into(), "line".into()],
            regulated: false,
            parent: Some(ParentRef { entity_type: "order".into(), key: vec!["order_no".into()] }),
            sources: srcs.iter().map(|s| (s.to_string(), SourceMapping::default())).collect(),
        };
        let records = vec![rec("l1", "wms", "ab12\u{1f}1", &[("order_no", Value::id("ab12")), ("line", Value::id("1"))])];
        let out = run(&MatchInput { entity_type: child(&["wms"]), records: records.clone(), crosswalk: vec![], fuzzy: None, as_of: None, parent_entity_type: Some(et(&[("erp", upper)])) });
        assert!(!out.parents.contains_key("order_line:ab12|1"));
        assert!(out.conflicts.iter().any(|c| c.kind == "unresolved_parent" && c.logical_id == "order_line:ab12|1"), "{:?}", out.conflicts);
        // A parent whose key is plain everywhere: the raw values are its key.
        let out = run(&MatchInput { entity_type: child(&["wms"]), records, crosswalk: vec![], fuzzy: None, as_of: None, parent_entity_type: Some(et(&[("erp", SourceMapping::default())])) });
        assert_eq!(out.parents["order_line:ab12|1"], "order:ab12");
    }

    /// A numeric parent key is looked up in the parent's crosswalk by its number, so
    /// the crosswalk's source spelling ('007') still resolves; two spellings → unresolved.
    #[test]
    fn numeric_parent_key_resolves_crosswalk_by_number() {
        let parent = et(&[("1c", SourceMapping { use_crosswalk: true, ..Default::default() })]);
        let child = EntityTypeCfg {
            name: "order_line".into(),
            key: vec!["order_no".into(), "line".into()],
            regulated: false,
            parent: Some(ParentRef { entity_type: "order".into(), key: vec!["order_no".into()] }),
            sources: [("1c".to_string(), SourceMapping::default())].into(),
        };
        let seven = || Value::dec(rust_decimal::Decimal::from(7), None);
        let records = vec![rec("l1", "1c", "7\u{1f}1", &[("order_no", seven()), ("line", Value::id("1"))])];
        let mk = |xw: Vec<CrosswalkEntry>| run(&MatchInput { entity_type: child.clone(), records: records.clone(), crosswalk: xw, fuzzy: None, as_of: None, parent_entity_type: Some(parent.clone()) });
        let out = mk(vec![xw_entry("1c", "007", "order:A7")]);
        assert_eq!(out.parents.get("order_line:7|1").map(String::as_str), Some("order:A7"), "{:?}", out.conflicts);
        let out = mk(vec![xw_entry("1c", "007", "order:A7"), xw_entry("1c", "7", "order:B7")]);
        assert!(!out.parents.contains_key("order_line:7|1"));
        assert!(out.conflicts.iter().any(|c| c.kind == "unresolved_parent"));
    }

    proptest::proptest! {

        /// Name similarity is symmetric, within 0..=1, 1 for identical names, and a legal-form
        /// mismatch caps it at the declared factor however close the trading names are.
        #[test]
        fn name_similarity_properties(a in "q[a-z]{0,7}( q[a-z]{0,7})?", b in "q[a-z]{0,7}( q[a-z]{0,7})?", fa in 0usize..6, fb in 0usize..6) {
            let forms = ["LLC", "Ltd", "GmbH", "Inc", "SA", "BV"];
            let (x, y) = (format!("{a} {}", forms[fa]), format!("{b} {}", forms[fb]));
            let s = name_similarity(&x, &y);
            proptest::prop_assert_eq!(s, name_similarity(&y, &x));
            proptest::prop_assert!((0.0..=1.0).contains(&s));
            proptest::prop_assert_eq!(name_similarity(&x, &x.to_uppercase()), 1.0);
            if fa != fb {
                proptest::prop_assert!(s <= LEGAL_FORM_MISMATCH_FACTOR, "{} vs {}: {}", x, y, s);
            }
            // Dropping the legal form on one side never makes a name less similar to itself.
            proptest::prop_assert_eq!(name_similarity(&a, &x), 1.0);
        }
        #[test]
        fn never_merges_distinct_external_ids_from_one_source(ids in proptest::collection::btree_set("[a-c]{1,2}", 1..8)) {
            let m = SourceMapping { normalize: [("order_no".to_string(), "upper".to_string())].into(), ..Default::default() };
            let records: Vec<_> = ids.iter().enumerate().map(|(i, s)| rec(&format!("r{i}"), "erp", s, &[("order_no", Value::id(s.clone()))])).collect();
            let out = run(&MatchInput { entity_type: et(&[("erp", m)]), records, crosswalk: vec![], fuzzy: None, as_of: None, parent_entity_type: None });
            for srcs in out.entities.values() {
                for refs in srcs.values() { proptest::prop_assert_eq!(refs.len(), 1); }
            }
        }

        /// SF-NFR-19 (match): a record belongs to at most one logical entity, a fuzzy score
        /// never makes a record matched, and the result (digest) does not depend on the order
        /// of the input records or of the crosswalk.
        #[test]
        fn record_in_at_most_one_entity_and_order_independent(
            keys in proptest::collection::vec(("[a-c]{1,2}", 0usize..3, proptest::bool::ANY), 1..14),
            rot in 0usize..14,
        ) {
            let sources = ["erp", "wms", "crm"];
            let xw_map = SourceMapping { use_crosswalk: true, ..Default::default() };
            let cfg = et(&[("erp", SourceMapping::default()), ("wms", SourceMapping { normalize: [("order_no".to_string(), "upper".to_string())].into(), ..Default::default() }), ("crm", xw_map)]);
            let records: Vec<MatchRecord> = keys.iter().enumerate().map(|(i, (k, s, near))| {
                let name = if *near { "Acme Ltd" } else { "Acme Limited" };
                rec(&format!("r{i}"), sources[*s], k, &[("order_no", Value::id(k.clone())), ("name", Value::str(name)), ("city", Value::str("Riga"))])
            }).collect();
            let crosswalk: Vec<CrosswalkEntry> = keys.iter().filter(|(_, s, _)| *s == 2).map(|(k, _, near)| CrosswalkEntry {
                source: "crm".into(), namespace: String::new(), external_id: k.clone(),
                logical_id: format!("order:{}", if *near { k.clone() } else { k.to_uppercase() }), status: "approved".into(), valid_from: None, valid_to: None,
            }).collect();
            let fz = Some(fuzzy_cfg(3, 1000));
            let a = run(&MatchInput { entity_type: cfg.clone(), records: records.clone(), crosswalk: crosswalk.clone(), fuzzy: fz.clone(), as_of: None, parent_entity_type: None });
            let mut shuffled = records.clone();
            shuffled.rotate_left(rot % records.len());
            shuffled.reverse();
            let mut xw2 = crosswalk.clone();
            xw2.reverse();
            let b = run(&MatchInput { entity_type: cfg, records: shuffled, crosswalk: xw2, fuzzy: fz, as_of: None, parent_entity_type: None });
            proptest::prop_assert_eq!(&a.digest, &b.digest);
            let mut seen = BTreeSet::new();
            for srcs in a.entities.values() {
                for refs in srcs.values() {
                    for r in refs { proptest::prop_assert!(seen.insert(r.clone()), "{} in two entities", r); }
                }
            }
            for asg in a.assignments.values() {
                if let Assignment::Matched { method, .. } = asg { proptest::prop_assert!(!method.contains("fuzzy")); }
            }
        }
    }
}
