//! Batch pipeline: canonical events → identity → projection → reconciliation (§8.3).

use serde::{Deserialize, Serialize};
use sf_canonical::{CanonicalEvent, Quarantine, RawRecord, RecordSchema, Value, sha256_ref};
use sf_diff::reconcile::{Completeness, EntityView, Finding, ReconcileInput, ReconcileOptions, ReconcileOutput, Reconciler, UnknownAtCutoff, reconcile_with};
use sf_diff::{RuleSpec, SourceState, project_events, project_group};
use sf_match::{Assignment, CrosswalkEntry, EntityTypeCfg, FuzzyCfg, MatchInput, MatchRecord, ParentRef, RunOptions, SourceMapping};
use std::collections::{BTreeMap, BTreeSet};
use std::io::{BufRead, BufReader, BufWriter, Write};

#[derive(Debug, Deserialize)]
pub struct NormalizeReq {
    pub schema: RecordSchema,
    pub records: Vec<RawRecord>,
    #[serde(default)]
    pub salt: String,
}

#[derive(Debug, Serialize)]
pub struct NormalizeOut {
    pub events: Vec<CanonicalEvent>,
    /// Delivery-independent content digest per event (same order as `events`), used by the ledger.
    pub content_digests: Vec<String>,
    /// Input record index per event (same order as `events`).
    pub indexes: Vec<usize>,
    pub quarantined: Vec<(usize, Quarantine)>,
    pub duplicates: usize,
    pub input_digest: String,
}

/// Normalize a batch. Within the batch: exact redeliveries are dropped (counted); the same
/// partition offset or event id with different content is quarantined (T-09).
pub fn normalize(r: &NormalizeReq) -> NormalizeOut {
    let mut events = Vec::new();
    let mut content_digests = Vec::new();
    let mut indexes = Vec::new();
    let mut quarantined = Vec::new();
    let mut by_offset: BTreeMap<(String, String, String), String> = BTreeMap::new();
    let mut by_id: BTreeMap<(String, String), String> = BTreeMap::new();
    let mut duplicates = 0;
    // A quarantined record keeps the identity of its entity when its key normalises.
    let identity = |raw: &RawRecord| CanonicalEvent::identity_of(raw, &r.schema, r.salt.as_bytes()).map(Box::new);
    for (i, raw) in r.records.iter().enumerate() {
        match CanonicalEvent::from_raw(raw, &r.schema, r.salt.as_bytes()) {
            Ok(e) => {
                let cd = e.content_digest();
                if let Some(off) = &e.offset {
                    let k = (e.source.clone(), e.partition.clone(), off.clone());
                    match by_offset.get(&k) {
                        Some(prev) if prev != &cd => {
                            quarantined.push((i, Quarantine { reason: "offset_conflict".into(), field: Some("offset".into()), detail: None, raw_digest: sha256_ref(raw), identity: identity(raw) }));
                            continue;
                        }
                        Some(_) => {
                            duplicates += 1;
                            continue;
                        }
                        None => {
                            by_offset.insert(k, cd.clone());
                        }
                    }
                }
                let k = (e.source.clone(), e.event_id.clone());
                match by_id.get(&k) {
                    Some(prev) if prev != &cd => {
                        quarantined.push((i, Quarantine { reason: "event_id_conflict".into(), field: Some("event_id".into()), detail: None, raw_digest: sha256_ref(raw), identity: identity(raw) }));
                        continue;
                    }
                    Some(_) => {
                        // Same event redelivered at a new offset: keep the delivery (graph shows redelivery), projection applies it once.
                        duplicates += 1;
                    }
                    None => {
                        by_id.insert(k, cd);
                    }
                }
                content_digests.push(e.content_digest());
                indexes.push(i);
                events.push(e);
            }
            Err(q) => quarantined.push((i, Quarantine { identity: identity(raw), ..q })),
        }
    }
    NormalizeOut { input_digest: sha256_ref(&r.records), events, content_digests, indexes, quarantined, duplicates }
}

#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct SourceBinding {
    #[serde(rename = "entityType")]
    pub entity_type: String,
    #[serde(default)]
    pub key: Vec<String>,
    #[serde(default, rename = "fieldMap")]
    pub field_map: BTreeMap<String, String>,
    #[serde(default)]
    pub normalize: BTreeMap<String, String>,
    #[serde(default, rename = "useCrosswalk")]
    pub use_crosswalk: bool,
}

#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct EntityTypeSpec {
    pub key: Vec<String>,
    #[serde(default)]
    pub regulated: bool,
    #[serde(default)]
    pub parent: Option<ParentRef>,
    pub sources: BTreeMap<String, SourceBinding>,
}

