//! Controlled cause-injection experiments (SF-FR-22, SF-T-21): EXPERIMENT_SUPPORTED is
//! reachable only when the injected run reproduces the case's violation and the control
//! run without injection does not.

mod common;

use common::*;
use sf_diff::reconcile::{Category, EntityView};
use sf_plan::verify::{Outbound, Target};
use sf_plan::{ExperimentInput, evaluate_experiment};

/// Pre-fault state: the upstream event has not been delivered (ERP 0, warehouse 0); ol:2 is
/// an unaffected control entity.
fn pre() -> Vec<EntityView> {
    vec![line("ol:1", 0, 0), line("ol:2", 10, 10)]
}

fn delivered(reserved: i64) -> Vec<EntityView> {
    let mut v = pre();
    set(&mut v, "ol:1", "erp", "quantity", 10);
    set(&mut v, "ol:1", "logistics", "planned", 10);
    set(&mut v, "ol:1", "warehouse", "reserved", reserved);
    v
}

fn input() -> ExperimentInput {
    ExperimentInput {
        rules: rules(),
        cutoff: CUTOFF.into(),
        completeness: completeness(),
        target: Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() },
        hypothesis_kind: "downstream_processing_failure".into(),
        fault: "partial_failure".into(),
        lab_profile: "compose-demo@1".into(),
        fixture_version: "compose-demo@1+fixture.3".into(),
        case_state: views(),
        injected_pre: pre(),
        control_pre: pre(),
        // The handler fails part-way: 8 of 10 reserved, as in the case.
        injected_after: delivered(8),
        control_after: delivered(10),
        fault_acknowledged: true,
        control_fault_free: true,
        outbound: vec![Outbound { channel: "c".into(), target: "mock://outbox".into(), mocked: true }],
    }
}

#[test]
fn reproduced_with_clean_control() {
    let o = evaluate_experiment(&input());
    assert!(o.reproduced, "{:#?}", o.checks);
    assert_eq!(o.expected_outcome, Some((Category::ConfirmedMismatch, "actual_lt_expected".into())));
    assert_eq!(o.injected_outcome, o.expected_outcome);
    assert_eq!(o.control_outcome.as_ref().map(|x| x.0), Some(Category::Matched));
    assert!(o.note.contains("not a claim about what happened historically"));
    assert!(o.note.contains("compose-demo@1+fixture.3"));
    assert_eq!(o.state_digests.len(), 5);
}

#[test]
fn not_reproduced_without_every_condition() {
    let cases: Vec<(&str, ExperimentInput)> = vec![
        ("control also violates", ExperimentInput { control_after: delivered(8), ..input() }),
        ("different mismatch class", ExperimentInput { injected_after: delivered(20), ..input() }),
        ("no violation reproduced", ExperimentInput { injected_after: delivered(10), ..input() }),
        ("violation provisioned in", ExperimentInput { injected_pre: views(), ..input() }),
        (
            "different starting states",
            ExperimentInput {
                control_pre: {
                    let mut v = pre();
                    set(&mut v, "ol:2", "warehouse", "reserved", 9);
                    v
                },
                ..input()
            },
        ),
        ("fault not acknowledged", ExperimentInput { fault_acknowledged: false, ..input() }),
        ("fault in control", ExperimentInput { control_fault_free: false, ..input() }),
        ("case not a mismatch", ExperimentInput { case_state: delivered(10), ..input() }),
        (
            "collateral change",
            ExperimentInput {
                injected_after: {
                    let mut v = delivered(8);
                    set(&mut v, "ol:2", "warehouse", "reserved", 11);
                    v
                },
                ..input()
            },
        ),
        ("live side effect", ExperimentInput { outbound: vec![Outbound { channel: "smtp".into(), target: "smtp://mail".into(), mocked: false }], ..input() }),
    ];
    for (name, i) in cases {
        let o = evaluate_experiment(&i);
        assert!(!o.reproduced, "{name}: {:#?}", o.checks);
        assert!(o.checks.iter().any(|c| !c.passed), "{name}");
    }
}
