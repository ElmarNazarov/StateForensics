//! Reconciliation oracle after recovery (SF-FR-29/30). LAB_VERIFIED requires an actual
//! lab profile plus every guard; a model can at most yield MODEL_ONLY.

use serde::{Deserialize, Serialize};
use sf_canonical::{Value, sha256_ref};
use sf_diff::RuleSpec;
use sf_diff::dsl::{applicable_authorities, authority_fields};
use sf_diff::reconcile::{Category, Completeness, EntityView, Finding, ReconcileInput, reconcile};
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum Verdict {
    ModelOnly,
    LabVerified,
    Failed,
    Unknown,
    PolicyDenied,
    NeedsReview,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Target {
    pub logical_id: String,
    pub rule_id: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Outbound {
    pub channel: String,
    pub target: String,
    pub mocked: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct VerifyInput {
    /// model | lab
    pub mode: String,
    pub rules: RuleSpec,
    pub cutoff: String,
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
    /// The (synthetic) state the lab or model was provisioned with.
    pub before: Vec<EntityView>,
    pub after: Vec<EntityView>,
    #[serde(default)]
    pub idempotent_after: Option<Vec<EntityView>>,
    #[serde(default)]
    pub fresh_after: Option<Vec<EntityView>>,
    #[serde(default)]
    pub negative_after: Option<Vec<EntityView>>,
    pub targets: Vec<Target>,
    #[serde(default)]
    pub ledger: BTreeMap<String, u32>,
    #[serde(default)]
    pub outbound: Vec<Outbound>,
    #[serde(default)]
    pub lab_profile: Option<String>,
    #[serde(default)]
    pub policy_rejections: Vec<String>,
    #[serde(default)]
    pub authority_ambiguous: bool,
    /// State read back from the lab right after provisioning (lab mode: the baseline is
    /// judged on it, never on the input).
    #[serde(default)]
    pub lab_before: Option<Vec<EntityView>>,
    /// Unaffected control entities provisioned with the case (logical ids).
    #[serde(default)]
    pub controls: Vec<String>,
    /// Ledger and refusals of the negative-control run.
    #[serde(default)]
    pub negative_ledger: Option<BTreeMap<String, u32>>,
    #[serde(default)]
    pub negative_rejections: Vec<String>,
    /// Restart run: half the plan, a handler restart (durable ledger kept), the whole plan.
    #[serde(default)]
    pub restart_after: Option<Vec<EntityView>>,
    #[serde(default)]
    pub restart_ledger: Option<BTreeMap<String, u32>>,
    /// Out-of-order run: the plan's actions delivered in reverse order.
    #[serde(default)]
    pub reorder_after: Option<Vec<EntityView>>,
    #[serde(default)]
    pub reorder_rejections: Vec<String>,
    /// Newer-version run: the authority moves to a newer version, then the plan arrives.
    #[serde(default)]
    pub conflict_base: Option<Vec<EntityView>>,
    #[serde(default)]
    pub conflict_after: Option<Vec<EntityView>>,
    #[serde(default)]
    pub conflict_rejections: Vec<String>,
    /// Refusals (409: stale, out of order or a state conflict) of the plan's own actions in
    /// the main run. A refused action never ran, so the plan was not verified as written.
    #[serde(default)]
    pub main_rejections: Vec<String>,
    /// Number of plan actions the caller sent in the main run (counted by the caller from
    /// the plan, never by the lab) and how many of them the lab acknowledged (2xx).
    #[serde(default)]
    pub actions_planned: Option<u32>,
    #[serde(default)]
    pub actions_acknowledged: Option<u32>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Check {
    pub name: String,
    pub passed: bool,
    pub required_for: String,
    pub detail: String,
    /// False when the check could not run (missing run or input); never counts as passed.
    #[serde(default = "yes")]
    pub executed: bool,
}
fn yes() -> bool {
    true
}

/// One field-level change between two states.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct FieldChange {
    pub logical_id: String,
    pub source: String,
    /// Field name, or `@present` for a record appearing / disappearing.
    pub field: String,
    pub before: Option<Value>,
    pub after: Option<Value>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct VerifyOutput {
    pub verdict: Verdict,
    pub checks: Vec<Check>,
    pub before_findings: Vec<Finding>,
    pub after_findings: Vec<Finding>,
    pub note: String,
    /// Field-level effect of the plan (baseline → after) on every provisioned entity.
    #[serde(default)]
    pub effect_diff: Vec<FieldChange>,
    /// Digests of every state the verdict was computed from.
    #[serde(default)]
    pub state_digests: BTreeMap<String, String>,
}

/// Mismatch class of a finding (signature component without the value), mirroring the
/// reconciliation engine: `actual_lt_expected`, `actual_gt_expected`, `equal`, `differs`,
/// `one_side_missing` or `undetermined`.
pub fn mismatch_class(expected: Option<&Value>, actual: Option<&Value>) -> String {
    match (expected, actual) {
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

pub fn findings_of(views: &[EntityView], rules: &RuleSpec, cutoff: &str, completeness: &BTreeMap<String, Completeness>) -> Vec<Finding> {
    reconcile(&ReconcileInput {
        rules: rules.clone(),
        cutoff: cutoff.to_string(),
        entities: views.to_vec(),
        completeness: completeness.clone(),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    })
    .map(|o| o.findings)
    .unwrap_or_default()
}

fn findings(views: &[EntityView], input: &VerifyInput) -> Vec<Finding> {
    findings_of(views, &input.rules, &input.cutoff, &input.completeness)
}

pub(crate) fn find<'a>(fs: &'a [Finding], t: &Target) -> Option<&'a Finding> {
    fs.iter().find(|f| f.logical_id == t.logical_id && f.rule_id == t.rule_id)
}

fn cat_of(fs: &[Finding], t: &Target) -> Option<Category> {
    find(fs, t).map(|f| f.category)
}

/// (category, mismatch class) of a target.
pub(crate) fn outcome(fs: &[Finding], t: &Target) -> Option<(Category, String)> {
    find(fs, t).map(|f| (f.category, mismatch_class(f.expected.as_ref(), f.actual.as_ref())))
}

/// Targets whose invariant reads an authority field for which approved, valid authorities
/// from more than one source apply to the entity's before state.
fn ambiguous_authorities(input: &VerifyInput) -> Vec<String> {
    let mut out = Vec::new();
    for t in &input.targets {
        let (Some(view), Some(inv)) = (input.before.iter().find(|v| v.logical_id == t.logical_id), input.rules.invariants.iter().find(|i| i.id == t.rule_id)) else { continue };
        let mut fields = Vec::new();
        for e in [Some(&inv.statement), inv.precondition.as_ref(), inv.expected_difference.as_ref()].into_iter().flatten() {
            authority_fields(e, &mut fields);
        }
        fields.sort();
        fields.dedup();
        let Some(cutoff) = sf_canonical::parse_instant(&input.cutoff) else {
            out.push(format!("{} {}: cutoff {:?} is not an instant", t.logical_id, t.rule_id, input.cutoff));
            continue;
        };
        for f in fields {
            let srcs: BTreeSet<&str> = applicable_authorities(&input.rules, &view.entity_type, &f, &view.sources, cutoff).iter().map(|a| a.source.as_str()).collect();
            if srcs.len() > 1 {
                out.push(format!("{} {}: authority for {f} from {:?}", t.logical_id, t.rule_id, srcs));
            }
        }
    }
    out
}

type StateKey = BTreeMap<String, Vec<(String, bool, BTreeMap<String, Value>)>>;

fn key_of(v: &[EntityView]) -> StateKey {
    v.iter().map(|e| (e.logical_id.clone(), e.sources.iter().map(|(s, st)| (s.clone(), st.present, st.fields.clone())).collect::<Vec<_>>())).collect()
}

pub(crate) fn state_eq(a: &[EntityView], b: &[EntityView]) -> bool {
    key_of(a) == key_of(b)
}

/// Digest of a state's observable content (presence and fields per entity and source).
pub fn state_digest(v: &[EntityView]) -> String {
    sha256_ref(&key_of(v))
}

/// Field-level differences between two states, optionally restricted to some entities.
pub fn diff_states(before: &[EntityView], after: &[EntityView], only: Option<&BTreeSet<&str>>) -> Vec<FieldChange> {
    let b: BTreeMap<&str, &EntityView> = before.iter().map(|v| (v.logical_id.as_str(), v)).collect();
    let a: BTreeMap<&str, &EntityView> = after.iter().map(|v| (v.logical_id.as_str(), v)).collect();
    let ids: BTreeSet<&str> = b.keys().chain(a.keys()).copied().filter(|id| only.is_none_or(|o| o.contains(id))).collect();
    let mut out = Vec::new();
    for id in ids {
        let (vb, va) = (b.get(id), a.get(id));
        let srcs: BTreeSet<&String> = vb.iter().flat_map(|v| v.sources.keys()).chain(va.iter().flat_map(|v| v.sources.keys())).collect();
        for s in srcs {
            let sb = vb.and_then(|v| v.sources.get(s));
            let sa = va.and_then(|v| v.sources.get(s));
            let (pb, pa) = (sb.is_some_and(|x| x.present), sa.is_some_and(|x| x.present));
            if pb != pa {
                out.push(FieldChange { logical_id: id.into(), source: s.clone(), field: "@present".into(), before: Some(Value::Bool { v: pb }), after: Some(Value::Bool { v: pa }) });
            }
            let empty = BTreeMap::new();
            let (fb, fa) = (sb.map(|x| &x.fields).unwrap_or(&empty), sa.map(|x| &x.fields).unwrap_or(&empty));
            let names: BTreeSet<&String> = fb.keys().chain(fa.keys()).collect();
            for n in names {
                if fb.get(n) != fa.get(n) {
                    out.push(FieldChange { logical_id: id.into(), source: s.clone(), field: n.clone(), before: fb.get(n).cloned(), after: fa.get(n).cloned() });
                }
            }
        }
    }
    out
}

fn dup_keys(l: &BTreeMap<String, u32>) -> Vec<&String> {
    l.iter().filter(|(_, c)| **c > 1).map(|(k, _)| k).collect()
}

/// New violations in `after` relative to `base`, outside the targets.
fn regressions(base: &[Finding], after: &[Finding], targets: &[Target]) -> Vec<String> {
    let is_target = |f: &Finding| targets.iter().any(|t| t.logical_id == f.logical_id && t.rule_id == f.rule_id);
    after
        .iter()
        .filter(|f| !is_target(f) && f.category != Category::Matched)
        .filter(|f| base.iter().find(|b| b.logical_id == f.logical_id && b.rule_id == f.rule_id).is_none_or(|b| b.category != f.category))
        .map(|f| format!("{} {} → {:?}", f.logical_id, f.rule_id, f.category))
        .collect()
}

/// Lab checks whose failure (when they ran) shows an unsafe plan: FAILED, not UNKNOWN.
const FATAL_LAB_CHECKS: &[&str] = &["restart_safe", "out_of_order_safe", "newer_version_conflict_safe"];

pub fn verify(input: &VerifyInput) -> VerifyOutput {
    let lab_mode = input.mode == "lab";
    let before = findings(&input.before, input);
    let after = findings(&input.after, input);
    // The baseline is judged on what the lab holds after provisioning (lab mode), never on
    // the input alone: a lab that heals or normalises state on reset cannot verify a plan.
    let base_views: Option<&Vec<EntityView>> = if lab_mode { input.lab_before.as_ref() } else { Some(&input.before) };
    let base: Vec<Finding> = base_views.map(|v| findings(v, input)).unwrap_or_default();
    let base_views: &[EntityView] = base_views.map(Vec::as_slice).unwrap_or(&input.before);
    let mut checks = Vec::new();
    let mut add = |name: &str, passed: bool, executed: bool, required_for: &str, detail: String| {
        checks.push(Check { name: name.into(), passed: passed && executed, required_for: required_for.into(), detail, executed })
    };

    let mismatch = |fs: &[Finding], t: &Target| matches!(cat_of(fs, t), Some(Category::ConfirmedMismatch | Category::PossibleMismatch));
    let lab_read = !lab_mode || input.lab_before.is_some();
    let lab_agrees = !lab_mode || input.targets.iter().all(|t| outcome(&base, t) == outcome(&before, t));
    let baseline = lab_read && lab_agrees && !input.targets.is_empty() && input.targets.iter().all(|t| mismatch(&base, t) && mismatch(&before, t));
    add(
        "baseline_mismatch_observed",
        baseline,
        true,
        "any",
        if !lab_read {
            "lab state was not read back after provisioning".into()
        } else if !lab_agrees {
            format!(
                "the lab does not reproduce the provisioned baseline: lab {:?}, provisioned {:?}",
                input.targets.iter().map(|t| outcome(&base, t)).collect::<Vec<_>>(),
                input.targets.iter().map(|t| outcome(&before, t)).collect::<Vec<_>>()
            )
        } else {
            format!("target outcomes before{}: {:?}", if lab_mode { " (read from the lab)" } else { "" }, input.targets.iter().map(|t| outcome(&base, t)).collect::<Vec<_>>())
        },
    );
    let target_ok = input.targets.iter().all(|t| cat_of(&after, t) == Some(Category::Matched));
    add("target_invariants_pass", target_ok, true, "any", format!("target categories after: {:?}", input.targets.iter().map(|t| cat_of(&after, t)).collect::<Vec<_>>()));
    let reg = regressions(&base, &after, &input.targets);
    add("untouched_invariants_hold", reg.is_empty(), true, "any", if reg.is_empty() { "no new violations on other rules/entities".into() } else { reg.join("; ") });

    // Unaffected controls: captured MATCHED entities outside the case must stay exactly as
    // provisioned and keep passing every rule.
    if input.controls.is_empty() {
        add("controls_unchanged", false, false, "any", "no unaffected control entity was captured".into());
    } else {
        let ids: BTreeSet<&str> = input.controls.iter().map(String::as_str).collect();
        let missing: Vec<&str> = ids.iter().copied().filter(|c| !base_views.iter().any(|v| v.logical_id == *c)).collect();
        let changed = diff_states(base_views, &input.after, Some(&ids));
        let broken: Vec<String> =
            after.iter().filter(|f| ids.contains(f.logical_id.as_str()) && f.category != Category::Matched).map(|f| format!("{} {} → {:?}", f.logical_id, f.rule_id, f.category)).collect();
        let ok = missing.is_empty() && changed.is_empty() && broken.is_empty();
        add(
            "controls_unchanged",
            ok,
            true,
            "any",
            if ok { format!("{} control entities unchanged and matched", ids.len()) } else { format!("missing in lab: {missing:?}; changed fields: {}; rule outcomes: {broken:?}", changed.len()) },
        );
    }
    // No change on valid entities: every non-target entity keeps its exact fields.
    let target_ids: BTreeSet<&str> = input.targets.iter().map(|t| t.logical_id.as_str()).collect();
    let others: BTreeSet<&str> = base_views.iter().chain(&input.after).map(|v| v.logical_id.as_str()).filter(|id| !target_ids.contains(id)).collect();
    let collateral = diff_states(base_views, &input.after, Some(&others));
    add(
        "unaffected_entities_unchanged",
        collateral.is_empty(),
        true,
        "any",
        if collateral.is_empty() {
            format!("{} non-target entities unchanged", others.len())
        } else {
            format!("changed: {}", collateral.iter().map(|c| format!("{} {}.{}", c.logical_id, c.source, c.field)).collect::<Vec<_>>().join(", "))
        },
    );
    let dups = dup_keys(&input.ledger);
    add("no_duplicate_effects", dups.is_empty(), true, "any", format!("ledger keys with >1 accepted effect: {dups:?}"));
    let idem = input.idempotent_after.as_ref().map(|a| state_eq(a, &input.after));
    add(
        "idempotent_repeat",
        idem == Some(true),
        idem.is_some(),
        "any",
        match idem {
            Some(true) => "repeating the plan changed nothing".into(),
            Some(false) => "repeating the plan changed state".into(),
            None => "not executed".into(),
        },
    );
    let live: Vec<&Outbound> = input.outbound.iter().filter(|o| !o.mocked || !(o.target.starts_with("mock://") || o.target.starts_with("lab://"))).collect();
    add("no_live_side_effects", live.is_empty(), true, "any", format!("{} outbound records, {} not mocked/lab", input.outbound.len(), live.len()));
    let fresh = input.fresh_after.as_ref().map(|a| state_eq(a, &input.after));
    add(
        "fresh_rerun_identical",
        fresh == Some(true),
        fresh.is_some(),
        "lab",
        match fresh {
            Some(true) => "fresh run reproduced the same final state".into(),
            Some(false) => "fresh run diverged".into(),
            None => "not executed".into(),
        },
    );
    // Negative control: a known-bad plan must actually run (an accepted effect) and fail.
    // A bad plan that the lab refused, or that changed nothing, proves nothing.
    match input.negative_after.as_ref() {
        None => add("negative_control_fails", false, false, "lab", "no negative control".into()),
        Some(n) => {
            let accepted = input.negative_ledger.as_ref().is_some_and(|l| l.values().any(|c| *c > 0)) || !state_eq(n, base_views);
            if !accepted {
                let why = if input.negative_rejections.is_empty() { "it had no accepted effect".to_string() } else { format!("the lab refused it: {}", input.negative_rejections.join("; ")) };
                add("negative_control_fails", false, false, "lab", format!("negative control was not executed ({why}); the oracle's ability to detect failure is unproven"));
            } else {
                let nf = findings(n, input);
                let detected = input.targets.iter().any(|t| cat_of(&nf, t) != Some(Category::Matched))
                    || !regressions(&base, &nf, &input.targets).is_empty()
                    || input.negative_ledger.as_ref().is_some_and(|l| !dup_keys(l).is_empty());
                add(
                    "negative_control_fails",
                    detected,
                    true,
                    "lab",
                    if detected { "known-bad plan ran and was detected as failing".into() } else { "known-bad plan was NOT detected — oracle cannot be trusted".into() },
                );
            }
        }
    }
    match (&input.restart_after, &input.restart_ledger) {
        (Some(r), l) => {
            let same = state_eq(r, &input.after);
            let d: Vec<&String> = l.as_ref().map(dup_keys).unwrap_or_default();
            add(
                "restart_safe",
                same && d.is_empty(),
                true,
                "lab",
                if same && d.is_empty() {
                    "a handler restart mid-plan and re-delivery reached the same state without duplicate effects".into()
                } else {
                    format!("after restart and re-delivery: same state {same}, duplicate ledger keys {d:?}")
                },
            );
        }
        (None, _) => add("restart_safe", false, false, "lab", "not executed".into()),
    }
    match &input.reorder_after {
        Some(r) => {
            let same = state_eq(r, &input.after);
            let refused_safely = !input.reorder_rejections.is_empty() && regressions(&base, &findings(r, input), &input.targets).is_empty() && diff_states(base_views, r, Some(&others)).is_empty();
            add(
                "out_of_order_safe",
                same || refused_safely,
                true,
                "lab",
                if same {
                    "reverse-order delivery reached the same state".into()
                } else if refused_safely {
                    format!("out-of-order delivery was refused without collateral effects: {}", input.reorder_rejections.join("; "))
                } else {
                    "reverse-order delivery was accepted and reached a different state".into()
                },
            );
        }
        None => add("out_of_order_safe", false, false, "lab", "not executed".into()),
    }
    match (&input.conflict_base, &input.conflict_after) {
        (Some(cb), Some(ca)) => {
            let cf = findings(ca, input);
            let converged = input.targets.iter().all(|t| cat_of(&cf, t) == Some(Category::Matched));
            let refused = !input.conflict_rejections.is_empty() && state_eq(ca, cb);
            let collateral = diff_states(cb, ca, Some(&others));
            let ok = (converged || refused) && collateral.is_empty();
            add(
                "newer_version_conflict_safe",
                ok,
                true,
                "lab",
                if ok {
                    if converged {
                        "after a newer upstream version the plan converged to the newer value".into()
                    } else {
                        format!("the plan was refused as stale after a newer upstream version: {}", input.conflict_rejections.join("; "))
                    }
                } else {
                    format!("after a newer upstream version the plan applied stale or duplicate effects (target matched {converged}, collateral changes {})", collateral.len())
                },
            );
        }
        _ => add("newer_version_conflict_safe", false, false, "lab", "not executed".into()),
    }
    // Every planned action must have been acknowledged by the lab in the main run, and none
    // refused: a plan whose action the lab refused ("nothing to compensate", a stale pin) can
    // reach the target state by accident, but it was not verified as written.
    match (input.actions_planned, input.actions_acknowledged) {
        (Some(planned), Some(acked)) => {
            let ok = planned > 0 && acked == planned && input.main_rejections.is_empty();
            add(
                "all_actions_acknowledged",
                ok,
                true,
                "lab",
                if ok {
                    format!("all {planned} plan actions were acknowledged by the lab")
                } else if input.main_rejections.is_empty() {
                    format!("the lab acknowledged {acked} of {planned} plan actions")
                } else {
                    format!("the lab acknowledged {acked} of {planned} plan actions; refused: {}", input.main_rejections.join("; "))
                },
            );
        }
        _ => add("all_actions_acknowledged", false, false, "lab", "the acknowledgement ledger of the main run was not recorded".into()),
    }
    let lab = lab_mode && input.lab_profile.is_some();
    add("actual_lab_adapter", lab, true, "lab", input.lab_profile.clone().unwrap_or_else(|| "model only".into()));
    // Authority ambiguity is derived here from the rules and the before state; a caller can
    // only add to it (authority_ambiguous), never clear it.
    let ambiguous = ambiguous_authorities(input);
    let authority_ambiguous = input.authority_ambiguous || !ambiguous.is_empty();
    add(
        "authority_unambiguous",
        !authority_ambiguous,
        true,
        "any",
        if ambiguous.is_empty() { if input.authority_ambiguous { "flagged ambiguous by the caller".into() } else { "one applicable authority per target field".into() } } else { ambiguous.join("; ") },
    );

    let failed_any = checks.iter().filter(|c| c.required_for == "any" && c.name != "baseline_mismatch_observed").any(|c| c.executed && !c.passed);
    // A required check that could not run never counts as passed (controls are required
    // only for LAB_VERIFIED: a model may have no captured control).
    let missing_any = checks.iter().any(|c| c.required_for == "any" && !c.executed && c.name != "controls_unchanged");
    let fatal_lab = checks.iter().any(|c| FATAL_LAB_CHECKS.contains(&c.name.as_str()) && c.executed && !c.passed);
    let verdict = if !input.policy_rejections.is_empty() {
        Verdict::PolicyDenied
    } else if authority_ambiguous {
        Verdict::NeedsReview
    } else if !baseline || input.targets.is_empty() {
        Verdict::Unknown
    } else if failed_any {
        Verdict::Failed
    } else if missing_any {
        Verdict::Unknown
    } else if !lab {
        Verdict::ModelOnly
    } else if fatal_lab {
        Verdict::Failed
    } else if checks.iter().all(|c| c.passed) {
        Verdict::LabVerified
    } else {
        Verdict::Unknown
    };
    let note = match verdict {
        Verdict::LabVerified => format!("Verified only in isolated lab profile {}; live state was not changed and may differ.", input.lab_profile.clone().unwrap_or_default()),
        Verdict::ModelOnly => "Reference model only; no actual lab adapter verified this plan.".into(),
        _ => "Not verified.".into(),
    };
    let mut state_digests = BTreeMap::new();
    state_digests.insert("before".to_string(), state_digest(&input.before));
    state_digests.insert("after".to_string(), state_digest(&input.after));
    for (k, v) in [
        ("lab_before", &input.lab_before),
        ("idempotent_after", &input.idempotent_after),
        ("fresh_after", &input.fresh_after),
        ("negative_after", &input.negative_after),
        ("restart_after", &input.restart_after),
        ("reorder_after", &input.reorder_after),
        ("conflict_base", &input.conflict_base),
        ("conflict_after", &input.conflict_after),
    ] {
        if let Some(v) = v {
            state_digests.insert(k.to_string(), state_digest(v));
        }
    }
    VerifyOutput { verdict, checks, before_findings: base, after_findings: after, note, effect_diff: diff_states(base_views, &input.after, None), state_digests }
}
