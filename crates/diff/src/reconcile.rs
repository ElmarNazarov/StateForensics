//! Deterministic reconciliation (§8.3). Classification order follows the spec pseudo code:
//! identity → rule approval → completeness/window → comparison.

use crate::dsl::{Ctx, Ev, Unknown, eval};
use crate::project::{EvidenceRef, SourceState};
use crate::rules::{Invariant, RuleSpec};
use chrono::{DateTime, Duration, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use sf_canonical::{Value, sha256_hex, sha256_ref};
use std::cell::RefCell;
use std::collections::BTreeMap;
use std::str::FromStr;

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

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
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
    Unknown,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Completeness {
    pub status: CompletenessStatus,
    #[serde(default)]
    pub watermark: Option<String>,
    #[serde(default)]
    pub clock_uncertainty_ms: u64,
    #[serde(default)]
    pub note: Option<String>,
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
    pub digest: String,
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

fn coverage(inv: &Invariant, input: &ReconcileInput, cutoff: DateTime<Utc>) -> Coverage {
    let mut comparable = cutoff;
    let mut gaps = Vec::new();
    for s in &inv.requires {
        match input.completeness.get(s) {
            Some(c) => match c.status {
                CompletenessStatus::Complete => {}
                CompletenessStatus::Watermark => match c.watermark.as_deref().and_then(parse_t) {
                    Some(w) => comparable = comparable.min(w - Duration::milliseconds(c.clock_uncertainty_ms as i64)),
                    None => gaps.push(s.clone()),
                },
                _ => gaps.push(s.clone()),
            },
            None => gaps.push(s.clone()),
        }
    }
    if gaps.is_empty() { Coverage::Ok { comparable } } else { Coverage::Gap { sources: gaps } }
}

fn finding_key(lid: &str, rule: &str) -> String {
    sha256_hex(format!("{lid}\u{1f}{rule}").as_bytes())[..20].to_string()
}

struct Outcome {
    category: Category,
    reason: String,
    expected: Option<Value>,
    actual: Option<Value>,
    unknowns: Vec<Unknown>,
    authority: Option<(String, u32)>,
    comparable: Option<DateTime<Utc>>,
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

fn evaluate(inv: &Invariant, view: &EntityView, children: &[(&str, &BTreeMap<String, SourceState>)], input: &ReconcileInput, cutoff: DateTime<Utc>) -> Option<Outcome> {
    let base = |category, reason: &str| Outcome { category, reason: reason.into(), expected: None, actual: None, unknowns: vec![], authority: None, comparable: None };
    if view.identity != "resolved" {
        return Some(base(Category::AmbiguousIdentity, &format!("identity {}", view.identity)));
    }
    if inv.status != "approved" {
        return Some(base(Category::UnknownRule, &format!("invariant status '{}' is not approved", inv.status)));
    }
    let tol = match inv.tolerance.abs.as_deref().map(Decimal::from_str) {
        None => None,
        Some(Ok(d)) => Some(d),
        Some(Err(_)) => return Some(base(Category::UnknownRule, "invalid tolerance")),
    };
    let cut_s = fmt_t(cutoff);
    let ctx = Ctx {
        logical_id: &view.logical_id,
        entity_type: &view.entity_type,
        sources: &view.sources,
        children,
        rules: &input.rules,
        tolerance: tol,
        cutoff: &cut_s,
        used_authority: RefCell::new(None),
    };
    if let Some(pre) = &inv.precondition {
        match eval(pre, &ctx) {
            Ev::Bool(true) => {}
            Ev::Bool(false) => return None,
            Ev::Unknown(Unknown::MissingRecord { .. }) => return None,
            Ev::Unknown(u) => {
                let mut o = base(Category::UnknownRule, "precondition undecidable");
                o.unknowns.push(u);
                return Some(o);
            }
            Ev::Val(..) => return Some(base(Category::UnknownRule, "precondition is not boolean")),
        }
    }
    let cov = coverage(inv, input, cutoff);
    // Window: latest change among required sources plus allowed lag must lie before the comparable cutoff.
    let latest_change = inv.requires.iter().filter_map(|s| view.sources.get(s)).filter_map(|s| s.last_change.as_deref().and_then(parse_t)).max();
    let (expected, actual) = side_values(inv, &ctx);
    let stmt = eval(&inv.statement, &ctx);
    let authority = ctx.used_authority.borrow().clone();
    let mk = |category, reason: String, unknowns: Vec<Unknown>, comparable| Outcome { category, reason, expected: expected.clone(), actual: actual.clone(), unknowns, authority: authority.clone(), comparable };
    let comparable = match &cov {
        Coverage::Ok { comparable } => Some(*comparable),
        Coverage::Gap { .. } => None,
    };
    let window_open = match (comparable, latest_change) {
        (Some(c), Some(t)) => t + Duration::seconds(inv.lag_seconds as i64) > c,
        (Some(_), None) => false,
        (None, _) => true,
    };
    match stmt {
        Ev::Bool(true) => Some(mk(Category::Matched, "invariant holds".into(), vec![], comparable)),
        Ev::Bool(false) => {
            if let Some(ed) = &inv.expected_difference
                && eval(ed, &ctx) == Ev::Bool(true)
            {
                return Some(mk(Category::ExpectedDifference, "difference explained by approved expected-difference rule".into(), vec![], comparable));
            }
            match cov {
                Coverage::Gap { sources } => Some(mk(Category::SourceGap, format!("sources incomplete: {}", sources.join(",")), vec![], None)),
                Coverage::Ok { .. } if window_open => Some(mk(Category::PendingWindow, format!("within allowed lag of {}s", inv.lag_seconds), vec![], comparable)),
                Coverage::Ok { .. } => Some(mk(Category::ConfirmedMismatch, "invariant violated after window with complete sources".into(), vec![], comparable)),
            }
        }
        Ev::Unknown(u) => {
            let reason = format!("{u:?}");
            match &u {
                Unknown::MissingRecord { source } => match cov {
                    Coverage::Gap { sources } => Some(mk(Category::SourceGap, format!("record missing but sources incomplete: {}", sources.join(",")), vec![u], None)),
                    Coverage::Ok { .. } if window_open => Some(mk(Category::PendingWindow, format!("record not yet observed in {source} within lag"), vec![u], comparable)),
                    Coverage::Ok { .. } => Some(mk(Category::ConfirmedMismatch, format!("expected record missing in complete source {source}"), vec![u], comparable)),
                },
                Unknown::MissingValue { .. } => match cov {
                    Coverage::Gap { sources } => Some(mk(Category::SourceGap, format!("value missing and sources incomplete: {}", sources.join(",")), vec![u], None)),
                    Coverage::Ok { .. } if window_open => Some(mk(Category::PendingWindow, reason, vec![u], comparable)),
                    Coverage::Ok { .. } => Some(mk(Category::PossibleMismatch, "null/absent value prevents a definitive comparison".into(), vec![u], comparable)),
                },
                Unknown::NoAuthority { .. } | Unknown::UnitMismatch { .. } | Unknown::TypeError { .. } => Some(mk(Category::UnknownRule, reason, vec![u], comparable)),
            }
        }
        Ev::Val(..) => Some(mk(Category::UnknownRule, "statement is not boolean".into(), vec![], comparable)),
    }
}

fn mismatch_class(o: &Outcome) -> String {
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
    let cutoff = parse_t(&input.cutoff).ok_or_else(|| format!("invalid cutoff '{}'", input.cutoff))?;
    let mut children: BTreeMap<&str, Vec<(&str, &BTreeMap<String, SourceState>)>> = BTreeMap::new();
    for v in &input.entities {
        if let Some(p) = &v.parent {
            children.entry(p.as_str()).or_default().push((v.logical_id.as_str(), &v.sources));
        }
    }
    let prev: BTreeMap<String, &Finding> = input.previous.iter().map(|f| (finding_key(&f.logical_id, &f.rule_id), f)).collect();
    let mut findings = Vec::new();
    let mut superseded = Vec::new();
    let mut summary = Summary { entities: input.entities.len(), ..Default::default() };
    let mut entities: Vec<&EntityView> = input.entities.iter().collect();
    entities.sort_by(|a, b| a.logical_id.cmp(&b.logical_id));
    let mut invariants: Vec<&Invariant> = input.rules.invariants.iter().collect();
    invariants.sort_by(|a, b| (&a.id, a.version).cmp(&(&b.id, b.version)));
    for inv in &invariants {
        if !matches!(coverage(inv, input, cutoff), Coverage::Ok { .. }) {
            for s in &inv.requires {
                if !summary.incomplete_sources.contains(s) && input.completeness.get(s).is_none_or(|c| !matches!(c.status, CompletenessStatus::Complete | CompletenessStatus::Watermark)) {
                    summary.incomplete_sources.push(s.clone());
                }
            }
        }
    }
    for view in entities {
        let kids = children.get(view.logical_id.as_str()).map(Vec::as_slice).unwrap_or(&[]);
        for inv in invariants.iter().filter(|i| i.entity_type == view.entity_type) {
            summary.evaluations += 1;
            let Some(o) = evaluate(inv, view, kids, input, cutoff) else {
                summary.not_applicable += 1;
                continue;
            };
            *summary.by_category.entry(o.category).or_default() += 1;
            if o.category != Category::Matched {
                *summary.impact.entry(format!("{}@{}:{:?}", inv.id, inv.version, o.category)).or_default() += 1;
            }
            if o.category == Category::Matched && !input.include_matched {
                continue;
            }
            let mut evidence: Vec<EvidenceRef> = inv.requires.iter().filter_map(|s| view.sources.get(s)).flat_map(|s| s.evidence.iter().cloned()).collect();
            evidence.sort();
            let sig = sha256_ref(&(&view.entity_type, &view.logical_id, &inv.id, inv.version, o.category, mismatch_class(&o), inv.lag_seconds, &inv.requires));
            let key = finding_key(&view.logical_id, &inv.id);
            let cutoff_s = fmt_t(cutoff);
            let occ = Occurrence { cutoff: cutoff_s.clone(), evidence_digest: sha256_ref(&evidence) };
            let (revision, supersedes, mut occurrences) = match prev.get(&key) {
                Some(p) if p.signature == sig => (p.revision, p.supersedes.clone(), p.occurrences.clone()),
                Some(p) => {
                    superseded.push(p.finding_id.clone());
                    (p.revision + 1, Some(p.finding_id.clone()), vec![])
                }
                None => (1, None, vec![]),
            };
            if occurrences.last().is_none_or(|l| l.evidence_digest != occ.evidence_digest) {
                occurrences.push(occ);
            }
            findings.push(Finding {
                finding_id: format!("f-{key}-r{revision}"),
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
                cutoff: cutoff_s,
                comparable_cutoff: o.comparable.map(fmt_t),
                revision,
                supersedes,
                reason: o.reason,
                unknowns: o.unknowns,
                occurrences,
                evidence,
            });
        }
    }
    let digest = sha256_ref(&findings.iter().map(|f| (&f.finding_id, &f.signature, &f.category)).collect::<Vec<_>>());
    Ok(ReconcileOutput { findings, superseded, summary, digest })
}
