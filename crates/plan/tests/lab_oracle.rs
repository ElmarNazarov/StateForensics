//! Lab verification evidence: baseline read from the lab, unaffected controls, non-vacuous
//! negative control, restart / out-of-order / newer-version robustness (SF-FR-28..30,
//! SF-T-26..28, SF-NFR-06).

mod common;

use common::*;
use sf_plan::verify::{Verdict, VerifyInput, verify};

fn check<'a>(o: &'a sf_plan::VerifyOutput, name: &str) -> &'a sf_plan::Check {
    o.checks.iter().find(|c| c.name == name).unwrap_or_else(|| panic!("no check {name}"))
}

#[test]
fn baseline_is_read_from_the_lab() {
    let base = lab_input();
    let ok = verify(&base);
    assert_eq!(ok.verdict, Verdict::LabVerified, "{:#?}", ok.checks);
    assert!(check(&ok, "baseline_mismatch_observed").detail.contains("read from the lab"));

    // Not read back → UNKNOWN.
    let o = verify(&VerifyInput { lab_before: None, ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);
    assert!(check(&o, "baseline_mismatch_observed").detail.contains("not read back"));
    // The lab healed the mismatch on provisioning: the input still shows it, the lab does not.
    let mut healed = views();
    set(&mut healed, "ol:1", "warehouse", "reserved", 10);
    let o = verify(&VerifyInput { lab_before: Some(healed), ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);
    assert!(check(&o, "baseline_mismatch_observed").detail.contains("does not reproduce the provisioned baseline"));
    // A different mismatch class in the lab (over- instead of under-reservation) is not the case.
    let mut other = views();
    set(&mut other, "ol:1", "warehouse", "reserved", 12);
    assert_eq!(verify(&VerifyInput { lab_before: Some(other), ..base }).verdict, Verdict::Unknown);
}

#[test]
fn unaffected_controls_must_be_unchanged() {
    let base = lab_input();
    assert_eq!(base.controls, vec!["ol:2".to_string()]);
    // A control field change that keeps every rule passing still fails the plan.
    let mut touched = base.after.clone();
    touched[1].sources.get_mut("warehouse").unwrap().fields.insert("note".into(), sf_canonical::Value::str("x"));
    let o = verify(&VerifyInput {
        after: touched.clone(),
        idempotent_after: Some(touched.clone()),
        fresh_after: Some(touched.clone()),
        restart_after: Some(touched.clone()),
        reorder_after: Some(touched),
        ..base.clone()
    });
    assert_eq!(o.verdict, Verdict::Failed);
    assert!(!check(&o, "controls_unchanged").passed);
    assert!(!check(&o, "unaffected_entities_unchanged").passed);
    // A control missing from the lab fails.
    let o = verify(&VerifyInput { controls: vec!["ol:9".into()], ..base.clone() });
    assert_eq!(o.verdict, Verdict::Failed);
    // No control captured → LAB_VERIFIED is impossible.
    let o = verify(&VerifyInput { controls: vec![], ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);
    assert!(!check(&o, "controls_unchanged").executed);
}

/// SF-T-28: a negative control that never ran (refused, or no accepted effect) cannot pass.
#[test]
fn negative_control_cannot_pass_vacuously() {
    let base = lab_input();
    // The lab refused every action of the known-bad plan: state unchanged, empty ledger.
    let refused = VerifyInput { negative_after: Some(views()), negative_ledger: Some(Default::default()), negative_rejections: vec!["action 0: 403 direct adapter".into()], ..base.clone() };
    let o = verify(&refused);
    assert_eq!(o.verdict, Verdict::Unknown);
    let c = check(&o, "negative_control_fails");
    assert!(!c.executed && !c.passed);
    assert!(c.detail.contains("the lab refused it"), "{}", c.detail);
    // Accepted but undetected (it happened to land on the right value) → not trusted.
    let mut lucky = base.after.clone();
    lucky[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), sf_canonical::Value::dec(10.into(), None));
    let o = verify(&VerifyInput { negative_after: Some(lucky), ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);
    assert!(check(&o, "negative_control_fails").executed);
    // Detected by duplicate effects in its ledger even when the state looks right.
    let mut dup_view = base.after.clone();
    dup_view[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), sf_canonical::Value::dec(10.into(), None));
    let o = verify(&VerifyInput { negative_after: Some(dup_view), negative_ledger: Some([("n".to_string(), 2)].into()), ..base });
    assert_eq!(o.verdict, Verdict::LabVerified);
}

#[test]
fn restart_reorder_and_newer_version_cases() {
    let base = lab_input();
    let mut wrong = base.after.clone();
    set(&mut wrong, "ol:1", "warehouse", "reserved", 20);
    // Restart: a different state or a duplicate effect after restart fails the plan.
    assert_eq!(verify(&VerifyInput { restart_after: Some(wrong.clone()), ..base.clone() }).verdict, Verdict::Failed);
    assert_eq!(verify(&VerifyInput { restart_ledger: Some([("k1".to_string(), 2)].into()), ..base.clone() }).verdict, Verdict::Failed);
    // Out of order: accepted and divergent fails; refused without collateral effects passes.
    assert_eq!(verify(&VerifyInput { reorder_after: Some(wrong.clone()), ..base.clone() }).verdict, Verdict::Failed);
    let refused = VerifyInput { reorder_after: Some(views()), reorder_rejections: vec!["409 dependency not satisfied".into()], ..base.clone() };
    assert_eq!(verify(&refused).verdict, Verdict::LabVerified, "{:#?}", verify(&refused).checks);
    // Newer upstream version: a stale value (the old quantity) fails; a stale refusal passes.
    let cb = base.conflict_base.clone().unwrap();
    let mut stale = cb.clone();
    set(&mut stale, "ol:1", "warehouse", "reserved", 10);
    let o = verify(&VerifyInput { conflict_after: Some(stale), ..base.clone() });
    assert_eq!(o.verdict, Verdict::Failed);
    assert!(!check(&o, "newer_version_conflict_safe").passed);
    let refused = VerifyInput { conflict_after: Some(cb), conflict_rejections: vec!["409 precondition digest is stale".into()], ..base.clone() };
    assert_eq!(verify(&refused).verdict, Verdict::LabVerified);
    // Any robustness run missing → UNKNOWN, never LAB_VERIFIED.
    for v in [VerifyInput { restart_after: None, ..base.clone() }, VerifyInput { reorder_after: None, ..base.clone() }, VerifyInput { conflict_after: None, ..base.clone() }] {
        assert_eq!(verify(&v).verdict, Verdict::Unknown);
    }
}

#[test]
fn effect_diff_and_state_digests_recorded() {
    let o = verify(&lab_input());
    assert_eq!(o.effect_diff.len(), 1, "{:#?}", o.effect_diff);
    let d = &o.effect_diff[0];
    assert_eq!((d.logical_id.as_str(), d.source.as_str(), d.field.as_str()), ("ol:1", "warehouse", "reserved"));
    assert_eq!(d.before.as_ref().and_then(|v| v.as_decimal()).map(|x| x.0), Some(8.into()));
    assert_eq!(d.after.as_ref().and_then(|v| v.as_decimal()).map(|x| x.0), Some(10.into()));
    for k in ["before", "after", "lab_before", "idempotent_after", "fresh_after", "negative_after", "restart_after", "reorder_after", "conflict_base", "conflict_after"] {
        assert!(o.state_digests.get(k).is_some_and(|d| d.starts_with("sha256:")), "digest {k}: {:?}", o.state_digests.get(k));
    }
}

/// SF-FR-29 / SF-FR-30 / SF-T-28: LAB_VERIFIED needs every planned action acknowledged by the
/// lab in the main run. A refused action (409 "nothing to compensate", a stale pin) or an
/// action the lab never acknowledged makes the verdict UNKNOWN even when the target matches,
/// and a missing acknowledgement ledger never counts as passed.
#[test]
fn refused_or_unacknowledged_actions_block_lab_verified() {
    let base = VerifyInput { actions_planned: Some(2), actions_acknowledged: Some(2), ..lab_input() };
    assert_eq!(verify(&base).verdict, Verdict::LabVerified, "{:#?}", verify(&base).checks);
    assert!(check(&verify(&base), "all_actions_acknowledged").passed);

    let refused = VerifyInput { actions_acknowledged: Some(1), main_rejections: vec!["action 1: warehouse.compensate-overallocation@1 refused: nothing to compensate".into()], ..base.clone() };
    let o = verify(&refused);
    assert_eq!(o.verdict, Verdict::Unknown, "{:#?}", o.checks);
    assert!(check(&o, "target_invariants_pass").passed, "the target matched; only the refusal blocks the verdict");
    let c = check(&o, "all_actions_acknowledged");
    assert!(c.executed && !c.passed && c.detail.contains("nothing to compensate"), "{c:#?}");

    // A refusal recorded even though the count looks complete still blocks.
    let o = verify(&VerifyInput { main_rejections: vec!["action 0: refused".into()], ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);

    // Fewer acknowledgements than planned actions, without a recorded refusal.
    let o = verify(&VerifyInput { actions_acknowledged: Some(1), ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);
    assert!(check(&o, "all_actions_acknowledged").detail.contains("1 of 2"));

    // An empty plan or a missing ledger is never verified.
    assert_eq!(verify(&VerifyInput { actions_planned: Some(0), actions_acknowledged: Some(0), ..base.clone() }).verdict, Verdict::Unknown);
    let o = verify(&VerifyInput { actions_planned: None, actions_acknowledged: None, ..base.clone() });
    assert_eq!(o.verdict, Verdict::Unknown);
    assert!(!check(&o, "all_actions_acknowledged").executed);

    // A model run is unaffected: it is never LAB_VERIFIED anyway.
    let model = VerifyInput { mode: "model".into(), lab_profile: None, actions_planned: None, actions_acknowledged: None, ..base };
    assert_eq!(verify(&model).verdict, Verdict::ModelOnly, "{:#?}", verify(&model).checks);
}
