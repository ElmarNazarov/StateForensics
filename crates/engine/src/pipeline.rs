//! Batch pipeline: canonical events → identity → projection → reconciliation (§8.3).

use serde::{Deserialize, Serialize};
use sf_canonical::{CanonicalEvent, Quarantine, RawRecord, RecordSchema, Value, sha256_ref};
use sf_diff::reconcile::{Completeness, EntityView, Finding, ReconcileInput, ReconcileOutput, reconcile};
use sf_diff::{RuleSpec, project_events};
use sf_match::{Assignment, CrosswalkEntry, EntityTypeCfg, FuzzyCfg, MatchInput, MatchRecord, ParentRef, SourceMapping};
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
    for (i, raw) in r.records.iter().enumerate() {
        match CanonicalEvent::from_raw(raw, &r.schema, r.salt.as_bytes()) {
            Ok(e) => {
                let cd = e.content_digest();
                if let Some(off) = &e.offset {
                    let k = (e.source.clone(), e.partition.clone(), off.clone());
                    match by_offset.get(&k) {
                        Some(prev) if prev != &cd => {
                            quarantined.push((i, Quarantine { reason: "offset_conflict".into(), field: Some("offset".into()), detail: None, raw_digest: sha256_ref(raw) }));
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
                        quarantined.push((i, Quarantine { reason: "event_id_conflict".into(), field: Some("event_id".into()), detail: None, raw_digest: sha256_ref(raw) }));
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
            Err(q) => quarantined.push((i, q)),
        }
    }
    NormalizeOut { input_digest: sha256_ref(&r.records), events, content_digests, indexes, quarantined, duplicates }
}

#[derive(Debug, Clone, Deserialize, Serialize)]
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
    #[serde(default = "yes")]
    pub include_matched: bool,
    #[serde(default)]
    pub include_views: bool,
    #[serde(default)]
    pub include_events: bool,
    /// When non-empty, returned events/views are limited to these logical ids plus events that
    /// share a correlation, trace or transaction reference with them (investigation focus).
    #[serde(default)]
    pub focus: Vec<String>,
    #[serde(default)]
    pub output_path: Option<String>,
}

fn yes() -> bool {
    true
}

#[derive(Debug, Deserialize, Default)]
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
    pub digest: String,
}

fn load_events(r: &PipelineReq) -> Result<Vec<CanonicalEvent>, String> {
    let mut ev = r.events.clone();
    if let Some(p) = &r.events_path {
        let f = std::fs::File::open(p).map_err(|e| format!("events_path: {e}"))?;
        for (n, line) in BufReader::new(f).lines().enumerate() {
            let line = line.map_err(|e| e.to_string())?;
            if line.trim().is_empty() {
                continue;
            }
            ev.push(serde_json::from_str(&line).map_err(|e| format!("events_path line {}: {e}", n + 1))?);
        }
    }
    Ok(ev)
}

pub fn map_fields(fields: &BTreeMap<String, Value>, b: &SourceBinding) -> BTreeMap<String, Value> {
    let mapped_sources: BTreeSet<&String> = b.field_map.values().collect();
    let mut out: BTreeMap<String, Value> = fields.iter().filter(|(k, _)| !mapped_sources.contains(k)).map(|(k, v)| (k.clone(), v.clone())).collect();
    for (logical, src) in &b.field_map {
        out.insert(logical.clone(), fields.get(src).cloned().unwrap_or(Value::Absent));
    }
    out
}

/// The state at the cutoff: an event whose event time lies after the cutoff plus the source's
/// clock uncertainty had not happened yet, so it is not projected (a later correction must not
/// hide a mismatch that existed at the cutoff). Events without an event time are kept: their
/// observed time is when they were read, not when the state changed.
fn as_of_cutoff(events: Vec<CanonicalEvent>, cutoff: &str, completeness: &BTreeMap<String, Completeness>) -> Result<Vec<CanonicalEvent>, String> {
    let parse = |s: &str| chrono::DateTime::parse_from_rfc3339(s).map(|d| d.with_timezone(&chrono::Utc));
    let cut = parse(cutoff).map_err(|e| format!("cutoff: {e}"))?;
    Ok(events
        .into_iter()
        .filter(|e| {
            let Some(t) = e.event_time.as_deref().and_then(|t| parse(t).ok()) else { return true };
            let unc = completeness.get(&e.source).map_or(0, |c| c.clock_uncertainty_ms);
            t <= cut + chrono::Duration::milliseconds(unc as i64)
        })
        .collect())
}

/// Crosswalk entries whose logical id has no `<entity type>:` prefix of a configured entity
/// type (the form accepted before crosswalks were scoped by entity type) are normalised to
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
    let events = as_of_cutoff(load_events(r)?, &r.cutoff, &r.completeness)?;
    let mut ets: BTreeMap<String, EntityTypeSpec> = BTreeMap::new();
    for (name, v) in &r.rules.entity_types {
        ets.insert(name.clone(), serde_json::from_value(v.clone()).map_err(|e| format!("entityTypes.{name}: {e}"))?);
    }
    let fuzzy = r.matching.as_ref().and_then(|m| m.fuzzy.clone());
    let crosswalk = normalise_crosswalk(&r.crosswalk, &ets);
    let mut mapped_events: Vec<CanonicalEvent> = Vec::new();
    let mut identity: BTreeMap<String, String> = BTreeMap::new();
    let mut parents: BTreeMap<String, String> = BTreeMap::new();
    let mut matching = Vec::new();
    // Entity type → sources with records whose identity is unresolved (unmatched or ambiguous).
    // Such a record could be the counterpart of any entity, so absence from that source is not proof.
    let mut unresolved_sources: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    // Child entity type → sources with children whose parent ref is unresolved (attached to no parent).
    let mut orphaned: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    for (et_name, spec) in &ets {
        // One match record per (source, source key): latest event is representative.
        let mut reps: BTreeMap<String, &CanonicalEvent> = BTreeMap::new();
        let mut members: Vec<(&CanonicalEvent, &SourceBinding, String)> = Vec::new();
        for e in &events {
            let Some(b) = spec.sources.get(&e.source) else { continue };
            if e.entity_type != b.entity_type {
                continue;
            }
            let rref = format!("{}\u{1f}{}", e.source, e.source_key.clone().unwrap_or_else(|| e.source_key_ref.clone()));
            let newer = reps.get(&rref).is_none_or(|cur| (e.event_time.as_ref().unwrap_or(&e.observed_time), &e.offset) >= (cur.event_time.as_ref().unwrap_or(&cur.observed_time), &cur.offset));
            if newer {
                reps.insert(rref.clone(), e);
            }
            members.push((e, b, rref));
        }
        let records: Vec<MatchRecord> = reps
            .iter()
            .map(|(rref, e)| MatchRecord {
                record_ref: rref.clone(),
                source: e.source.clone(),
                external_id: e.source_key.clone().unwrap_or_else(|| e.source_key_ref.clone()),
                fields: map_fields(&e.fields, &spec.sources[&e.source]),
            })
            .collect();
        let cfg = match_cfg(et_name, spec);
        let parent_entity_type = spec.parent.as_ref().and_then(|p| ets.get(&p.entity_type).map(|ps| match_cfg(&p.entity_type, ps)));
        let m = sf_match::run(&MatchInput { entity_type: cfg, records, crosswalk: crosswalk.clone(), fuzzy: fuzzy.clone(), as_of: Some(r.cutoff.clone()), parent_entity_type });
        let mut ambiguous_lids: BTreeSet<String> = BTreeSet::new();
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
        for (e, b, rref) in members {
            let (lid, ident) = match &m.assignments[&rref] {
                Assignment::Matched { logical_id, .. } => (logical_id.clone(), if ambiguous_lids.contains(logical_id) { "ambiguous" } else { "resolved" }),
                Assignment::Ambiguous { .. } => (format!("unresolved:{et_name}:{}:{}", e.source, e.source_key_ref), "ambiguous"),
                Assignment::Unmatched { .. } => (format!("unresolved:{et_name}:{}:{}", e.source, e.source_key_ref), "unmatched"),
            };
            let prev = identity.get(&lid).cloned();
            if prev.as_deref() != Some("ambiguous") {
                identity.insert(lid.clone(), ident.to_string());
            }
            let mut me = e.clone();
            me.fields = map_fields(&e.fields, b);
            me.entity_type = et_name.clone();
            me.logical_entity_id = Some(lid);
            mapped_events.push(me);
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
    let rec = reconcile(&ReconcileInput {
        rules: r.rules.clone(),
        cutoff: r.cutoff.clone(),
        entities: views.clone(),
        completeness: r.completeness.clone(),
        previous: r.previous.clone(),
        include_matched: r.include_matched,
        unresolved: unresolved_sources,
        orphaned,
    })?;
    let digest = sha256_ref(&(matching.iter().map(|m| &m.digest).collect::<Vec<_>>(), &rec.digest));
    let entity_count = views.len();
    let (views, mapped_events) = if r.focus.is_empty() { (views, mapped_events) } else { focus_filter(&r.focus, views, mapped_events, &parents) };
    let mut out =
        PipelineOut { matching, parents, entity_count, event_count: events.len(), views: r.include_views.then_some(views), events: r.include_events.then_some(mapped_events), digest, reconcile: rec };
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

/// Upstream hops followed from retained events by causation/parent-span refs (matches the
/// graph's default focus depth).
const FOCUS_UPSTREAM_HOPS: usize = 6;

/// Restrict views/events to the focus logical ids, their parents/children, events linked by
/// correlation/trace/transaction refs, and (bounded) the upstream events those retained events
/// name by causation or parent-span ref, so an observed cause is never reported as unobserved
/// (bounded investigation input).
fn focus_filter(focus: &[String], views: Vec<EntityView>, events: Vec<CanonicalEvent>, parents: &BTreeMap<String, String>) -> (Vec<EntityView>, Vec<CanonicalEvent>) {
    let mut lids: BTreeSet<String> = focus.iter().cloned().collect();
    for (child, parent) in parents {
        if focus.contains(parent) {
            lids.insert(child.clone());
        }
        if focus.contains(child) {
            lids.insert(parent.clone());
        }
    }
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
    let mut frontier: Vec<usize> = (0..events.len()).filter(|i| keep[*i]).collect();
    for _ in 0..FOCUS_UPSTREAM_HOPS {
        let mut next = Vec::new();
        for i in frontier {
            let e = &events[i];
            let mut up: Vec<usize> = Vec::new();
            if let Some(c) = &e.causation_ref {
                for ce in causes.resolve(c).events {
                    up.extend(by_source_id.get(&(ce.source.as_str(), ce.event_id.as_str())).into_iter().flatten().copied());
                }
            }
            if let Some(p) = &e.parent_span_ref {
                up.extend(spans.get(p.as_str()).into_iter().flatten().copied());
            }
            for j in up {
                if !keep[j] {
                    keep[j] = true;
                    next.push(j);
                }
            }
        }
        if next.is_empty() {
            break;
        }
        frontier = next;
    }
    let events: Vec<CanonicalEvent> = events.into_iter().zip(keep).filter_map(|(e, k)| k.then_some(e)).collect();
    let views = views.into_iter().filter(|v| lids.contains(&v.logical_id)).collect();
    (views, events)
}
