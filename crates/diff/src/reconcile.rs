//! Deterministic reconciliation (§8.3). Classification order follows the spec pseudo code:
//! identity → rule approval → completeness/window → comparison.

use crate::dsl::{ChildView, Ctx, Ev, Refs, Unknown, collect_refs, eval};
use crate::project::{EvidenceRef, SourceState};
use crate::rules::{Invariant, RuleSpec};
use chrono::{DateTime, Duration, Utc};
use serde::{Deserialize, Serialize};
use sf_canonical::{CanonicalSeqHasher, Value, sha256_hex, sha256_ref};
use std::cell::RefCell;
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize, Hash)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum Category {
    Matched,
    PendingWindow,
    ConfirmedMismatch,
    PossibleMismatch,
    AmbiguousIdentity,
    SourceGap,
    ExpectedDifference,
    UnknownRule,
    InfraError,
}

impl Category {
    pub fn status(self) -> &'static str {
        match self {
            Category::Matched => "observed",
            Category::PendingWindow => "pending",
            Category::ConfirmedMismatch => "confirmed",
            Category::PossibleMismatch => "review",
            Category::AmbiguousIdentity => "ambiguous",
            Category::SourceGap | Category::UnknownRule | Category::InfraError => "unknown",
            Category::ExpectedDifference => "expected",
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, Default)]
#[serde(rename_all = "snake_case")]
pub enum CompletenessStatus {
    /// Declared complete at the snapshot boundary.
    Complete,
    /// Reliable completion up to `watermark` (provider-offered).
    Watermark,
    /// Heuristic event-time watermark: annotated, never proof of absence.
    Heuristic,
    Partial,
    Gap,
    Unavailable,
    #[default]
    Unknown,
    /// The latest read failed for an infrastructure reason (network, authentication,
    /// timeout): not a data gap. Never decisive; yields INFRA_ERROR instead of SOURCE_GAP.
    InfraError,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Completeness {
    pub status: CompletenessStatus,
    #[serde(default)]
    pub watermark: Option<String>,
    #[serde(default)]
    pub clock_uncertainty_ms: u64,
    #[serde(default)]
    pub note: Option<String>,
    /// Boundary of the complete read the `complete` status rests on (ADR-0004): a snapshot
    /// is complete only as of this instant, so the comparable cutoff is at most `as_of`.
    #[serde(default)]
    pub as_of: Option<String>,
    /// Declared allowed lateness of the source: subtracted from every completeness bound.
    #[serde(default)]
    pub allowed_late_ms: u64,
    /// Source entity type → completeness of that type alone (gaps scoped to one entity type,
    /// e.g. quarantined records of a known type). Applies to rules reading that type.
    #[serde(default, skip_serializing_if = "BTreeMap::is_empty")]
    pub by_entity_type: BTreeMap<String, Completeness>,
    /// Offset gaps behind a `gap` status (lost offsets, or a change missing inside a CDC
    /// transaction): changes hidden in a partition before offset `to`.
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub offset_gaps: Vec<OffsetGap>,
    /// Completeness of the source apart from `offset_gaps`: applies to an entity whose last
    /// observed change in every gapped partition is at or after the gap (the gap can only hide
    /// older changes of it).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub beyond_gaps: Option<Box<Completeness>>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq, Eq)]
pub struct OffsetGap {
    pub partition: String,
    #[serde(default)]
    pub from: String,
    pub to: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct EntityView {
    pub logical_id: String,
    pub entity_type: String,
    /// resolved | ambiguous | unmatched
    pub identity: String,
    #[serde(default)]
    pub parent: Option<String>,
    pub sources: BTreeMap<String, SourceState>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Occurrence {
    pub cutoff: String,
    pub evidence_digest: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Finding {
    pub finding_id: String,
    pub signature: String,
    pub category: Category,
    pub status: String,
    pub logical_id: String,
    pub entity_type: String,
    pub rule_id: String,
    pub rule_version: u32,
    pub authority: Option<String>,
    pub authority_version: Option<u32>,
    pub expected: Option<Value>,
    pub actual: Option<Value>,
    pub severity: String,
    pub cutoff: String,
    pub comparable_cutoff: Option<String>,
    pub revision: u32,
    pub supersedes: Option<String>,
    pub reason: String,
    pub unknowns: Vec<Unknown>,
    pub occurrences: Vec<Occurrence>,
    pub evidence: Vec<EvidenceRef>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ReconcileInput {
    pub rules: RuleSpec,
    /// Evaluation instant (RFC 3339) — explicit so the same input gives the same output.
    pub cutoff: String,
    pub entities: Vec<EntityView>,
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
    /// Latest revision of previously reported findings (for late-event revisions).
    #[serde(default)]
    pub previous: Vec<Finding>,
    /// Emit MATCHED findings too (default true; large batch runs may only count them).
    #[serde(default = "yes")]
    pub include_matched: bool,
    /// Entity type → sources that have records whose identity is unresolved in this run
    /// (unmatched or ambiguous). Absence of a record from such a source is never proven.
    #[serde(default)]
    pub unresolved: BTreeMap<String, BTreeSet<String>>,
    /// Child entity type → sources with children whose parent ref could not be resolved. Such
    /// a child is attached to no parent, so an aggregate over that child source may miss it.
    #[serde(default)]
    pub orphaned: BTreeMap<String, BTreeSet<String>>,
    /// Logical id → sources whose records of that entity have no observation at the cutoff
    /// (observed only after it, or deleted at an unknown time after it). The entity's state in
    /// those sources at the cutoff is unknown: absence there is never proof.
    #[serde(default)]
    pub unknown_at_cutoff: BTreeMap<String, UnknownAtCutoff>,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct UnknownAtCutoff {
    pub entity_type: String,
    #[serde(default)]
    pub parent: Option<String>,
    pub sources: BTreeSet<String>,
    /// Sources (a subset of `sources`) where a record of the entity observed at or before the
    /// cutoff was quarantined: the entity's state there is unknown even when other records of
    /// it were accepted, so no comparison over that source is decisive.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub quarantined: BTreeSet<String>,
}

fn yes() -> bool {
    true
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Summary {
    pub entities: usize,
    pub evaluations: usize,
    pub not_applicable: usize,
    pub by_category: BTreeMap<Category, usize>,
    /// (rule id, category) → affected logical entity count (impact scope, SF-FR-24).
    pub impact: BTreeMap<String, usize>,
    pub incomplete_sources: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ReconcileOutput {
    pub findings: Vec<Finding>,
    pub superseded: Vec<String>,
    pub summary: Summary,
    /// Result digest (SF-NFR-05): over every evaluated outcome (entity type, logical id, rule
    /// id and version, signature, category) in evaluation order. It does not depend on the
    /// earlier findings passed in, on revision numbers, on `include_matched` or on evidence
    /// delivery metadata, so the same views, rules, cutoff and completeness give the same
    /// digest in a fresh store and in one with a long history.
    pub digest: String,
    /// Revision linkage of this run, kept apart from the result digest: (finding id,
    /// revision, supersedes) of every emitted finding.
    #[serde(default)]
    pub lineage_digest: String,
    /// Digest of the earlier findings passed in (finding id, signature), for replay.
    #[serde(default)]
    pub previous_digest: String,
}

/// Run options besides the evaluated input.
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct ReconcileOptions {
    /// Finding chain scope (the control plane passes the rule set name, or the name and the
    /// cutoff for a historical run). Finding ids are keyed by (scope, logical id, rule id), so
    /// two rule sets that share an invariant id, or a historical run, never share or revise a
    /// chain. Empty: the unscoped key used before scopes existed.
    #[serde(default)]
    pub finding_scope: String,
}

fn parse_t(s: &str) -> Option<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(s).ok().map(|d| d.with_timezone(&Utc))
}

fn fmt_t(t: DateTime<Utc>) -> String {
    t.to_rfc3339_opts(chrono::SecondsFormat::Millis, true)
}

enum Coverage {
    Ok { comparable: DateTime<Utc> },
    Gap { sources: Vec<String> },
}

/// The entity type a source's records have for logical entity type `et` (rules
/// `entityTypes.<et>.sources.<source>.entityType`, default `et`).
fn source_entity_type(rules: &RuleSpec, et: &str, source: &str) -> String {
    rules.entity_types.get(et).and_then(|v| v.get("sources")?.get(source)?.get("entityType")?.as_str()).unwrap_or(et).to_string()
}

/// Comparable cutoff over every source the rule reads (ADR-0004): the minimum of the cutoff
/// and each bounded source's bound (`as_of` of a complete read, or the provider watermark),
/// each lowered by the source's clock uncertainty and allowed lateness. Gaps scoped to an
/// entity type the rule reads from a source (`by_entity_type`) count as that source's gap.
///
/// `own`: the evaluated entity's own source states. A source gapped only by offset gaps
/// (`offset_gaps` with a `beyond_gaps` completeness) is read with `beyond_gaps` for an entity
/// that has a change at or after the end of every gap of each gapped partition: the gaps can
/// only hide older changes of it. Child aggregates get no such relief.
fn coverage(p: &Prepared, input: &ReconcileInput, cutoff: DateTime<Utc>, own: Option<&BTreeMap<String, SourceState>>) -> Coverage {
    let mut comparable = cutoff;
    let mut gaps = Vec::new();
    for s in &p.sources {
        let Some(declared) = input.completeness.get(s) else {
            gaps.push(s.clone());
            continue;
        };
        let relieved = beyond_offset_gaps(declared, own.and_then(|o| o.get(s))).filter(|_| !p.children.iter().any(|(_, cs)| cs == s));
        let base = relieved.as_ref().unwrap_or(declared);
        let mut checks = vec![base];
        if !base.by_entity_type.is_empty() {
            let mut ets = BTreeSet::from([source_entity_type(&input.rules, &p.inv.entity_type, s)]);
            ets.extend(p.children.iter().filter(|(_, cs)| cs == s).map(|(cet, _)| source_entity_type(&input.rules, cet, s)));
            checks.extend(ets.iter().filter_map(|et| base.by_entity_type.get(et)));
        }
        let mut gapped = false;
        for c in checks {
            let slack = Duration::milliseconds((c.clock_uncertainty_ms.max(base.clock_uncertainty_ms) + c.allowed_late_ms.max(base.allowed_late_ms)) as i64);
            match c.status {
                CompletenessStatus::Complete => match c.as_of.as_deref().map(parse_t) {
                    None => {}
                    Some(Some(t)) => comparable = comparable.min(t - slack),
                    Some(None) => gapped = true,
                },
                CompletenessStatus::Watermark => match c.watermark.as_deref().and_then(parse_t) {
                    Some(w) => comparable = comparable.min(w - slack),
                    None => gapped = true,
                },
                _ => gapped = true,
            }
        }
        if gapped {
            gaps.push(s.clone());
        }
    }
    if gaps.is_empty() { Coverage::Ok { comparable } } else { Coverage::Gap { sources: gaps } }
}

/// The completeness of a source gapped only by offset gaps, for an entity whose state there
/// has an observed change at or after the end of every gap (offset >= `to` in its partition).
fn beyond_offset_gaps(c: &Completeness, st: Option<&SourceState>) -> Option<Completeness> {
    let beyond = c.beyond_gaps.as_deref()?;
    let st = st?;
    if c.status != CompletenessStatus::Gap || c.offset_gaps.is_empty() {
        return None;
    }
    let covered = |g: &OffsetGap| {
        let Ok(to) = g.to.parse::<u128>() else { return false };
        st.evidence.iter().any(|e| e.partition == g.partition && e.offset.as_deref().and_then(|o| o.parse::<u128>().ok()).is_some_and(|o| o >= to))
    };
    if !c.offset_gaps.iter().all(covered) {
        return None;
    }
    Some(Completeness {
        status: beyond.status.clone(),
        watermark: beyond.watermark.clone(),
        as_of: beyond.as_of.clone(),
        offset_gaps: vec![],
        beyond_gaps: None,
        note: Some(format!("offset gaps precede the entity's last change: {}", c.note.as_deref().unwrap_or("gap"))),
        ..c.clone()
    })
}

/// Every source behind a coverage gap failed its latest read for infrastructure reasons.
fn infra_only(sources: &[String], input: &ReconcileInput) -> bool {
    !sources.is_empty() && sources.iter().all(|s| input.completeness.get(s).is_some_and(|c| c.status == CompletenessStatus::InfraError))
}

/// [`evaluate`], with a SOURCE_GAP that rests only on failed reads (infrastructure errors)
/// reported as INFRA_ERROR: an infrastructure failure is not a data gap (§7).
fn evaluate_with_infra(p: &Prepared, view: &EntityView, children: &[ChildView], input: &ReconcileInput, cutoff: DateTime<Utc>, later: &Later) -> Option<Outcome> {
    let mut o = evaluate(p, view, children, input, cutoff, later)?;
    if o.category == Category::SourceGap
        && let Coverage::Gap { sources } = coverage(p, input, cutoff, Some(&view.sources))
        && infra_only(&sources, input)
    {
        o.category = Category::InfraError;
        o.reason = format!("latest read failed (infrastructure error) for {}: {}", sources.join(","), o.reason);
    }
    Some(o)
}

fn invariant_refs(inv: &Invariant) -> Refs {
    let mut r = Refs::default();
    collect_refs(&inv.statement, &mut r);
    for e in [&inv.precondition, &inv.expected_difference].into_iter().flatten() {
        collect_refs(e, &mut r);
    }
    r
}

/// Every source an invariant can read: `requires`, sources named by the statement,
/// precondition and expected difference (fields and child aggregates), and the sources of
/// approved authorities for the fields it consults. Completeness and the lag window are
/// computed over this set, so a source read but not listed in `requires` cannot make a
/// missing record look proven absent.
///
/// Static view (rule validation, no cutoff): authorities with an open-ended validity window.
/// A bounded authority is only read at cutoffs inside its window, where
/// [`referenced_sources_at`] adds its source.
pub fn referenced_sources(inv: &Invariant, rules: &RuleSpec) -> BTreeSet<String> {
    referenced_sources_with(inv, rules, |a| a.valid_to.is_none() && a.valid_from.as_deref().is_none_or(|f| sf_canonical::parse_instant(f).is_some()))
}

/// Sources an invariant can read at `cutoff`: authorities not valid at the cutoff are never
/// consulted, so an expired authority's (possibly retired) source does not gate the result.
pub fn referenced_sources_at(inv: &Invariant, rules: &RuleSpec, cutoff: DateTime<Utc>) -> BTreeSet<String> {
    referenced_sources_with(inv, rules, |a| crate::dsl::authority_valid_at(a, cutoff))
}

fn referenced_sources_with(inv: &Invariant, rules: &RuleSpec, valid: impl Fn(&crate::rules::Authority) -> bool) -> BTreeSet<String> {
    let r = invariant_refs(inv);
    let mut out: BTreeSet<String> = inv.requires.iter().cloned().collect();
    out.extend(r.sources);
    for a in rules.authorities.iter().filter(|a| a.entity_type == inv.entity_type && a.status == "approved" && r.authorities.contains(&a.field) && valid(a)) {
        out.insert(a.source.clone());
    }
    out
}

/// An invariant prepared once per run: the sources it reads and the child references it aggregates.
struct Prepared<'a> {
    inv: &'a Invariant,
    sources: BTreeSet<String>,
    children: BTreeSet<(String, String)>,
}

/// One invariant per id: the highest approved version, else the highest version. Finding
/// identity is (logical id, rule id), so evaluating two versions of one id would make their
/// findings supersede each other on every run.
fn select_invariants(rules: &RuleSpec) -> Vec<&Invariant> {
    let mut by_id: BTreeMap<&str, &Invariant> = BTreeMap::new();
    for inv in &rules.invariants {
        let rank = |i: &Invariant| (i.status == "approved", i.version);
        match by_id.get(inv.id.as_str()) {
            Some(cur) if rank(cur) >= rank(inv) => {}
            _ => {
                by_id.insert(inv.id.as_str(), inv);
            }
        }
    }
    by_id.into_values().collect()
}

fn finding_key(scope: &str, lid: &str, rule: &str) -> String {
    let material = if scope.is_empty() { format!("{lid}\u{1f}{rule}") } else { format!("{scope}\u{1e}{lid}\u{1f}{rule}") };
    sha256_hex(material.as_bytes())[..20].to_string()
}

fn finding_id(key: &str, revision: u32) -> String {
    format!("f-{key}-r{revision}")
}

/// Revision, supersedes and occurrences of a finding with signature `sig` given the earlier
/// finding of its chain. Unchanged signature: same revision, an occurrence is added only for
/// new evidence. Changed signature, or an earlier finding keyed in another scope (re-keyed
/// chain): a new revision that supersedes it.
fn next_revision(prior: Option<&&Finding>, key: &str, sig: &str, occ: Occurrence, superseded: &mut Vec<String>) -> (u32, Option<String>, Vec<Occurrence>) {
    let (revision, supersedes, mut occurrences) = match prior {
        Some(pf) if pf.signature == sig && pf.finding_id == finding_id(key, pf.revision) => (pf.revision, pf.supersedes.clone(), pf.occurrences.clone()),
        Some(pf) => {
            superseded.push(pf.finding_id.clone());
            (pf.revision + 1, Some(pf.finding_id.clone()), vec![])
        }
        None => (1, None, vec![]),
    };
    if occurrences.last().is_none_or(|l| l.evidence_digest != occ.evidence_digest) {
        occurrences.push(occ);
    }
    (revision, supersedes, occurrences)
}

struct Outcome {
    category: Category,
    reason: String,
    expected: Option<Value>,
    actual: Option<Value>,
    unknowns: Vec<Unknown>,
    authority: Option<(String, u32)>,
    comparable: Option<DateTime<Utc>>,
    /// The invariant does not apply; emitted only to close an earlier finding.
    not_applicable: bool,
}

fn side_values(inv: &Invariant, ctx: &Ctx) -> (Option<Value>, Option<Value>) {
    if let crate::dsl::Expr::Op { args, .. } = &inv.statement
        && args.len() >= 2
    {
        let v = |e| match eval(e, ctx) {
            Ev::Val(v, _) => Some(v),
            Ev::Bool(b) => Some(Value::Bool { v: b }),
            Ev::Unknown(_) => None,
        };
        // Convention: args[0] observed side, args[1] expected (authoritative) side.
        return (v(&args[1]), v(&args[0]));
    }
    (None, None)
}

/// (entity type, source) pairs of one entity and its children whose state at the cutoff is
/// unknown (see [`ReconcileInput::unknown_at_cutoff`]): all of them, and those where a record
/// was quarantined.
#[derive(Default)]
struct Later {
    all: BTreeSet<(String, String)>,
    quarantined: BTreeSet<(String, String)>,
}

impl Later {
    fn contains(&self, pair: &(String, String)) -> bool {
        self.all.contains(pair)
    }
}

/// `later`: (entity type, source) pairs of this entity and its children whose state at the
/// cutoff is unknown (see [`ReconcileInput::unknown_at_cutoff`]).
fn evaluate(p: &Prepared, view: &EntityView, children: &[ChildView], input: &ReconcileInput, cutoff: DateTime<Utc>, later: &Later) -> Option<Outcome> {
    let inv = p.inv;
    let base = |category, reason: &str| Outcome { category, reason: reason.into(), expected: None, actual: None, unknowns: vec![], authority: None, comparable: None, not_applicable: false };
    if view.identity != "resolved" {
        return Some(base(Category::AmbiguousIdentity, &format!("identity {}", view.identity)));
    }
    if inv.status != "approved" {
        return Some(base(Category::UnknownRule, &format!("invariant status '{}' is not approved", inv.status)));
    }
    // Completeness before comparison (§8.3): a record of this entity (or of a child the rule
    // aggregates) was quarantined in a source the rule reads, so the entity's state there is
    // unknown. An older accepted value is not decisive, whether it agrees or not.
    let reads = |(et, s): &(String, String)| (et == &view.entity_type && p.sources.contains(s)) || p.children.contains(&(et.clone(), s.clone()));
    if let Some((et, s)) = later.quarantined.iter().find(|pair| reads(pair)) {
        return Some(base(Category::SourceGap, &format!("a {et} record of this entity in {s} observed by the cutoff was quarantined; its state in {s} at the cutoff is unknown")));
    }
    let tol = match inv.tolerance.abs.as_deref().map(sf_canonical::parse_decimal_exact) {
        None => None,
        Some(Some(d)) if !d.is_sign_negative() => Some(d),
        Some(_) => return Some(base(Category::UnknownRule, "invalid tolerance")),
    };
    if inv.tolerance.scale.is_some_and(|dp| dp > 28) {
        return Some(base(Category::UnknownRule, "invalid tolerance scale (0..=28)"));
    }
    let ctx = Ctx {
        logical_id: &view.logical_id,
        entity_type: &view.entity_type,
        sources: &view.sources,
        children,
        rules: &input.rules,
        tolerance: tol,
        scale: inv.tolerance.scale,
        cutoff,
        used_authority: RefCell::new(None),
        absences: RefCell::new(BTreeSet::new()),
        unresolved_children: RefCell::new(BTreeSet::new()),
    };
    let cov = coverage(p, input, cutoff, Some(&view.sources));
    let comparable = match &cov {
        Coverage::Ok { comparable } => Some(*comparable),
        Coverage::Gap { .. } => None,
    };
    // Window: latest change among every source the rule reads (own and aggregated children)
    // plus the allowed lag must lie before the comparable cutoff.
    let own = p.sources.iter().filter_map(|s| view.sources.get(s));
    let kids = children.iter().flat_map(|c| p.children.iter().filter(|(et, _)| et == c.entity_type).filter_map(|(_, s)| c.sources.get(s)));
    let latest_change = own.chain(kids).filter_map(|s| s.last_change.as_deref().and_then(parse_t)).max();
    let window_open = match (comparable, latest_change) {
        (Some(c), Some(t)) => t + Duration::seconds(inv.lag_seconds as i64) > c,
        (Some(_), None) => false,
        (None, _) => true,
    };
    let unresolved = |et: &str, src: &str| input.unresolved.get(et).is_some_and(|s| s.contains(src));
    // A result that rests on records being absent is only decisive when the source is
    // complete, has no records with unresolved identity, and the lag window has passed.
    let absence_block = |absences: &BTreeSet<(String, String)>| -> Option<(Category, String)> {
        if absences.is_empty() {
            return None;
        }
        if let Coverage::Gap { sources } = &cov {
            return Some((Category::SourceGap, format!("result relies on absent records but sources incomplete: {}", sources.join(","))));
        }
        if let Some((et, s)) = absences.iter().find(|a| later.contains(a)) {
            return Some((Category::SourceGap, format!("result relies on absent {et} records in {s}, but they are observed only after the cutoff (state at the cutoff unknown)")));
        }
        if let Some((et, s)) = absences.iter().find(|(et, s)| unresolved(et, s)) {
            return Some((Category::AmbiguousIdentity, format!("result relies on absent {et} records in {s}, which has records with unresolved identity")));
        }
        if let Some((et, s)) = absences.iter().find(|(et, s)| input.orphaned.get(et).is_some_and(|x| x.contains(s))) {
            return Some((Category::AmbiguousIdentity, format!("result relies on the {et} records in {s}, some of which have an unresolved parent")));
        }
        if window_open {
            return Some((Category::PendingWindow, format!("result relies on absent records within allowed lag of {}s", inv.lag_seconds)));
        }
        None
    };
    // Completeness and window before any classification that rests on present values (§8.3):
    // values that agree, or a precondition that does not hold, in a gapped or stale source or
    // inside the lag window prove nothing, so neither MATCHED nor "not applicable" is decided.
    let incomplete = || -> Option<(Category, String)> {
        if let Coverage::Gap { sources } = &cov {
            return Some((Category::SourceGap, format!("sources incomplete: {}", sources.join(","))));
        }
        window_open.then(|| (Category::PendingWindow, format!("within allowed lag of {}s (comparable cutoff before the latest change plus lag)", inv.lag_seconds)))
    };
    let doubt = |ids: &BTreeSet<String>| format!("aggregated children with unresolved identity: {}", ids.iter().cloned().collect::<Vec<_>>().join(","));
    let mut pre_absences = BTreeSet::new();
    if let Some(pre) = &inv.precondition {
        let r = eval(pre, &ctx);
        pre_absences = std::mem::take(&mut *ctx.absences.borrow_mut());
        let doubts = std::mem::take(&mut *ctx.unresolved_children.borrow_mut());
        if !doubts.is_empty() {
            return Some(base(Category::AmbiguousIdentity, &doubt(&doubts)));
        }
        let blocked = |cat: Category, reason: String, unknowns: Vec<Unknown>| Outcome {
            unknowns,
            comparable: if cat == Category::SourceGap { None } else { comparable },
            ..base(cat, &format!("precondition: {reason}"))
        };
        match r {
            Ev::Bool(true) => {}
            Ev::Bool(false) => {
                return absence_block(&pre_absences).or_else(incomplete).map(|(c, reason)| blocked(c, reason, vec![]));
            }
            // A precondition reading a record that is not there: not applicable only when the
            // absence is proven (complete source, no unresolved identities, window passed).
            Ev::Unknown(Unknown::MissingRecord { source }) => {
                let mut a = pre_absences.clone();
                a.insert((view.entity_type.clone(), source.clone()));
                return absence_block(&a).map(|(c, reason)| blocked(c, reason, vec![Unknown::MissingRecord { source }]));
            }
            Ev::Unknown(u @ Unknown::UnorderedChanges { .. }) => {
                return Some(Outcome { unknowns: vec![u], ..base(Category::SourceGap, "precondition: the order of the latest changes it reads is not observable (overlapping clock uncertainty)") });
            }
            Ev::Unknown(u) => {
                let mut o = base(Category::UnknownRule, "precondition undecidable");
                o.unknowns.push(u);
                return Some(o);
            }
            Ev::Val(..) => return Some(base(Category::UnknownRule, "precondition is not boolean")),
        }
    }
    let (expected, actual) = side_values(inv, &ctx);
    let stmt = eval(&inv.statement, &ctx);
    let mut absences = std::mem::take(&mut *ctx.absences.borrow_mut());
    absences.extend(pre_absences);
    let doubts = std::mem::take(&mut *ctx.unresolved_children.borrow_mut());
    let authority = ctx.used_authority.borrow().clone();
    let mk = |category, reason: String, unknowns: Vec<Unknown>, comparable| Outcome {
        category,
        reason,
        expected: expected.clone(),
        actual: actual.clone(),
        unknowns,
        authority: authority.clone(),
        comparable,
        not_applicable: false,
    };
    if !doubts.is_empty() {
        return Some(mk(Category::AmbiguousIdentity, doubt(&doubts), vec![], comparable));
    }
    let blocked = |(cat, reason): (Category, String), unknowns: Vec<Unknown>| mk(cat, reason, unknowns, if cat == Category::SourceGap { None } else { comparable });
    match stmt {
        Ev::Bool(true) => match absence_block(&absences).or_else(incomplete) {
            Some(b) => Some(blocked(b, vec![])),
            None => Some(mk(Category::Matched, "invariant holds".into(), vec![], comparable)),
        },
        Ev::Bool(false) => match cov {
            Coverage::Gap { sources } => Some(mk(Category::SourceGap, format!("sources incomplete: {}", sources.join(",")), vec![], None)),
            Coverage::Ok { .. } => match absence_block(&absences) {
                Some(b) => Some(blocked(b, vec![])),
                None if window_open => Some(mk(Category::PendingWindow, format!("within allowed lag of {}s", inv.lag_seconds), vec![], comparable)),
                None => match &inv.expected_difference {
                    Some(ed) if eval(ed, &ctx) == Ev::Bool(true) => Some(mk(Category::ExpectedDifference, "difference explained by approved expected-difference rule".into(), vec![], comparable)),
                    _ => Some(mk(Category::ConfirmedMismatch, "invariant violated after window with complete sources".into(), vec![], comparable)),
                },
            },
        },
        Ev::Unknown(u) => {
            let reason = format!("{u:?}");
            match &u {
                Unknown::MissingRecord { source } => match cov {
                    Coverage::Gap { sources } => Some(mk(Category::SourceGap, format!("record missing but sources incomplete: {}", sources.join(",")), vec![u], None)),
                    Coverage::Ok { .. } if later.contains(&(view.entity_type.clone(), source.clone())) => {
                        Some(mk(Category::SourceGap, format!("record in {source} observed only after the cutoff (state at the cutoff unknown)"), vec![u], None))
                    }
                    Coverage::Ok { .. } if unresolved(&view.entity_type, source) => {
                        Some(mk(Category::AmbiguousIdentity, format!("record not found in {source}, which has {} records with unresolved identity", view.entity_type), vec![u], comparable))
                    }
                    Coverage::Ok { .. } => match absence_block(&absences) {
                        Some(b) => Some(blocked(b, vec![u])),
                        None if window_open => Some(mk(Category::PendingWindow, format!("record not yet observed in {source} within lag"), vec![u], comparable)),
                        None => Some(mk(Category::ConfirmedMismatch, format!("expected record missing in complete source {source}"), vec![u], comparable)),
                    },
                },
                Unknown::MissingValue { .. } => match cov {
                    Coverage::Gap { sources } => Some(mk(Category::SourceGap, format!("value missing and sources incomplete: {}", sources.join(",")), vec![u], None)),
                    Coverage::Ok { .. } if window_open => Some(mk(Category::PendingWindow, reason, vec![u], comparable)),
                    Coverage::Ok { .. } => Some(mk(Category::PossibleMismatch, "null/absent value prevents a definitive comparison".into(), vec![u], comparable)),
                },
                // The authoritative record may exist but be unknown at the cutoff.
                Unknown::NoAuthority { field }
                    if input.rules.authorities.iter().any(|a| {
                        a.entity_type == view.entity_type
                            && &a.field == field
                            && a.status == "approved"
                            && crate::dsl::authority_valid_at(a, cutoff)
                            && later.contains(&(view.entity_type.clone(), a.source.clone()))
                    }) =>
                {
                    Some(mk(Category::SourceGap, format!("authority for {field}: record observed only after the cutoff (state at the cutoff unknown)"), vec![u], None))
                }
                Unknown::UnorderedChanges { source, field } => Some(mk(
                    Category::SourceGap,
                    format!("the order of the latest changes of {field} in {source} is not observable (overlapping clock uncertainty, no offset order); its value at the cutoff is unknown"),
                    vec![u.clone()],
                    None,
                )),
                Unknown::AmbiguousAuthority { .. } | Unknown::AmbiguousRate { .. } => Some(mk(Category::UnknownRule, u.describe(), vec![u], comparable)),
                Unknown::NoAuthority { .. } | Unknown::UnitMismatch { .. } | Unknown::TypeError { .. } => Some(mk(Category::UnknownRule, reason, vec![u], comparable)),
            }
        }
        Ev::Val(..) => Some(mk(Category::UnknownRule, "statement is not boolean".into(), vec![], comparable)),
    }
}

fn mismatch_class(o: &Outcome) -> String {
    if o.not_applicable {
        return "not_applicable".into();
    }
    match (&o.expected, &o.actual) {
        (Some(e), Some(a)) => match (e.as_decimal(), a.as_decimal()) {
            (Some((x, _)), Some((y, _))) if y < x => "actual_lt_expected".into(),
            (Some((x, _)), Some((y, _))) if y > x => "actual_gt_expected".into(),
            _ if e == a => "equal".into(),
            _ => "differs".into(),
        },
        (Some(_), None) | (None, Some(_)) => "one_side_missing".into(),
        (None, None) => "undetermined".into(),
    }
}

pub fn reconcile(input: &ReconcileInput) -> Result<ReconcileOutput, String> {
    reconcile_with(input, &ReconcileOptions::default())
}

pub fn reconcile_with(input: &ReconcileInput, opts: &ReconcileOptions) -> Result<ReconcileOutput, String> {
    let mut rec = Reconciler::new(input, opts)?;
    let mut findings = Vec::new();
    let mut entities: Vec<&EntityView> = input.entities.iter().collect();
    entities.sort_by(|a, b| a.logical_id.cmp(&b.logical_id));
    let children = std::mem::take(&mut rec.children);
    for view in entities {
        let kids = children.get(view.logical_id.as_str()).map(Vec::as_slice).unwrap_or(&[]);
        rec.entity(view, kids, &mut |f| {
            findings.push(f);
            Ok(())
        })?;
    }
    let mut out = rec.finish(&mut |f| {
        findings.push(f);
        Ok(())
    })?;
    out.findings = findings;
    Ok(out)
}

/// Reconciliation one entity at a time, with every finding handed to a sink as soon as it is
/// decided: a batch run never holds all of its findings (SF-NFR-01). The entities of
/// `ReconcileInput::entities` are only used as children of their parents; the evaluated
/// entities are passed to [`Reconciler::entity`] in ascending logical id order, then
/// [`Reconciler::finish`] closes earlier findings of entities not evaluated. Fed the same
/// entities, the findings, their order and every digest equal those of [`reconcile_with`].
pub struct Reconciler<'a> {
    input: &'a ReconcileInput,
    scope: &'a str,
    cutoff: DateTime<Utc>,
    cutoff_s: String,
    /// Children per parent logical id, from `ReconcileInput::entities`.
    pub children: BTreeMap<&'a str, Vec<ChildView<'a>>>,
    later: BTreeMap<&'a str, Later>,
    prev: BTreeMap<String, &'a Finding>,
    previous_digest: String,
    invariants: Vec<Prepared<'a>>,
    summary: Summary,
    evaluated: BTreeSet<String>,
    outcomes: CanonicalSeqHasher,
    lineage: CanonicalSeqHasher,
    superseded: Vec<String>,
    last: Option<String>,
}

impl<'a> Reconciler<'a> {
    pub fn new(input: &'a ReconcileInput, opts: &'a ReconcileOptions) -> Result<Self, String> {
        let scope = opts.finding_scope.as_str();
        let cutoff = parse_t(&input.cutoff).ok_or_else(|| format!("invalid cutoff '{}'", input.cutoff))?;
        let mut children: BTreeMap<&str, Vec<ChildView>> = BTreeMap::new();
        for v in &input.entities {
            if let Some(p) = &v.parent {
                children.entry(p.as_str()).or_default().push(ChildView { logical_id: &v.logical_id, entity_type: &v.entity_type, identity: &v.identity, sources: &v.sources });
            }
        }
        // (entity type, source) pairs unknown at the cutoff, per entity: its own, and its children's.
        let mut later: BTreeMap<&str, Later> = BTreeMap::new();
        for (lid, u) in &input.unknown_at_cutoff {
            for s in u.sources.iter().chain(&u.quarantined) {
                let pair = (u.entity_type.clone(), s.clone());
                let q = u.quarantined.contains(s);
                for id in std::iter::once(lid.as_str()).chain(u.parent.as_deref()) {
                    let l = later.entry(id).or_default();
                    l.all.insert(pair.clone());
                    if q {
                        l.quarantined.insert(pair.clone());
                    }
                }
            }
        }
        // The latest revision per chain key (a caller may pass several revisions of one chain).
        let mut prev: BTreeMap<String, &Finding> = BTreeMap::new();
        for f in &input.previous {
            let k = finding_key(scope, &f.logical_id, &f.rule_id);
            if prev.get(&k).is_none_or(|cur| (cur.revision, &cur.finding_id) < (f.revision, &f.finding_id)) {
                prev.insert(k, f);
            }
        }
        let previous_digest = sha256_ref(&prev.values().map(|f| (&f.finding_id, &f.signature)).collect::<Vec<_>>());
        let mut summary = Summary::default();
        let invariants: Vec<Prepared> =
            select_invariants(&input.rules).into_iter().map(|inv| Prepared { inv, sources: referenced_sources_at(inv, &input.rules, cutoff), children: invariant_refs(inv).children }).collect();
        for p in &invariants {
            if !matches!(coverage(p, input, cutoff, None), Coverage::Ok { .. }) {
                for s in &p.sources {
                    if !summary.incomplete_sources.contains(s) && input.completeness.get(s).is_none_or(|c| !matches!(c.status, CompletenessStatus::Complete | CompletenessStatus::Watermark)) {
                        summary.incomplete_sources.push(s.clone());
                    }
                }
            }
        }
        Ok(Self {
            input,
            scope,
            cutoff,
            cutoff_s: fmt_t(cutoff),
            children,
            later,
            prev,
            previous_digest,
            invariants,
            summary,
            evaluated: BTreeSet::new(),
            outcomes: CanonicalSeqHasher::new(),
            lineage: CanonicalSeqHasher::new(),
            superseded: Vec::new(),
            last: None,
        })
    }

    fn emit(&mut self, f: Finding, sink: &mut dyn FnMut(Finding) -> Result<(), String>) -> Result<(), String> {
        self.lineage.push(&(&f.finding_id, f.revision, &f.supersedes));
        sink(f)
    }

    /// Evaluate one entity (with its children) and emit its findings.
    pub fn entity(&mut self, view: &EntityView, kids: &[ChildView], sink: &mut dyn FnMut(Finding) -> Result<(), String>) -> Result<(), String> {
        if self.last.as_deref().is_some_and(|l| l >= view.logical_id.as_str()) {
            return Err(format!("entities out of order: '{}' after '{}'", view.logical_id, self.last.as_deref().unwrap_or_default()));
        }
        self.last = Some(view.logical_id.clone());
        self.summary.entities += 1;
        let (input, cutoff, scope) = (self.input, self.cutoff, self.scope);
        let no_later = Later::default();
        for pi in 0..self.invariants.len() {
            let p = &self.invariants[pi];
            if p.inv.entity_type != view.entity_type {
                continue;
            }
            let inv = p.inv;
            self.summary.evaluations += 1;
            let key = finding_key(scope, &view.logical_id, &inv.id);
            self.evaluated.insert(key.clone());
            let o = match evaluate_with_infra(p, view, kids, input, cutoff, self.later.get(view.logical_id.as_str()).unwrap_or(&no_later)) {
                Some(o) => o,
                None => {
                    self.summary.not_applicable += 1;
                    // The invariant no longer applies: close an earlier finding with a
                    // non-mismatch revision instead of leaving it live.
                    if !self.prev.contains_key(&key) {
                        continue;
                    }
                    Outcome {
                        category: Category::Matched,
                        reason: "invariant not applicable (precondition does not hold); earlier finding closed".into(),
                        expected: None,
                        actual: None,
                        unknowns: vec![],
                        authority: None,
                        comparable: None,
                        not_applicable: true,
                    }
                }
            };
            if !o.not_applicable {
                *self.summary.by_category.entry(o.category).or_default() += 1;
                if o.category != Category::Matched {
                    *self.summary.impact.entry(format!("{}@{}:{:?}", inv.id, inv.version, o.category)).or_default() += 1;
                }
            }
            // The signature covers the authority (source and version) the expectation came
            // from: an authority change is a new result, not the same finding (SF-FR-23).
            let sig = sha256_ref(&(&view.entity_type, &view.logical_id, &inv.id, inv.version, o.category, mismatch_class(&o), inv.lag_seconds, &inv.requires, &o.authority));
            if !o.not_applicable {
                self.outcomes.push(&(&view.entity_type, &view.logical_id, &inv.id, inv.version, &sig, o.category));
            }
            let prior = self.prev.get(&key).copied();
            // MATCHED may be left out, unless it is needed to supersede an earlier finding.
            if o.category == Category::Matched && !input.include_matched && prior.is_none_or(|pf| pf.signature == sig) {
                continue;
            }
            let own = p.sources.iter().filter_map(|s| view.sources.get(s));
            let kid_states = kids.iter().flat_map(|c| p.children.iter().filter(|(et, _)| et == c.entity_type).filter_map(|(_, s)| c.sources.get(s)));
            let mut evidence: Vec<EvidenceRef> = own.chain(kid_states).flat_map(|s| s.evidence.iter().cloned()).collect();
            evidence.sort();
            evidence.dedup();
            let occ = Occurrence { cutoff: self.cutoff_s.clone(), evidence_digest: sha256_ref(&evidence) };
            let (revision, supersedes, occurrences) = next_revision(prior.as_ref(), &key, &sig, occ, &mut self.superseded);
            let f = Finding {
                finding_id: finding_id(&key, revision),
                signature: sig,
                category: o.category,
                status: o.category.status().into(),
                logical_id: view.logical_id.clone(),
                entity_type: view.entity_type.clone(),
                rule_id: inv.id.clone(),
                rule_version: inv.version,
                authority: o.authority.as_ref().map(|a| a.0.clone()),
                authority_version: o.authority.as_ref().map(|a| a.1),
                expected: o.expected,
                actual: o.actual,
                severity: inv.severity.clone(),
                cutoff: self.cutoff_s.clone(),
                comparable_cutoff: o.comparable.map(fmt_t),
                revision,
                supersedes,
                reason: o.reason,
                unknowns: o.unknowns,
                occurrences,
                evidence,
            };
            self.emit(f, sink)?;
        }
        Ok(())
    }

    /// Close earlier findings of entities that were not evaluated and return the run's
    /// summary and digests (`findings` is empty: every finding went to a sink).
    pub fn finish(mut self, sink: &mut dyn FnMut(Finding) -> Result<(), String>) -> Result<ReconcileOutput, String> {
        let (input, cutoff) = (self.input, self.cutoff);
        let prev = std::mem::take(&mut self.prev);
        // Earlier findings of this run's invariants whose entity was not evaluated at all (no
        // records at the cutoff, re-keyed, filtered out): the earlier result can no longer be
        // re-checked as before, so it gets a closing or stale revision instead of staying live.
        for (key, pf) in &prev {
            // A MATCHED (or closed not-applicable) result is no open claim: nothing to close.
            if self.evaluated.contains(key) || pf.category == Category::Matched {
                continue;
            }
            let Some(p) = self.invariants.iter().find(|p| p.inv.id == pf.rule_id && p.inv.entity_type == pf.entity_type) else { continue };
            let inv = p.inv;
            // Proven gone (every source the rule reads is complete and has no records with
            // unresolved identity): the claim is closed. Otherwise the entity may still exist
            // unseen, so the earlier result becomes unknown.
            let unknown_in = input.unknown_at_cutoff.get(&pf.logical_id).map(|u| u.sources.iter().cloned().collect::<Vec<_>>().join(","));
            let (category, reason) = match coverage(p, input, cutoff, None) {
                _ if unknown_in.is_some() => {
                    (Category::SourceGap, format!("entity observed in {} only after the cutoff (state at the cutoff unknown); earlier finding is stale", unknown_in.unwrap_or_default()))
                }
                Coverage::Gap { sources } => (Category::SourceGap, format!("entity not observed in this run and sources incomplete: {}; earlier finding is stale", sources.join(","))),
                Coverage::Ok { .. } => match p.sources.iter().find(|s| input.unresolved.get(&pf.entity_type).is_some_and(|u| u.contains(*s))) {
                    Some(s) => (Category::AmbiguousIdentity, format!("entity not observed in this run; {s} has {} records with unresolved identity; earlier finding is stale", pf.entity_type)),
                    None => (Category::Matched, "entity no longer observed in any (complete) source read by the rule; earlier finding closed".into()),
                },
            };
            let sig = sha256_ref(&(&pf.entity_type, &pf.logical_id, &inv.id, inv.version, category, "stale", inv.lag_seconds, &inv.requires));
            if category != Category::Matched {
                *self.summary.by_category.entry(category).or_default() += 1;
                *self.summary.impact.entry(format!("{}@{}:{:?}", inv.id, inv.version, category)).or_default() += 1;
            }
            let occ = Occurrence { cutoff: self.cutoff_s.clone(), evidence_digest: sha256_ref(&Vec::<EvidenceRef>::new()) };
            let (revision, supersedes, occurrences) = next_revision(Some(pf), key, &sig, occ, &mut self.superseded);
            let f = Finding {
                finding_id: finding_id(key, revision),
                signature: sig,
                category,
                status: category.status().into(),
                logical_id: pf.logical_id.clone(),
                entity_type: pf.entity_type.clone(),
                rule_id: inv.id.clone(),
                rule_version: inv.version,
                authority: None,
                authority_version: None,
                expected: None,
                actual: None,
                severity: inv.severity.clone(),
                cutoff: self.cutoff_s.clone(),
                comparable_cutoff: None,
                revision,
                supersedes,
                reason,
                unknowns: vec![],
                occurrences,
                evidence: vec![],
            };
            self.emit(f, sink)?;
        }
        Ok(ReconcileOutput {
            findings: Vec::new(),
            superseded: self.superseded,
            summary: self.summary,
            digest: self.outcomes.finish(),
            lineage_digest: self.lineage.finish(),
            previous_digest: self.previous_digest,
        })
    }
}