#[derive(Debug, Deserialize)]
pub struct PipelineReq {
    pub rules: RuleSpec,
    #[serde(default)]
    pub matching: Option<MatchingSpec>,
    #[serde(default)]
    pub events: Vec<CanonicalEvent>,
    #[serde(default)]
    pub events_path: Option<String>,
    #[serde(default)]
    pub crosswalk: Vec<CrosswalkEntry>,
    pub cutoff: String,
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
    #[serde(default)]
    pub previous: Vec<Finding>,
    /// Finding chain scope (see `ReconcileOptions::finding_scope`).
    #[serde(default)]
    pub finding_scope: String,
    #[serde(default = "yes")]
    pub include_matched: bool,
    #[serde(default)]
    pub include_views: bool,
    #[serde(default)]
    pub include_events: bool,
    /// When non-empty, returned events/views are limited to these logical ids plus events that
    /// share a correlation, trace or transaction reference with them, their upstream causes and
    /// the (bounded) downstream effects of the retained events (investigation focus). Events of
    /// no bound entity type (e.g. outbox rows) are returned as context when linked.
    #[serde(default)]
    pub focus: Vec<String>,
    #[serde(default)]
    pub output_path: Option<String>,
    /// Records missing from their source's latest complete snapshot (deleted upstream at some
    /// point before `as_of`). They are absent at cutoffs from `as_of` on; at earlier cutoffs
    /// their state is unknown (they may have been deleted after the cutoff).
    #[serde(default)]
    pub snapshot_absent: Vec<SnapshotAbsent>,
    /// Identities of quarantined records (events with key fields only, see
    /// `Quarantine::identity`) that are still open at the knowledge time. A matched entity
    /// with such a record at or before the cutoff has an unknown state in that source.
    #[serde(default)]
    pub quarantined: Vec<CanonicalEvent>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct SnapshotAbsent {
    pub source: String,
    pub entity_type: String,
    /// Source key (or source key token when the key is not kept).
    pub key: String,
    /// When the snapshot that no longer contains the record was taken (RFC 3339).
    pub as_of: String,
}

fn yes() -> bool {
    true
}

#[derive(Debug, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct MatchingSpec {
    #[serde(default)]
    pub fuzzy: Option<FuzzyCfg>,
}

#[derive(Debug, Serialize)]
pub struct EntityTypeMatch {
    pub entity_type: String,
    pub stats: sf_match::MatchStats,
    pub conflicts: Vec<sf_match::Conflict>,
    pub review_queue: Vec<sf_match::Candidate>,
    pub unresolved: Vec<(String, Assignment)>,
    pub digest: String,
}

#[derive(Debug, Serialize)]
pub struct PipelineOut {
    pub matching: Vec<EntityTypeMatch>,
    pub reconcile: ReconcileOutput,
    pub parents: BTreeMap<String, String>,
    pub entity_count: usize,
    pub event_count: usize,
    pub views: Option<Vec<EntityView>>,
    pub events: Option<Vec<CanonicalEvent>>,
    /// With `include_views`: the inputs besides the views that decide a result whose
    /// records are unresolved, orphaned or unknown at the cutoff, so a later `reconcile` of
    /// these views (verify-current-state, bundle replay) reaches the same category. With a
    /// focus, `unknown_at_cutoff` keeps only the focused entities, their parents and children.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub case_inputs: Option<CaseInputs>,
    /// With `include_events`: how each returned event was attached to its logical entity
    /// (match method, crosswalk entry validity) — identity provenance for the evidence graph.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub identity: Option<Vec<sf_graph::IdentityLink>>,
    /// With a focus: the focused evidence hit its bound and was cut (the graph is partial).
    pub focus_truncated: bool,
    pub digest: String,
}

#[derive(Debug, Serialize)]
pub struct CaseInputs {
    pub unresolved: BTreeMap<String, BTreeSet<String>>,
    pub orphaned: BTreeMap<String, BTreeSet<String>>,
    pub unknown_at_cutoff: BTreeMap<String, UnknownAtCutoff>,
}

/// Event fields a findings-only run never reads after loading (causal and change references,
/// schema version): dropped as each event is read when `slim` (SF-NFR-01).
fn slim_event(e: &mut CanonicalEvent) {
    for f in
        [&mut e.transaction_ref, &mut e.causation_ref, &mut e.correlation_ref, &mut e.trace_ref, &mut e.span_ref, &mut e.parent_span_ref, &mut e.before_ref, &mut e.after_ref, &mut e.logical_entity_id]
    {
        *f = None;
    }
    e.schema_version = String::new();
}

fn load_events(r: &PipelineReq, slim: bool) -> Result<Vec<CanonicalEvent>, String> {
    let Some(p) = &r.events_path else {
        let mut ev = r.events.clone();
        if slim {
            ev.iter_mut().for_each(slim_event);
        }
        return Ok(ev);
    };
    // Sized once from the line count: growing a vector of millions of events would hold its
    // old and new buffers at once (SF-NFR-01).
    let mut ev = Vec::with_capacity(r.events.len() + count_lines(p)?);
    ev.extend(r.events.iter().cloned().map(|mut e| {
        if slim {
            slim_event(&mut e);
        }
        e
    }));
    {
        let f = std::fs::File::open(p).map_err(|e| format!("events_path: {e}"))?;
        for (n, line) in BufReader::new(f).lines().enumerate() {
            let line = line.map_err(|e| e.to_string())?;
            if line.trim().is_empty() {
                continue;
            }
            let mut e: CanonicalEvent = serde_json::from_str(&line).map_err(|e| format!("events_path line {}: {e}", n + 1))?;
            if slim {
                slim_event(&mut e);
            }
            ev.push(e);
        }
    }
    Ok(ev)
}

fn count_lines(p: &str) -> Result<usize, String> {
    let f = std::fs::File::open(p).map_err(|e| format!("events_path: {e}"))?;
    let mut r = BufReader::with_capacity(1 << 20, f);
    let mut n = 0;
    loop {
        let buf = r.fill_buf().map_err(|e| format!("events_path: {e}"))?;
        if buf.is_empty() {
            return Ok(n + 1);
        }
        n += buf.iter().filter(|b| **b == b'\n').count();
        let len = buf.len();
        r.consume(len);
    }
}

