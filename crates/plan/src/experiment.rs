//! Controlled cause-injection experiment oracle (SF-FR-22, SF-T-21). A lab trial provisions
//! a synthetic pre-fault state in which the invariant holds, delivers the upstream event once
//! with the hypothesised fault injected through an approved typed lab fault action and once
//! without it (control). The hypothesis is reproduced only when the injected run shows the
//! same invariant violation (rule, category and mismatch class) as the case, the control run
//! does not, both runs started from the same state, and nothing else changed. The result
//! supports the hypothesis for that lab profile and fixture version only; it is never a claim
//! about what happened historically.

use crate::verify::{Check, Outbound, Target, diff_states, findings_of, outcome, state_digest, state_eq};
use serde::{Deserialize, Serialize};
use sf_diff::RuleSpec;
use sf_diff::reconcile::{Category, Completeness, EntityView};
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ExperimentInput {
    pub rules: RuleSpec,
    pub cutoff: String,
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
    /// The finding's entity and rule, in lab (tokenized) identifiers.
    pub target: Target,
    pub hypothesis_kind: String,
    pub fault: String,
    pub lab_profile: String,
    pub fixture_version: String,
    /// The synthetic case state carrying the observed mismatch (expected outcome).
    pub case_state: Vec<EntityView>,
    /// Lab state read back after provisioning the pre-fault state, per run.
    pub injected_pre: Vec<EntityView>,
    pub control_pre: Vec<EntityView>,
    /// Lab state after delivering the upstream event with / without the injected fault.
    pub injected_after: Vec<EntityView>,
    pub control_after: Vec<EntityView>,
    /// The lab acknowledged injecting the fault in the injected run, and none in the control.
    pub fault_acknowledged: bool,
    #[serde(default)]
    pub control_fault_free: bool,
    #[serde(default)]
    pub outbound: Vec<Outbound>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ExperimentOutput {
    pub reproduced: bool,
    pub checks: Vec<Check>,
    /// (category, mismatch class) of the target in the case, injected and control runs.
    pub expected_outcome: Option<(Category, String)>,
    pub injected_outcome: Option<(Category, String)>,
    pub control_outcome: Option<(Category, String)>,
    pub state_digests: BTreeMap<String, String>,
    pub note: String,
}

pub fn evaluate(input: &ExperimentInput) -> ExperimentOutput {
    let f = |v: &[EntityView]| findings_of(v, &input.rules, &input.cutoff, &input.completeness);
    let (case, ipre, cpre, iafter, cafter) = (f(&input.case_state), f(&input.injected_pre), f(&input.control_pre), f(&input.injected_after), f(&input.control_after));
    let t = &input.target;
    let expected = outcome(&case, t);
    let mut checks = Vec::new();
    let mut add = |name: &str, passed: bool, detail: String| checks.push(Check { name: name.into(), passed, required_for: "experiment".into(), detail, executed: true });

    let case_ok = matches!(expected, Some((Category::ConfirmedMismatch | Category::PossibleMismatch, _)));
    add("case_outcome_known", case_ok, format!("case outcome of the target: {expected:?}"));
    let consistent = outcome(&ipre, t).is_some_and(|o| o.0 == Category::Matched) && outcome(&cpre, t).is_some_and(|o| o.0 == Category::Matched);
    add(
        "pre_fault_consistent",
        consistent,
        format!("target before delivery: injected run {:?}, control run {:?} (the invariant must hold, so a violation cannot be provisioned in)", outcome(&ipre, t), outcome(&cpre, t)),
    );
    let same_start = state_eq(&input.injected_pre, &input.control_pre);
    add(
        "matching_preconditions",
        same_start,
        if same_start { "both runs started from the same provisioned pre-fault state".into() } else { "the injected and control runs started from different states".into() },
    );
    add(
        "fault_injected",
        input.fault_acknowledged && input.control_fault_free,
        format!("lab acknowledged fault {} in the injected run: {}; control run fault-free: {}", input.fault, input.fault_acknowledged, input.control_fault_free),
    );
    let got = outcome(&iafter, t);
    let reproduced_effect = case_ok && got.is_some() && got == expected;
    add("effect_reproduced", reproduced_effect, format!("injected run outcome {got:?}, case outcome {expected:?}"));
    let control = outcome(&cafter, t);
    let control_clean = control.as_ref().is_some_and(|o| o.0 == Category::Matched);
    add("control_not_reproduced", control_clean, format!("control run (same delivery, no fault) outcome {control:?}"));
    let others: BTreeSet<&str> = input.injected_pre.iter().chain(&input.control_pre).map(|v| v.logical_id.as_str()).filter(|id| *id != t.logical_id).collect();
    let collateral = diff_states(&input.injected_pre, &input.injected_after, Some(&others)).len() + diff_states(&input.control_pre, &input.control_after, Some(&others)).len();
    add("unaffected_entities_unchanged", collateral == 0, format!("{collateral} field changes outside the target"));
    let live = input.outbound.iter().filter(|o| !o.mocked || !(o.target.starts_with("mock://") || o.target.starts_with("lab://"))).count();
    add("no_live_side_effects", live == 0, format!("{} outbound records, {live} not mocked/lab", input.outbound.len()));

    let reproduced = checks.iter().all(|c| c.passed);
    let mut state_digests = BTreeMap::new();
    for (k, v) in [
        ("case_state", &input.case_state),
        ("injected_pre", &input.injected_pre),
        ("control_pre", &input.control_pre),
        ("injected_after", &input.injected_after),
        ("control_after", &input.control_after),
    ] {
        state_digests.insert(k.to_string(), state_digest(v));
    }
    let note = if reproduced {
        format!(
            "Fault {} reproduced the {} violation in lab profile {} (fixture {}) under the provisioned synthetic preconditions, and the control run did not: this supports hypothesis {} for that model/fixture only. It is not a claim about what happened historically.",
            input.fault, t.rule_id, input.lab_profile, input.fixture_version, input.hypothesis_kind
        )
    } else {
        format!("Not reproduced in lab profile {} (fixture {}); the hypothesis keeps its evidence class.", input.lab_profile, input.fixture_version)
    };
    ExperimentOutput { reproduced, checks, expected_outcome: expected, injected_outcome: got, control_outcome: control, state_digests, note }
}
