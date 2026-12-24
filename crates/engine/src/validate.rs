//! Rule set validation (`validate_rules`): everything the engine can check about a RuleSpec
//! before it is stored, so a rule that cannot be evaluated as written is refused at review
//! time instead of silently producing UNKNOWN_RULE (SF-FR-14/15).

use crate::pipeline::{EntityTypeSpec, MatchingSpec};
use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use sf_canonical::parse_instant;
use sf_diff::reconcile::{Category, Completeness, CompletenessStatus, EntityView, ReconcileInput, reconcile};
use sf_diff::rules::{Authority, Invariant};
use sf_diff::{RuleSpec, SourceState};
use std::collections::{BTreeMap, BTreeSet};

/// Accepted key normalisations (`entityTypes.*.sources.*.normalize`). `none` and
/// `strip-leading-zeros-forbidden` both keep the key text as is (the latter documents that
/// leading zeros are significant).
pub const KEY_NORMALIZATIONS: &[&str] = &["none", "trim", "upper", "lower", "nfc", "strip-leading-zeros-forbidden"];
const SEVERITIES: &[&str] = &["low", "medium", "high", "critical"];

#[derive(Debug, Default)]
pub struct Report {
    pub errors: Vec<String>,
    /// Accepted but worth a reviewer's attention (e.g. overlapping lifecycle-gated
    /// authorities on different sources: at run time both may apply, which is UNKNOWN_RULE).
    pub warnings: Vec<String>,
}

type Window = (Option<DateTime<Utc>>, Option<DateTime<Utc>>);

/// Half-open validity window `[from, to)`; `None` when a bound does not parse.
fn window(from: Option<&str>, to: Option<&str>) -> Option<Window> {
    let f = match from {
        Some(s) => Some(parse_instant(s)?),
        None => None,
    };
    let t = match to {
        Some(s) => Some(parse_instant(s)?),
        None => None,
    };
    Some((f, t))
}

fn overlaps(a: Window, b: Window) -> bool {
    let starts_before_end = |s: Option<DateTime<Utc>>, e: Option<DateTime<Utc>>| match (s, e) {
        (Some(s), Some(e)) => s < e,
        _ => true,
    };
    starts_before_end(a.0, b.1) && starts_before_end(b.0, a.1)
}

fn auth_label(a: &Authority) -> String {
    format!("{}.{}@{} ({})", a.entity_type, a.field, a.version, a.source)
}

/// Whether two authorities can never apply to the same entity at once: both are gated on
/// the same lifecycle field of the same source record with disjoint state sets.
fn lifecycles_disjoint(a: &Authority, b: &Authority) -> bool {
    match (&a.lifecycle, &b.lifecycle) {
        (Some(la), Some(lb)) if a.source == b.source && la.field == lb.field => la.in_.iter().all(|s| !lb.in_.contains(s)),
        _ => false,
    }
}

fn check_authorities(rules: &RuleSpec, rep: &mut Report) {
    for a in &rules.authorities {
        for (name, bound) in [("validFrom", &a.valid_from), ("validTo", &a.valid_to)] {
            if let Some(b) = bound
                && parse_instant(b).is_none()
            {
                rep.errors.push(format!("authority {}: {name} '{b}' is not an RFC 3339 instant or YYYY-MM-DD date", auth_label(a)));
            }
        }
        if let Some(lc) = &a.lifecycle
            && lc.in_.is_empty()
        {
            rep.errors.push(format!("authority {}: lifecycle.in is empty (the authority could never apply)", auth_label(a)));
        }
    }
    // Exactly one authority may apply per (entity type, field) at any instant: approved
    // authorities whose validity windows overlap must be provably exclusive.
    let approved: Vec<&Authority> = rules.authorities.iter().filter(|a| a.status == "approved").collect();
    for (i, a) in approved.iter().enumerate() {
        for b in &approved[i + 1..] {
            if a.entity_type != b.entity_type || a.field != b.field {
                continue;
            }
            let (Some(wa), Some(wb)) = (window(a.valid_from.as_deref(), a.valid_to.as_deref()), window(b.valid_from.as_deref(), b.valid_to.as_deref())) else { continue };
            if !overlaps(wa, wb) || lifecycles_disjoint(a, b) {
                continue;
            }
            let both_gated_elsewhere = a.lifecycle.is_some() && b.lifecycle.is_some() && (a.source != b.source || a.lifecycle.as_ref().map(|l| &l.field) != b.lifecycle.as_ref().map(|l| &l.field));
            let msg = format!("authorities {} and {} overlap in validity", auth_label(a), auth_label(b));
            if both_gated_elsewhere {
                rep.warnings.push(format!("{msg}; their lifecycle conditions are on different records, so where both hold the expectation is ambiguous (UNKNOWN_RULE)"));
            } else {
                rep.errors.push(format!(
                    "{msg} and their lifecycles are not exclusive: exactly one authority must apply (bound the validity windows or gate both on disjoint states of one lifecycle field)"
                ));
            }
        }
    }
}