/// [`map_fields`] of fields that are not needed afterwards: the unmapped values are moved,
/// not copied.
fn map_fields_owned(mut fields: BTreeMap<String, Value>, b: &SourceBinding) -> BTreeMap<String, Value> {
    if b.field_map.is_empty() {
        return fields;
    }
    let mapped: Vec<(String, Value)> = b.field_map.iter().map(|(logical, src)| (logical.clone(), fields.get(src).cloned().unwrap_or(Value::Absent))).collect();
    let mapped_sources: BTreeSet<&String> = b.field_map.values().collect();
    fields.retain(|k, _| !mapped_sources.contains(k));
    for (logical, v) in mapped {
        fields.insert(logical, v);
    }
    fields
}

/// An event's place in the reconciliation: the input event, the entity type and binding it
/// is read through and the logical entity it was matched to.
struct Placement<'a> {
    idx: usize,
    entity_type: &'a str,
    binding: &'a SourceBinding,
    lid: String,
}

/// Input events handed out once per placement: moved out on their last use, cloned before
/// (an event bound by several entity types), so no second copy of the input is kept.
struct Slots {
    events: Vec<Option<CanonicalEvent>>,
    uses: Vec<u32>,
}

impl Slots {
    fn new(events: Vec<CanonicalEvent>, placements: &[Placement]) -> Self {
        let mut uses = vec![0u32; events.len()];
        for p in placements {
            uses[p.idx] += 1;
        }
        Self { events: events.into_iter().map(Some).collect(), uses }
    }

    /// The mapped event of a placement (fields renamed, entity type and logical id set).
    fn mapped(&mut self, p: &Placement) -> CanonicalEvent {
        self.uses[p.idx] -= 1;
        let mut e = if self.uses[p.idx] == 0 { self.events[p.idx].take() } else { self.events[p.idx].clone() }.expect("placed event present");
        e.fields = map_fields_owned(std::mem::take(&mut e.fields), p.binding);
        e.entity_type = p.entity_type.to_string();
        e.logical_entity_id = Some(p.lid.clone());
        e
    }
}

/// The value of logical field `name` in [`map_fields`]`(fields, b)`, without mapping the rest.
fn mapped_field(fields: &BTreeMap<String, Value>, b: &SourceBinding, name: &str) -> Option<Value> {
    match b.field_map.get(name) {
        Some(src) => Some(fields.get(src).cloned().unwrap_or(Value::Absent)),
        None if b.field_map.values().any(|s| s == name) => None,
        None => fields.get(name).cloned(),
    }
}

/// The logical fields `sf_match` reads from a record of this entity type: its keys (entity
/// and per source), the parent key and the fuzzy blocking and feature fields.
fn match_fields_read<'a>(spec: &'a EntityTypeSpec, fuzzy: Option<&'a FuzzyCfg>) -> BTreeSet<&'a str> {
    let mut read: BTreeSet<&str> = spec.key.iter().map(String::as_str).collect();
    read.extend(spec.sources.values().flat_map(|b| b.key.iter().map(String::as_str)));
    read.extend(spec.parent.iter().flat_map(|p| p.key.iter().map(String::as_str)));
    if let Some(fz) = fuzzy {
        read.extend(fz.blocking_keys.iter().map(String::as_str));
        read.extend(fz.features.iter().map(|f| f.field.as_str()));
    }
    read
}

pub fn map_fields(fields: &BTreeMap<String, Value>, b: &SourceBinding) -> BTreeMap<String, Value> {
    let mapped_sources: BTreeSet<&String> = b.field_map.values().collect();
    let mut out: BTreeMap<String, Value> = fields.iter().filter(|(k, _)| !mapped_sources.contains(k)).map(|(k, v)| (k.clone(), v.clone())).collect();
    for (logical, src) in &b.field_map {
        out.insert(logical.clone(), fields.get(src).cloned().unwrap_or(Value::Absent));
    }
    out
}

/// Whether an event is part of the state at the cutoff.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum Phase {
    /// Happened at or before the cutoff: projected.
    AtCutoff,
    /// Used for identity only: its event time lies after the cutoff plus the source's clock
    /// uncertainty (a later correction must not hide a mismatch that existed at the cutoff), or
    /// its record left a complete snapshot taken after the cutoff (deleted at an unknown time).
    NotProjected,
}

/// Classify events against the cutoff. Records absent from a complete snapshot taken at or
/// before the cutoff are dropped (absent at the cutoff). An event without an event time is
/// known from its observed (read) time (ADR-0004): observed after the cutoff plus the
/// source's clock uncertainty, it is not part of the state at the cutoff.
fn as_of_cutoff(mut events: Vec<CanonicalEvent>, r: &PipelineReq) -> Result<(Vec<CanonicalEvent>, Vec<Phase>), String> {
    let parse = |s: &str| chrono::DateTime::parse_from_rfc3339(s).map(|d| d.with_timezone(&chrono::Utc));
    let cut = parse(&r.cutoff).map_err(|e| format!("cutoff: {e}"))?;
    let mut absent: BTreeMap<(&str, &str, &str), chrono::DateTime<chrono::Utc>> = BTreeMap::new();
    for a in &r.snapshot_absent {
        let t = parse(&a.as_of).map_err(|e| format!("snapshot_absent as_of: {e}"))?;
        absent.insert((a.source.as_str(), a.entity_type.as_str(), a.key.as_str()), t);
    }
    // Phases kept beside the events (filtered in place): no second vector of events.
    let phase: Vec<Option<Phase>> = events
        .iter()
        .map(|e| {
            let key = e.source_key.as_deref().unwrap_or(&e.source_key_ref);
            if let Some(as_of) = absent.get(&(e.source.as_str(), e.entity_type.as_str(), key)) {
                return (*as_of > cut).then_some(Phase::NotProjected);
            }
            let unc = r.completeness.get(&e.source).map_or(0, |c| c.clock_uncertainty_ms);
            let known = match e.event_time.as_deref() {
                Some(t) => parse(t).ok(),
                None => parse(&e.observed_time).ok(),
            };
            let later = known.is_some_and(|t| t > cut + chrono::Duration::milliseconds(unc as i64));
            Some(if later { Phase::NotProjected } else { Phase::AtCutoff })
        })
        .collect();
    let mut keep = phase.iter();
    events.retain(|_| keep.next().is_some_and(Option::is_some));
    Ok((events, phase.into_iter().flatten().collect()))
}

