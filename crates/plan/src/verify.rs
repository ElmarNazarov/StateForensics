//! Reconciliation oracle after recovery (SF-FR-29/30). LAB_VERIFIED requires an actual
//! lab profile plus every guard; a model can at most yield MODEL_ONLY.

use serde::{Deserialize, Serialize};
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

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct VerifyInput {
    /// model | lab
    pub mode: String,
    pub rules: RuleSpec,
    pub cutoff: String,
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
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
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Check {
    pub name: String,
    pub passed: bool,
    pub required_for: String,
    pub detail: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct VerifyOutput {
    pub verdict: Verdict,
    pub checks: Vec<Check>,
    pub before_findings: Vec<Finding>,
    pub after_findings: Vec<Finding>,
    pub note: String,
}

fn findings(views: &[EntityView], input: &VerifyInput) -> Vec<Finding> {
    reconcile(&ReconcileInput {
        rules: input.rules.clone(),
        cutoff: input.cutoff.clone(),
        entities: views.to_vec(),
        completeness: input.completeness.clone(),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    })
    .map(|o| o.findings)
    .unwrap_or_default()
}

fn cat_of(fs: &[Finding], t: &Target) -> Option<Category> {
    fs.iter().find(|f| f.logical_id == t.logical_id && f.rule_id == t.rule_id).map(|f| f.category)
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

fn state_eq(a: &[EntityView], b: &[EntityView]) -> bool {
    let key = |v: &[EntityView]| v.iter().map(|e| (e.logical_id.clone(), e.sources.iter().map(|(s, st)| (s.clone(), st.present, st.fields.clone())).collect::<Vec<_>>())).collect::<BTreeMap<_, _>>();
    key(a) == key(b)
}

pub fn verify(input: &VerifyInput) -> VerifyOutput {
    let before = findings(&input.before, input);
    let after = findings(&input.after, input);
    let mut checks = Vec::new();
    let mut add = |name: &str, passed: bool, required_for: &str, detail: String| checks.push(Check { name: name.into(), passed, required_for: required_for.into(), detail });

    let baseline = input.targets.iter().all(|t| matches!(cat_of(&before, t), Some(Category::ConfirmedMismatch | Category::PossibleMismatch)));
    add("baseline_mismatch_observed", baseline && !input.targets.is_empty(), "any", format!("target categories before: {:?}", input.targets.iter().map(|t| cat_of(&before, t)).collect::<Vec<_>>()));
    let target_ok = input.targets.iter().all(|t| cat_of(&after, t) == Some(Category::Matched));
    add("target_invariants_pass", target_ok, "any", format!("target categories after: {:?}", input.targets.iter().map(|t| cat_of(&after, t)).collect::<Vec<_>>()));
    let is_target = |f: &Finding| input.targets.iter().any(|t| t.logical_id == f.logical_id && t.rule_id == f.rule_id);
    let regressions: Vec<String> = after
        .iter()
        .filter(|f| !is_target(f) && f.category != Category::Matched)
        .filter(|f| before.iter().find(|b| b.logical_id == f.logical_id && b.rule_id == f.rule_id).is_none_or(|b| b.category != f.category))
        .map(|f| format!("{} {} → {:?}", f.logical_id, f.rule_id, f.category))
        .collect();
    add("untouched_invariants_hold", regressions.is_empty(), "any", if regressions.is_empty() { "no new violations on other rules/entities".into() } else { regressions.join("; ") });
    let dups: Vec<&String> = input.ledger.iter().filter(|(_, c)| **c > 1).map(|(k, _)| k).collect();
    add("no_duplicate_effects", dups.is_empty(), "any", format!("ledger keys with >1 accepted effect: {dups:?}"));
    let idem = input.idempotent_after.as_ref().map(|a| state_eq(a, &input.after));
    add(
        "idempotent_repeat",
        idem == Some(true),
        "any",
        match idem {
            Some(true) => "repeating the plan changed nothing".into(),
            Some(false) => "repeating the plan changed state".into(),
            None => "not executed".into(),
        },
    );
    let live: Vec<&Outbound> = input.outbound.iter().filter(|o| !o.mocked || !(o.target.starts_with("mock://") || o.target.starts_with("lab://"))).collect();
    add("no_live_side_effects", live.is_empty(), "any", format!("{} outbound records, {} not mocked/lab", input.outbound.len(), live.len()));
    let fresh = input.fresh_after.as_ref().map(|a| state_eq(a, &input.after));
    add(
        "fresh_rerun_identical",
        fresh == Some(true),
        "lab",
        match fresh {
            Some(true) => "fresh run reproduced the same final state".into(),
            Some(false) => "fresh run diverged".into(),
            None => "not executed".into(),
        },
    );
    let neg = input.negative_after.as_ref().map(|n| {
        let nf = findings(n, input);
        input.targets.iter().any(|t| cat_of(&nf, t) != Some(Category::Matched))
            || nf.iter().any(|f| !is_target(f) && f.category != Category::Matched && before.iter().all(|b| b.logical_id != f.logical_id || b.category != f.category))
    });
    add(
        "negative_control_fails",
        neg == Some(true),
        "lab",
        match neg {
            Some(true) => "known-bad plan was detected as failing".into(),
            Some(false) => "known-bad plan was NOT detected — oracle cannot be trusted".into(),
            None => "no negative control".into(),
        },
    );
    let lab = input.mode == "lab" && input.lab_profile.is_some();
    add("actual_lab_adapter", lab, "lab", input.lab_profile.clone().unwrap_or_else(|| "model only".into()));
    // Authority ambiguity is derived here from the rules and the before state; a caller can
    // only add to it (authority_ambiguous), never clear it.
    let ambiguous = ambiguous_authorities(input);
    let authority_ambiguous = input.authority_ambiguous || !ambiguous.is_empty();
    add(
        "authority_unambiguous",
        !authority_ambiguous,
        "any",
        if ambiguous.is_empty() { if input.authority_ambiguous { "flagged ambiguous by the caller".into() } else { "one applicable authority per target field".into() } } else { ambiguous.join("; ") },
    );

    let failed_any = checks.iter().filter(|c| c.required_for == "any" && c.name != "baseline_mismatch_observed").any(|c| !c.passed);
    let verdict = if !input.policy_rejections.is_empty() {
        Verdict::PolicyDenied
    } else if authority_ambiguous {
        Verdict::NeedsReview
    } else if !baseline || input.targets.is_empty() {
        Verdict::Unknown
    } else if failed_any {
        Verdict::Failed
    } else if !lab {
        Verdict::ModelOnly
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
    VerifyOutput { verdict, checks, before_findings: before, after_findings: after, note }
}