fn check_conversions(rules: &RuleSpec, rep: &mut Report) {
    for c in &rules.conversions {
        let label = format!("conversion {}->{}@{}", c.from, c.to, c.version);
        match sf_canonical::parse_decimal_exact(&c.rate) {
            Some(r) if r > Decimal::ZERO => {}
            _ => rep.errors.push(format!("{label}: rate '{}' must be a positive decimal that fits the 28-digit precision exactly", c.rate)),
        }
        if c.from == c.to {
            rep.errors.push(format!("{label}: from and to are the same unit"));
        }
        if let (Some(f), Some(a)) = (&c.valid_from, &c.as_of)
            && parse_instant(f) != parse_instant(a)
        {
            rep.errors.push(format!("{label}: validFrom '{f}' and asOf '{a}' disagree (asOf is where the validity starts when validFrom is absent)"));
        }
        for (name, bound) in [("asOf", &c.as_of), ("validFrom", &c.valid_from), ("validTo", &c.valid_to)] {
            if let Some(b) = bound
                && parse_instant(b).is_none()
            {
                rep.errors.push(format!("{label}: {name} '{b}' is not an RFC 3339 instant or YYYY-MM-DD date"));
            }
        }
    }
    let approved: Vec<_> = rules.conversions.iter().filter(|c| c.status == "approved").collect();
    for (i, a) in approved.iter().enumerate() {
        for b in &approved[i + 1..] {
            if a.from != b.from || a.to != b.to || a.version != b.version || sf_canonical::parse_decimal_exact(&a.rate) == sf_canonical::parse_decimal_exact(&b.rate) {
                continue;
            }
            let wa = window(a.valid_from.as_deref().or(a.as_of.as_deref()), a.valid_to.as_deref());
            let wb = window(b.valid_from.as_deref().or(b.as_of.as_deref()), b.valid_to.as_deref());
            if let (Some(wa), Some(wb)) = (wa, wb)
                && overlaps(wa, wb)
            {
                rep.errors.push(format!("conversion {}->{}@{}: two approved rates ({} and {}) with overlapping validity", a.from, a.to, a.version, a.rate, b.rate));
            }
        }
    }
}

fn check_invariant(inv: &Invariant, rules: &RuleSpec, rep: &mut Report) {
    let label = format!("{}@{}", inv.id, inv.version);
    if let Err(e) = sf_diff::dsl::validate(&inv.statement) {
        rep.errors.push(format!("{label}: statement: {e}"));
    }
    for (name, e) in [("precondition", &inv.precondition), ("expectedDifference", &inv.expected_difference)] {
        if let Some(p) = e
            && let Err(e) = sf_diff::dsl::validate(p)
        {
            rep.errors.push(format!("{label}: {name}: {e}"));
        }
    }
    if inv.requires.is_empty() {
        rep.errors.push(format!("{label}: requires must list at least one source"));
    }
    // Every source the invariant reads must be declared, so its completeness is checked.
    let unlisted: Vec<String> = sf_diff::reconcile::referenced_sources(inv, rules).into_iter().filter(|s| !inv.requires.contains(s)).collect();
    if !unlisted.is_empty() {
        rep.errors.push(format!("{label}: sources read by the invariant are missing from requires: {}", unlisted.join(",")));
    }
    if let Some(abs) = &inv.tolerance.abs {
        match sf_canonical::parse_decimal_exact(abs) {
            Some(d) if !d.is_sign_negative() => {}
            _ => rep.errors.push(format!("{label}: tolerance.abs '{abs}' must be a non-negative decimal that fits the 28-digit precision exactly")),
        }
    }
    if inv.tolerance.scale.is_some_and(|s| s > 28) {
        rep.errors.push(format!("{label}: tolerance.scale must be within 0..=28"));
    }
    if !SEVERITIES.contains(&inv.severity.as_str()) {
        rep.errors.push(format!("{label}: severity '{}' is not one of {}", inv.severity, SEVERITIES.join(", ")));
    }
    if let Some(nc) = &inv.negative_control
        && let Err(e) = negative_control(inv, rules)
    {
        rep.errors.push(format!("{label}: negative control{}: {e}", if nc.description.is_empty() { String::new() } else { format!(" '{}'", nc.description) }));
    }
}