/// Crosswalk entries whose logical id has no `<entity type>:` prefix of a configured entity
/// type (the crosswalk schema does not require the prefix) are normalised to
/// `<T>:<logical id>` when exactly one entity type T binds the entry's source with the
/// crosswalk. With several candidates the entry's scope is ambiguous and it is left as is,
/// so it attaches no record (the record stays unresolved, never attached to a guessed type).
fn normalise_crosswalk(entries: &[CrosswalkEntry], ets: &BTreeMap<String, EntityTypeSpec>) -> Vec<CrosswalkEntry> {
    entries
        .iter()
        .map(|e| {
            if ets.keys().any(|t| e.logical_id.starts_with(&format!("{t}:"))) {
                return e.clone();
            }
            let scoped: Vec<&String> = ets.iter().filter(|(_, spec)| spec.sources.get(&e.source).is_some_and(|b| b.use_crosswalk)).map(|(t, _)| t).collect();
            match scoped.as_slice() {
                [t] => CrosswalkEntry { logical_id: format!("{t}:{}", e.logical_id), ..e.clone() },
                _ => e.clone(),
            }
        })
        .collect()
}

fn match_cfg(name: &str, spec: &EntityTypeSpec) -> EntityTypeCfg {
    EntityTypeCfg {
        name: name.to_string(),
        key: spec.key.clone(),
        regulated: spec.regulated,
        parent: spec.parent.clone(),
        sources: spec.sources.iter().map(|(s, b)| (s.clone(), SourceMapping { key: b.key.clone(), use_crosswalk: b.use_crosswalk, normalize: b.normalize.clone() })).collect(),
    }
}

pub fn run(r: &PipelineReq) -> Result<PipelineOut, String> {
    let mut ets: BTreeMap<String, EntityTypeSpec> = BTreeMap::new();
    for (name, v) in &r.rules.entity_types {
        let spec: EntityTypeSpec = serde_json::from_value(v.clone()).map_err(|e| format!("entityTypes.{name}: {e}"))?;
        for (src, b) in &spec.sources {
            if let Some((field, how)) = b.normalize.iter().find(|(_, h)| !crate::validate::KEY_NORMALIZATIONS.contains(&h.as_str())) {
                return Err(format!("entityTypes.{name}.sources.{src}.normalize.{field}: unknown normalisation '{how}'"));
            }
        }
        ets.insert(name.clone(), spec);
    }
    // A run whose output is the findings only (no views, events or focus) and whose entities
    // have no parents is projected and reconciled one entity at a time, without holding every
    // mapped event, view and finding at once (SF-NFR-01).
    let streaming = !r.include_views && !r.include_events && r.focus.is_empty() && ets.values().all(|s| s.parent.is_none());
    let (events, phases) = as_of_cutoff(load_events(r, streaming)?, r)?;
    // Quarantined records' identities: placed against the cutoff like events, used for
    // identity only (never projected, never the representative of a record with events).
    let (q_events, q_phases) = as_of_cutoff(r.quarantined.clone(), r)?;
    let event_count = phases.iter().filter(|ph| **ph == Phase::AtCutoff).count();
    let fuzzy = r.matching.as_ref().and_then(|m| m.fuzzy.clone());
    let crosswalk = normalise_crosswalk(&r.crosswalk, &ets);
    let mut placements: Vec<Placement> = Vec::new();
    let mut links: Vec<sf_graph::IdentityLink> = Vec::new();
    let mut identity: BTreeMap<String, String> = BTreeMap::new();
    let mut parents: BTreeMap<String, String> = BTreeMap::new();
    let mut matching = Vec::new();
    // Entity type → sources with records whose identity is unresolved (unmatched or ambiguous).
    // Such a record could be the counterpart of any entity, so absence from that source is not proof.
    let mut unresolved_sources: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    // Child entity type → sources with children whose parent ref is unresolved (attached to no parent).
    let mut orphaned: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    // Logical entities with a source whose records have no observation at the cutoff.
    let mut unknown_at_cutoff: BTreeMap<String, UnknownAtCutoff> = BTreeMap::new();
    for (et_name, spec) in &ets {
        // One match record per (source, source key): latest event is representative.
        // The representative is the latest event at the cutoff, else the latest event at all.
        let mut reps: BTreeMap<String, (&CanonicalEvent, Phase)> = BTreeMap::new();
        let mut members: Vec<(usize, &SourceBinding, String, Phase)> = Vec::new();
        let mut at_cutoff: BTreeSet<String> = BTreeSet::new();
        // Ties (same time and offset) are broken by event id, partition and content, never
        // by input order (SF-NFR-05).
        let rank = |e: &CanonicalEvent, ph: Phase| (ph == Phase::AtCutoff, e.event_time.clone().unwrap_or_else(|| e.observed_time.clone()), e.offset.clone(), e.event_id.clone(), e.partition.clone());
        let later = |e: &CanonicalEvent, ph: Phase, cur: &CanonicalEvent, cph: Phase| match rank(e, ph).cmp(&rank(cur, cph)) {
            std::cmp::Ordering::Equal => sf_canonical::canonical_json(&(&e.op, &e.fields)) >= sf_canonical::canonical_json(&(&cur.op, &cur.fields)),
            o => o == std::cmp::Ordering::Greater,
        };
        for (i, (e, ph)) in events.iter().zip(&phases).enumerate() {
            let Some(b) = spec.sources.get(&e.source) else { continue };
            if e.entity_type != b.entity_type {
                continue;
            }
            let rref = format!("{}\u{1f}{}", e.source, e.source_key.clone().unwrap_or_else(|| e.source_key_ref.clone()));
            let newer = reps.get(&rref).is_none_or(|(cur, cph)| later(e, *ph, cur, *cph));
            if newer {
                reps.insert(rref.clone(), (e, *ph));
            }
            if *ph == Phase::AtCutoff {
                at_cutoff.insert(rref.clone());
            }
            members.push((i, b, rref, *ph));
        }
        // Records with a quarantined record at or before the cutoff.
        let mut quarantined_refs: BTreeSet<String> = BTreeSet::new();
        for (e, ph) in q_events.iter().zip(&q_phases) {
            let Some(b) = spec.sources.get(&e.source) else { continue };
            if e.entity_type != b.entity_type {
                continue;
            }
            let rref = format!("{}\u{1f}{}", e.source, e.source_key.clone().unwrap_or_else(|| e.source_key_ref.clone()));
            if reps.get(&rref).is_none_or(|(cur, cph)| later(e, Phase::NotProjected, cur, *cph)) {
                reps.insert(rref.clone(), (e, Phase::NotProjected));
            }
            if *ph == Phase::AtCutoff {
                quarantined_refs.insert(rref);
            }
        }
        // Matching reads only key, parent key and fuzzy fields: records carry those alone.
        let read = match_fields_read(spec, fuzzy.as_ref());
        let records: Vec<MatchRecord> = reps
            .iter()
            .map(|(rref, (e, _))| {
                let b = &spec.sources[&e.source];
                MatchRecord {
                    record_ref: rref.clone(),
                    source: e.source.clone(),
                    external_id: e.source_key.clone().unwrap_or_else(|| e.source_key_ref.clone()),
                    fields: read.iter().filter_map(|n| mapped_field(&e.fields, b, n).map(|v| (n.to_string(), v))).collect(),
                }
            })
            .collect();
        let cfg = match_cfg(et_name, spec);
        let parent_entity_type = spec.parent.as_ref().and_then(|p| ets.get(&p.entity_type).map(|ps| match_cfg(&p.entity_type, ps)));
        let m = sf_match::run_with(
            &MatchInput { entity_type: cfg, records, crosswalk: crosswalk.clone(), fuzzy: fuzzy.clone(), as_of: Some(r.cutoff.clone()), parent_entity_type },
            &RunOptions { entities: false },
        );
        // Logical ids whose key looks like another's (canonically equivalent or confusable):
        // possibly one entity spelled two ways, so neither identity is decisive.
        let mut ambiguous_lids: BTreeSet<String> = m.conflicts.iter().filter(|c| matches!(c.kind.as_str(), "confusable_key" | "canonically_equivalent_key")).map(|c| c.logical_id.clone()).collect();
        let mut unresolved = Vec::new();
        for (rref, a) in &m.assignments {
            if let Assignment::Ambiguous { candidates, .. } = a {
                ambiguous_lids.extend(candidates.iter().cloned());
            }
            if !matches!(a, Assignment::Matched { .. }) {
                unresolved.push((rref.clone(), a.clone()));
                let source = rref.split_once('\u{1f}').map_or(rref.as_str(), |(s, _)| s);
                unresolved_sources.entry(et_name.clone()).or_default().insert(source.to_string());
            }
        }
        // A record with no observation at the cutoff: its entity's state in that source at
        // the cutoff is unknown (created, updated or deleted around it), never proven absent.
        for (rref, a) in &m.assignments {
            if let Assignment::Matched { logical_id, .. } = a
                && !at_cutoff.contains(rref)
            {
                let source = rref.split_once('\u{1f}').map_or(rref.as_str(), |(s, _)| s);
                let u = unknown_at_cutoff.entry(logical_id.clone()).or_insert_with(|| UnknownAtCutoff {
                    entity_type: et_name.clone(),
                    parent: m.parents.get(logical_id).cloned(),
                    sources: BTreeSet::new(),
                    quarantined: BTreeSet::new(),
                });
                u.sources.insert(source.to_string());
            }
        }
        // A record with a quarantined record at or before the cutoff: the entity's state in
        // that source is unknown even when other records of it were accepted (a newer change
        // may be the quarantined one), so no comparison over that source is decisive.
        for rref in &quarantined_refs {
            if let Some(Assignment::Matched { logical_id, .. }) = m.assignments.get(rref) {
                let source = rref.split_once('\u{1f}').map_or(rref.as_str(), |(s, _)| s);
                let u = unknown_at_cutoff.entry(logical_id.clone()).or_insert_with(|| UnknownAtCutoff {
                    entity_type: et_name.clone(),
                    parent: m.parents.get(logical_id).cloned(),
                    sources: BTreeSet::new(),
                    quarantined: BTreeSet::new(),
                });
                u.sources.insert(source.to_string());
                u.quarantined.insert(source.to_string());
            }
        }
        for (i, b, rref, ph) in members {
            let e = &events[i];
            let (lid, ident) = match &m.assignments[&rref] {
                Assignment::Matched { logical_id, .. } => (logical_id.clone(), if ambiguous_lids.contains(logical_id) { "ambiguous" } else { "resolved" }),
                Assignment::Ambiguous { .. } => (format!("unresolved:{et_name}:{}:{}", e.source, e.source_key_ref), "ambiguous"),
                Assignment::Unmatched { .. } => (format!("unresolved:{et_name}:{}:{}", e.source, e.source_key_ref), "unmatched"),
            };
            let prev = identity.get(&lid).cloned();
            if prev.as_deref() != Some("ambiguous") {
                identity.insert(lid.clone(), ident.to_string());
            }
            if ph != Phase::AtCutoff {
                continue;
            }
            if let Assignment::Matched { logical_id, method } = &m.assignments[&rref]
                && r.include_events
            {
                links.push(identity_link(e, logical_id, method, &crosswalk, &r.cutoff));
            }
            placements.push(Placement { idx: i, entity_type: et_name, binding: b, lid });
        }
        for c in m.conflicts.iter().filter(|c| c.kind == "unresolved_parent") {
            for rref in &c.records {
                let source = rref.split_once('\u{1f}').map_or(rref.as_str(), |(s, _)| s);
                orphaned.entry(et_name.clone()).or_default().insert(source.to_string());
            }
        }
        parents.extend(m.parents.clone());
        matching.push(EntityTypeMatch { entity_type: et_name.clone(), stats: m.stats, conflicts: m.conflicts, review_queue: m.review_queue, unresolved, digest: m.digest });
    }
    // Events of no bound entity type (outbox rows, messages) are context for a focused graph.
    let focus_context: Vec<CanonicalEvent> = if r.focus.is_empty() {
        Vec::new()
    } else {
        let bound = |e: &CanonicalEvent| ets.values().any(|spec| spec.sources.get(&e.source).is_some_and(|b| b.entity_type == e.entity_type));
        events.iter().zip(&phases).filter(|(e, ph)| **ph == Phase::AtCutoff && !bound(e)).map(|(e, _)| CanonicalEvent { logical_entity_id: None, ..e.clone() }).collect()
    };
    let mut slots = Slots::new(events, &placements);
    if streaming {
        let input = ReconcileInput {
            rules: r.rules.clone(),
            cutoff: r.cutoff.clone(),
            entities: Vec::new(),
            completeness: r.completeness.clone(),
            previous: r.previous.clone(),
            include_matched: r.include_matched,
            unresolved: unresolved_sources,
            orphaned,
            unknown_at_cutoff,
        };
        let opts = ReconcileOptions { finding_scope: r.finding_scope.clone() };
        let (rec, entity_count) = reconcile_streaming(&input, &opts, &placements, &mut slots, &identity, &parents, r.output_path.as_deref())?;
        let digest = sha256_ref(&(matching.iter().map(|m| &m.digest).collect::<Vec<_>>(), &rec.digest));
        return Ok(PipelineOut { matching, parents, entity_count, event_count, views: None, events: None, case_inputs: None, identity: None, focus_truncated: false, digest, reconcile: rec });
    }
    // The input events move into their mapped form (no second copy of the input).
    let mapped_events: Vec<CanonicalEvent> = placements.iter().map(|p| slots.mapped(p)).collect();
    drop(slots);
    let projected = project_events(&mapped_events);
    let et_of: BTreeMap<&str, &str> = mapped_events.iter().filter_map(|e| e.logical_entity_id.as_deref().map(|l| (l, e.entity_type.as_str()))).collect();
    let views: Vec<EntityView> = projected
        .into_iter()
        .map(|(lid, sources)| EntityView {
            entity_type: et_of.get(lid.as_str()).map(|s| s.to_string()).unwrap_or_default(),
            identity: identity.get(&lid).cloned().unwrap_or_else(|| "resolved".into()),
            parent: parents.get(&lid).cloned(),
            logical_id: lid,
            sources,
        })
        .collect();
    // Without views, events or a focus in the output, the mapped events and the views are
    // only reconcile input: move them instead of keeping copies alive (peak memory, SF-NFR-01).
    let keep_events = r.include_events || !r.focus.is_empty();
    let mapped_events = if keep_events { mapped_events } else { Vec::new() };
    let entity_count = views.len();
    let (entities, views) = if r.include_views || !r.focus.is_empty() { (views.clone(), views) } else { (views, Vec::new()) };
    let mut case_inputs = r.include_views.then(|| CaseInputs { unresolved: unresolved_sources.clone(), orphaned: orphaned.clone(), unknown_at_cutoff: unknown_at_cutoff.clone() });
    let rec = reconcile_with(
        &ReconcileInput {
            rules: r.rules.clone(),
            cutoff: r.cutoff.clone(),
            entities,
            completeness: r.completeness.clone(),
            previous: r.previous.clone(),
            include_matched: r.include_matched,
            unresolved: unresolved_sources,
            orphaned,
            unknown_at_cutoff,
        },
        &ReconcileOptions { finding_scope: r.finding_scope.clone() },
    )?;
    let digest = sha256_ref(&(matching.iter().map(|m| &m.digest).collect::<Vec<_>>(), &rec.digest));
    let mut focus_truncated = false;
    let (views, mapped_events) = if r.focus.is_empty() {
        (views, mapped_events)
    } else {
        let (v, ev, cut) = focus_filter(&r.focus, views, mapped_events, focus_context, &parents);
        focus_truncated = cut;
        (v, ev)
    };
    let identity = r.include_events.then(|| {
        let kept: BTreeSet<(&str, &str)> = mapped_events.iter().map(|e| (e.source.as_str(), e.event_id.as_str())).collect();
        let mut l: Vec<sf_graph::IdentityLink> = links.into_iter().filter(|l| kept.contains(&(l.source.as_str(), l.event_id.as_str()))).collect();
        l.sort_by(|a, b| (&a.source, &a.event_id, &a.logical_id).cmp(&(&b.source, &b.event_id, &b.logical_id)));
        l.dedup();
        l
    });
    if let Some(ci) = case_inputs.as_mut()
        && !r.focus.is_empty()
    {
        let kept: BTreeSet<&str> = r.focus.iter().map(String::as_str).chain(views.iter().map(|v| v.logical_id.as_str())).collect();
        ci.unknown_at_cutoff.retain(|lid, u| kept.contains(lid.as_str()) || u.parent.as_deref().is_some_and(|p| kept.contains(p)));
    }
    let mut out = PipelineOut {
        matching,
        parents,
        entity_count,
        event_count,
        views: r.include_views.then_some(views),
        events: r.include_events.then_some(mapped_events),
        case_inputs,
        identity,
        focus_truncated,
        digest,
        reconcile: rec,
    };
    if let Some(p) = &r.output_path {
        let f = std::fs::File::create(p).map_err(|e| format!("output_path: {e}"))?;
        let mut w = BufWriter::new(f);
        for fnd in &out.reconcile.findings {
            serde_json::to_writer(&mut w, fnd).map_err(|e| e.to_string())?;
            w.write_all(b"\n").map_err(|e| e.to_string())?;
        }
        out.reconcile.findings.clear();
    }
    Ok(out)
}