/// Evaluate the invariant on its negative control: the declared known-bad state must be a
/// CONFIRMED_MISMATCH (precondition holds, statement violated) with complete sources and the
/// lag window elapsed.
fn negative_control(inv: &Invariant, rules: &RuleSpec) -> Result<(), String> {
    let nc = inv.negative_control.as_ref().expect("checked by caller");
    let at = parse_instant(&nc.at).ok_or_else(|| format!("at '{}' is not an RFC 3339 instant", nc.at))?;
    if nc.sources.is_empty() {
        return Err("sources is empty".into());
    }
    let last_change = (at - chrono::Duration::seconds(inv.lag_seconds as i64 + 1)).to_rfc3339_opts(chrono::SecondsFormat::Millis, true);
    let sources: BTreeMap<String, SourceState> = nc
        .sources
        .iter()
        .map(|(s, fields)| {
            (
                s.clone(),
                SourceState {
                    present: true,
                    fields: fields.clone(),
                    last_change: Some(last_change.clone()),
                    history: vec![fields.clone()],
                    evidence: vec![],
                    order_basis: "offset".into(),
                    ..Default::default()
                },
            )
        })
        .collect();
    let mut control = inv.clone();
    control.status = "approved".into();
    control.negative_control = None;
    let only = RuleSpec { invariants: vec![control], ..rules.clone() };
    let mut read: BTreeSet<String> = sf_diff::reconcile::referenced_sources(inv, rules);
    read.extend(inv.requires.iter().cloned());
    read.extend(nc.sources.keys().cloned());
    let completeness = read.into_iter().map(|s| (s, Completeness { status: CompletenessStatus::Complete, ..Default::default() })).collect();
    let input = ReconcileInput {
        rules: only,
        cutoff: at.to_rfc3339_opts(chrono::SecondsFormat::Millis, true),
        entities: vec![EntityView { logical_id: format!("{}:negative-control", inv.entity_type), entity_type: inv.entity_type.clone(), identity: "resolved".into(), parent: None, sources }],
        completeness,
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    let out = reconcile(&input)?;
    match out.findings.first() {
        None => Err("the precondition does not hold on the control, so the invariant is not evaluated".into()),
        Some(f) if f.category == Category::ConfirmedMismatch => Ok(()),
        Some(f) => Err(format!("expected CONFIRMED_MISMATCH, got {:?} ({})", f.category, f.reason)),
    }
}

fn check_entity_types(rules: &RuleSpec, rep: &mut Report) {
    for (name, v) in &rules.entity_types {
        match serde_json::from_value::<EntityTypeSpec>(v.clone()) {
            Err(e) => rep.errors.push(format!("entityTypes.{name}: {e}")),
            Ok(spec) => {
                for (src, b) in &spec.sources {
                    for (field, how) in &b.normalize {
                        if !KEY_NORMALIZATIONS.contains(&how.as_str()) {
                            rep.errors.push(format!("entityTypes.{name}.sources.{src}.normalize.{field}: '{how}' is not one of {}", KEY_NORMALIZATIONS.join(", ")));
                        }
                    }
                }
            }
        }
    }
}

pub fn validate_rules(rules: &RuleSpec, matching: Option<&MatchingSpec>) -> Report {
    let mut rep = Report::default();
    for inv in &rules.invariants {
        check_invariant(inv, rules, &mut rep);
    }
    let mut approved: BTreeMap<&str, Vec<u32>> = BTreeMap::new();
    for inv in rules.invariants.iter().filter(|i| i.status == "approved") {
        approved.entry(inv.id.as_str()).or_default().push(inv.version);
    }
    for (id, versions) in approved.into_iter().filter(|(_, v)| v.len() > 1) {
        rep.errors.push(format!("{id}: more than one approved version ({versions:?}); approve one version per invariant id"));
    }
    check_authorities(rules, &mut rep);
    check_conversions(rules, &mut rep);
    check_entity_types(rules, &mut rep);
    if let Some(fz) = matching.and_then(|m| m.fuzzy.as_ref()) {
        rep.errors.extend(fz.problems().into_iter().map(|p| format!("matching: {p}")));
    }
    rep
}