/// Project and reconcile entity by entity in logical id order (the order of
/// [`project_events`] and [`sf_diff::reconcile::reconcile_with`]), moving each event out of
/// `slots` when its entity is reached. Findings go to `output_path` as they are decided, or
/// into the output. Returns the output and the number of entities.
fn reconcile_streaming(
    input: &ReconcileInput,
    opts: &ReconcileOptions,
    placements: &[Placement],
    slots: &mut Slots,
    identity: &BTreeMap<String, String>,
    parents: &BTreeMap<String, String>,
    output_path: Option<&str>,
) -> Result<(ReconcileOutput, usize), String> {
    let source_of = |pos: usize| slots.events[placements[pos].idx].as_ref().map(|e| e.source.clone()).unwrap_or_default();
    // (logical id, source) of each placement, then a stable sort: within a group the events
    // keep their mapped order, as `project_events` groups them.
    let keys: Vec<(&str, String)> = (0..placements.len()).map(|pos| (placements[pos].lid.as_str(), source_of(pos))).collect();
    let mut order: Vec<usize> = (0..placements.len()).collect();
    order.sort_by(|a, b| keys[*a].cmp(&keys[*b]));
    let mut writer = match output_path {
        Some(p) => Some(BufWriter::new(std::fs::File::create(p).map_err(|e| format!("output_path: {e}"))?)),
        None => None,
    };
    let mut collected: Vec<Finding> = Vec::new();
    let mut sink = |f: Finding| -> Result<(), String> {
        match writer.as_mut() {
            Some(w) => {
                serde_json::to_writer(&mut *w, &f).map_err(|e| e.to_string())?;
                w.write_all(b"\n").map_err(|e| e.to_string())
            }
            None => {
                collected.push(f);
                Ok(())
            }
        }
    };
    let mut rec = Reconciler::new(input, opts)?;
    let mut entities = 0;
    let mut i = 0;
    while i < order.len() {
        let lid = keys[order[i]].0;
        let mut sources: BTreeMap<String, SourceState> = BTreeMap::new();
        // The entity type of the entity's last mapped event (as `project_events` callers read it).
        let mut last = order[i];
        while i < order.len() && keys[order[i]].0 == lid {
            let src = &keys[order[i]].1;
            let mut group: Vec<CanonicalEvent> = Vec::new();
            while i < order.len() && keys[order[i]].0 == lid && &keys[order[i]].1 == src {
                last = last.max(order[i]);
                group.push(slots.mapped(&placements[order[i]]));
                i += 1;
            }
            sources.insert(src.clone(), project_group(group.iter().collect()));
        }
        let view = EntityView {
            entity_type: placements[last].entity_type.to_string(),
            identity: identity.get(lid).cloned().unwrap_or_else(|| "resolved".into()),
            parent: parents.get(lid).cloned(),
            logical_id: lid.to_string(),
            sources,
        };
        rec.entity(&view, &[], &mut sink)?;
        entities += 1;
    }
    let mut out = rec.finish(&mut sink)?;
    drop(sink);
    if let Some(mut w) = writer {
        w.flush().map_err(|e| format!("output_path: {e}"))?;
    }
    out.findings = collected;
    Ok((out, entities))
}

/// How an event was attached to its logical entity; for a crosswalk match, the validity of the
/// approved entry that applied at the cutoff (the graph checks it against the event time).
fn identity_link(e: &CanonicalEvent, logical_id: &str, method: &str, crosswalk: &[CrosswalkEntry], cutoff: &str) -> sf_graph::IdentityLink {
    let mut link = sf_graph::IdentityLink { source: e.source.clone(), event_id: e.event_id.clone(), logical_id: logical_id.to_string(), method: method.to_string(), valid_from: None, valid_to: None };
    if method == "crosswalk" {
        let external = e.source_key.clone().unwrap_or_else(|| e.source_key_ref.clone());
        let at = sf_canonical::parse_instant(cutoff);
        let covers = |x: &CrosswalkEntry| {
            let from = x.valid_from.as_deref().map(sf_canonical::parse_instant);
            let to = x.valid_to.as_deref().map(sf_canonical::parse_instant);
            match at {
                Some(t) => from.is_none_or(|f| f.is_some_and(|f| f <= t)) && to.is_none_or(|v| v.is_some_and(|v| t < v)),
                None => x.valid_to.is_none(),
            }
        };
        if let Some(x) = crosswalk.iter().find(|x| x.status == "approved" && x.source == e.source && x.external_id == external && x.logical_id == logical_id && covers(x)) {
            link.valid_from = x.valid_from.clone();
            link.valid_to = x.valid_to.clone();
        }
    }
    link
}

/// Upstream hops followed from retained events by causation/parent-span/producer refs
/// (matches the graph's default focus depth).
const FOCUS_UPSTREAM_HOPS: usize = 6;
/// Downstream hops followed from retained events (effects of the focus' causes: siblings
/// that share a failed upstream event, for graph-linked impact).
const FOCUS_DOWNSTREAM_HOPS: usize = 2;
/// Bound on the focused evidence; beyond it the investigation input is marked truncated.
const FOCUS_MAX_EVENTS: usize = 2000;

/// Restrict views/events to the focus logical ids, their parents/children, events linked by
/// correlation/trace/transaction refs, (bounded) the upstream events those retained events
/// name by causation, parent-span or producer (correlation) ref, so an observed cause is never
/// reported as unobserved, and (bounded) the downstream effects of the retained events.
/// `context` events (bound to no entity type) are retained only through such links.
/// Returns whether the bound cut the evidence.
fn focus_filter(
    focus: &[String],
    views: Vec<EntityView>,
    events: Vec<CanonicalEvent>,
    context: Vec<CanonicalEvent>,
    parents: &BTreeMap<String, String>,
) -> (Vec<EntityView>, Vec<CanonicalEvent>, bool) {
    let mut lids: BTreeSet<String> = focus.iter().cloned().collect();
    for (child, parent) in parents {
        if focus.contains(parent) {
            lids.insert(child.clone());
        }
        if focus.contains(child) {
            lids.insert(parent.clone());
        }
    }
    let events: Vec<CanonicalEvent> = events.into_iter().chain(context).collect();
    let mut links: BTreeSet<String> = BTreeSet::new();
    for e in &events {
        if e.logical_entity_id.as_ref().is_some_and(|l| lids.contains(l)) {
            for r in [&e.correlation_ref, &e.trace_ref, &e.transaction_ref].into_iter().flatten() {
                links.insert(r.clone());
            }
        }
    }
    let mut keep: Vec<bool> = events
        .iter()
        .map(|e| e.logical_entity_id.as_ref().is_some_and(|l| lids.contains(l)) || [&e.correlation_ref, &e.trace_ref, &e.transaction_ref].into_iter().flatten().any(|r| links.contains(r)))
        .collect();
    let mut by_source_id: BTreeMap<(&str, &str), Vec<usize>> = BTreeMap::new();
    for (i, e) in events.iter().enumerate() {
        by_source_id.entry((e.source.as_str(), e.event_id.as_str())).or_default().push(i);
    }
    let causes = sf_graph::CauseIndex::new(&events);
    let mut spans: BTreeMap<&str, Vec<usize>> = BTreeMap::new();
    for (i, e) in events.iter().enumerate() {
        if let Some(s) = &e.span_ref {
            spans.entry(s.as_str()).or_default().push(i);
        }
    }
    // Explicit upstream refs of each event; their inverse gives the effects.
    let ups: Vec<Vec<usize>> = events
        .iter()
        .map(|e| {
            let mut up: Vec<usize> = Vec::new();
            for c in [&e.causation_ref, &e.correlation_ref].into_iter().flatten() {
                for ce in causes.resolve(c).events {
                    up.extend(by_source_id.get(&(ce.source.as_str(), ce.event_id.as_str())).into_iter().flatten().copied());
                }
            }
            if let Some(p) = &e.parent_span_ref {
                up.extend(spans.get(p.as_str()).into_iter().flatten().copied());
            }
            up
        })
        .collect();
    let mut downs: Vec<Vec<usize>> = vec![vec![]; events.len()];
    for (j, up) in ups.iter().enumerate() {
        for i in up {
            downs[*i].push(j);
        }
    }
    let mut truncated = false;
    let mut kept = keep.iter().filter(|k| **k).count();
    let mut grow = |frontier: Vec<usize>, hops: usize, next_of: &[Vec<usize>], keep: &mut [bool]| {
        let mut frontier = frontier;
        for _ in 0..hops {
            let mut next = Vec::new();
            for i in frontier {
                for j in next_of[i].iter().copied() {
                    if !keep[j] {
                        if kept >= FOCUS_MAX_EVENTS {
                            truncated = true;
                            continue;
                        }
                        keep[j] = true;
                        kept += 1;
                        next.push(j);
                    }
                }
            }
            if next.is_empty() {
                break;
            }
            frontier = next;
        }
    };
    let seed: Vec<usize> = (0..events.len()).filter(|i| keep[*i]).collect();
    grow(seed, FOCUS_UPSTREAM_HOPS, &ups, &mut keep);
    let retained: Vec<usize> = (0..events.len()).filter(|i| keep[*i]).collect();
    grow(retained, FOCUS_DOWNSTREAM_HOPS, &downs, &mut keep);
    let events: Vec<CanonicalEvent> = events.into_iter().zip(keep).filter_map(|(e, k)| k.then_some(e)).collect();
    let views = views.into_iter().filter(|v| lids.contains(&v.logical_id)).collect();
    (views, events, truncated)
}
