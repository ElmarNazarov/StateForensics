//! Plan synthesis exclusions, composition and bounds (SF-FR-25/26, SF-T-25).

mod common;

use common::*;
use serde_json::json;
use sf_plan::catalog::MANUAL_ONLY;
use sf_plan::verify::{Target, Verdict};
use sf_plan::*;

fn recompute_def(depends_on: &[&str]) -> serde_json::Value {
    json!({"kind": "recompute_view", "adapter": "warehouse.recompute-view@1", "description": "Recompute the reservation read view from durable reservations",
           "status": "approved", "idempotency": "natural", "reversible": true, "side_effects": ["lab_state_change"],
           "max_entities": 1000, "target_source": "warehouse", "lab_profile": "compose-demo@1", "depends_on": depends_on,
           "effect": {"op": "copy_field", "source": "warehouse", "field": "reserved_view", "from_source": "warehouse", "from_field": "reserved"}})
}

fn backfill_def() -> serde_json::Value {
    json!({"kind": "rerun_backfill", "adapter": "warehouse.backfill-reservations@1", "description": "Idempotent backfill of reservations from approved ERP lines",
           "status": "approved", "idempotency": "natural", "reversible": true, "side_effects": ["lab_state_change"],
           "max_entities": 1000, "target_source": "warehouse", "lab_profile": "compose-demo@1", "authority": "erp",
           "effect": {"op": "reconcile_to_authority", "source": "warehouse", "field": "reserved", "authority_source": "erp", "authority_field": "quantity"}})
}

fn all_reasons(r: &PlanResult) -> Vec<String> {
    r.rejected.iter().flat_map(|c| c.reasons.clone()).collect()
}

/// T-25: an action that would change the authoritative source is excluded, with the reason.
#[test]
fn t25_authority_target_excluded() {
    let regen_erp = json!({"kind": "regenerate_projection", "adapter": "erp.regenerate-lines@1", "description": "Rebuild ERP quantity from warehouse reservations",
        "status": "approved", "idempotency": "natural", "reversible": true, "side_effects": ["lab_state_change"],
        "max_entities": 1000, "target_source": "erp",
        "effect": {"op": "copy_field", "source": "erp", "field": "quantity", "from_source": "warehouse", "from_field": "reserved"}});
    let r = synthesize(&request(vec![finding()], catalog_of(vec![replay_def(), regen_erp])));
    assert!(r.candidates.iter().all(|c| c.actions.iter().all(|a| a.adapter != "erp.regenerate-lines@1")));
    assert!(all_reasons(&r).iter().any(|x| x.contains("would modify authoritative source erp")), "{:#?}", r.rejected);
}

/// T-25: an action that relies on a different authority than the finding's is excluded.
#[test]
fn t25_bad_declared_authority_excluded() {
    let mut planning = backfill_def();
    planning["adapter"] = json!("warehouse.backfill-from-planning@1");
    planning["authority"] = json!("planning");
    let r = synthesize(&request(vec![finding()], catalog_of(vec![replay_def(), planning])));
    assert!(all_reasons(&r).iter().any(|x| x.contains("bad authority")), "{:#?}", r.rejected);
    assert!(r.candidates.iter().all(|c| c.actions.iter().all(|a| a.adapter != "warehouse.backfill-from-planning@1")));
}

/// T-25: dependencies are composed in order; the reversed order is listed as rejected; a
/// dependency no applicable action provides blocks the candidate; several valid candidates
/// are ranked.
#[test]
fn t25_dependency_order_and_ranking() {
    let f = finding();
    let r = synthesize(&request(vec![f.clone()], catalog_of(vec![replay_def(), recompute_def(&["replay_event"])])));
    let multi = r.candidates.iter().find(|c| c.actions.len() == 2).expect("multi-kind candidate");
    assert_eq!(multi.actions.iter().map(|a| a.kind).collect::<Vec<_>>(), vec![ActionKind::ReplayEvent, ActionKind::RecomputeView]);
    assert_eq!(multi.actions[1].depends_on, vec![0], "recompute depends on the replay before it");
    assert!(r.candidates.len() >= 2);
    assert_eq!(r.candidates.iter().map(|c| c.rank.unwrap()).collect::<Vec<_>>(), (1..=r.candidates.len()).collect::<Vec<_>>());
    assert_eq!(r.candidates[0].actions.len(), 1, "the smaller plan ranks first");
    assert!(all_reasons(&r).iter().any(|x| x.contains("dependency replay_event must run first")), "{:#?}", r.rejected);

    let r = synthesize(&request(vec![f], catalog_of(vec![replay_def(), recompute_def(&["rerun_backfill"])])));
    assert!(all_reasons(&r).iter().any(|x| x.contains("dependency rerun_backfill is not part of the plan")), "{:#?}", r.rejected);
}

/// Multi-kind action sets and alternative orders are generated within the bounds; order-
/// dependent writes to the same field are rejected as conflicts.
#[test]
fn composes_multi_kind_sets_and_alternative_orders() {
    let r = synthesize(&request(vec![finding()], catalog_of(vec![replay_def(), backfill_def()])));
    let pair = r.candidates.iter().find(|c| c.actions.len() == 2 && c.alternative_of.is_none()).expect("combined replay + backfill");
    let kinds: std::collections::BTreeSet<_> = pair.actions.iter().map(|a| a.kind).collect();
    assert_eq!(kinds.len(), 2);
    let alt = r.candidates.iter().find(|c| c.alternative_of.as_deref() == Some(pair.id.as_str())).expect("alternative order");
    assert_eq!(alt.actions.iter().rev().map(|a| a.kind).collect::<Vec<_>>(), pair.actions.iter().map(|a| a.kind).collect::<Vec<_>>());
    assert!(r.generated <= sf_plan::synth::GENERATION_BUDGET);
    assert!(!r.truncated);

    // An additive delta and a convergent replay on the same field conflict.
    let mut add = naive_def();
    add["idempotency"] = json!("keyed");
    let proposal = {
        let base = synthesize(&request(vec![finding()], catalog_of(vec![replay_def()]))).candidates[0].actions.clone();
        let mut delta = base[0].clone();
        delta.kind = ActionKind::CompensatingEvent;
        delta.adapter = "warehouse.naive-redelivery@1".into();
        delta.idempotency_key = "idem-delta".into();
        vec![base[0].clone(), delta]
    };
    let mut req = request(vec![finding()], catalog_of(vec![replay_def(), add]));
    req.proposals = vec![proposal];
    let r = synthesize(&req);
    let p = r.rejected.iter().find(|c| c.id == "proposal-0").expect("conflicting proposal rejected");
    assert!(p.reasons.iter().any(|x| x.contains("conflicting writes to warehouse.reserved")), "{:#?}", p.reasons);
}

/// The per-action max_entities and the plan entity bound are enforced.
#[test]
fn max_entities_enforced() {
    let mut v = views();
    v.push(line("ol:3", 5, 3));
    let fs = findings_for(&v);
    assert_eq!(fs.len(), 2);
    let mut limited = replay_def();
    limited["max_entities"] = json!(1);
    let mut req = request(fs.clone(), catalog_of(vec![limited]));
    req.before = v.clone();
    let r = synthesize(&req);
    assert!(r.candidates.is_empty());
    assert!(all_reasons(&r).iter().any(|x| x.contains("touches 2 entities, above its approved limit 1")), "{:#?}", r.rejected);

    let mut req = request(fs, catalog_of(vec![replay_def()]));
    req.before = v;
    req.constraints.max_entities = 1;
    let r = synthesize(&req);
    assert!(r.candidates.is_empty());
    assert!(all_reasons(&r).iter().any(|x| x.contains("2 entities exceed limit 1")));
    assert_eq!(r.constraints.max_entities, 1);
}

/// Typed preconditions are evaluated against the finding and the frozen case state.
#[test]
fn preconditions_enforced() {
    let mut compensate = replay_def();
    compensate["kind"] = json!("compensating_event");
    compensate["adapter"] = json!("warehouse.compensate-overallocation@1");
    compensate["preconditions"] = json!([{"check": "mismatch_class", "in": ["actual_gt_expected"]}]);
    let mut needs_alloc = replay_def();
    needs_alloc["kind"] = json!("regenerate_projection");
    needs_alloc["adapter"] = json!("warehouse.regenerate-projection@1");
    needs_alloc["preconditions"] = json!([{"check": "field_present", "source": "warehouse", "field": "allocated"}]);
    let mut ok = replay_def();
    ok["preconditions"] = json!([{"check": "source_present", "source": "warehouse"}, {"check": "authority_is", "source": "erp"}, {"check": "mismatch_class", "in": ["actual_lt_expected"]}]);
    let r = synthesize(&request(vec![finding()], catalog_of(vec![ok.clone(), compensate, needs_alloc])));
    assert_eq!(r.candidates.len(), 1, "{:#?}", r.rejected);
    assert_eq!(r.candidates[0].actions[0].adapter, "warehouse.replay-reservation@1");
    let reasons = all_reasons(&r);
    assert!(reasons.iter().any(|x| x.contains("precondition 'mismatch class in [\"actual_gt_expected\"]' does not hold")), "{reasons:#?}");
    assert!(reasons.iter().any(|x| x.contains("precondition 'warehouse.allocated present' does not hold")));

    // Without the frozen case state a state precondition cannot be evaluated → blocked.
    let mut req = request(vec![finding()], catalog_of(vec![ok]));
    req.before = vec![];
    let r = synthesize(&req);
    assert!(r.candidates.is_empty());
    assert!(all_reasons(&r).iter().any(|x| x.contains("cannot be evaluated")));
}

/// Wall-clock, lab-count and candidate bounds (§8.5).
#[test]
fn wall_clock_labs_and_candidate_bounds() {
    let mut slow = replay_def();
    slow["resource"] = json!({"max_seconds": 1000});
    let mut slow_view = recompute_def(&["replay_event"]);
    slow_view["resource"] = json!({"max_seconds": 1000});
    let r = synthesize(&request(vec![finding()], catalog_of(vec![slow, slow_view])));
    assert!(all_reasons(&r).iter().any(|x| x.contains("exceeds the wall-clock bound 1800s")), "{:#?}", r.rejected);
    assert!(r.candidates.iter().all(|c| c.estimated_seconds <= 1800));

    let mut a = replay_def();
    a["lab_profile"] = json!("lab-a@1");
    let mut b = backfill_def();
    b["lab_profile"] = json!("lab-b@1");
    b["depends_on"] = json!(["replay_event"]);
    let mut c = recompute_def(&["rerun_backfill"]);
    c["lab_profile"] = json!("lab-c@1");
    let r = synthesize(&request(vec![finding()], catalog_of(vec![a, b, c])));
    assert!(all_reasons(&r).iter().any(|x| x.contains("needs 3 lab profiles, above the bound 2")), "{:#?}", r.rejected);
    assert!(r.candidates.iter().all(|c| c.lab_profiles.len() <= 2));

    let mut req = request(vec![finding()], catalog_of(vec![replay_def(), backfill_def()]));
    req.constraints.max_candidates = 1;
    let r = synthesize(&req);
    assert_eq!(r.candidates.len(), 1);
    assert!(all_reasons(&r).iter().any(|x| x.contains("candidate bound 1 reached")));
    // A request cannot loosen the hard bounds.
    let mut req = request(vec![finding()], catalog());
    req.constraints = Constraints { max_candidates: 50, max_actions: 1000, max_entities: 5000, max_wall_seconds: 99999, max_labs: 9 };
    assert_eq!(synthesize(&req).constraints, Constraints::default());
}

/// Proposals with forward dependency indices or reused idempotency keys are rejected.
#[test]
fn proposal_dependency_indices_and_keys_checked() {
    let base = synthesize(&request(vec![finding()], catalog_of(vec![replay_def()]))).candidates[0].actions[0].clone();
    let mut fwd = base.clone();
    fwd.depends_on = vec![1];
    let mut dup = base.clone();
    dup.params.insert("note".into(), "again".into());
    let mut req = request(vec![finding()], catalog_of(vec![replay_def()]));
    req.proposals = vec![vec![fwd, base.clone()], vec![base.clone(), dup]];
    let r = synthesize(&req);
    let p0 = r.rejected.iter().find(|c| c.id == "proposal-0").unwrap();
    assert!(p0.reasons.iter().any(|x| x.contains("depends_on index 1 is not an earlier action")), "{:#?}", p0.reasons);
    let p1 = r.rejected.iter().find(|c| c.id == "proposal-1").unwrap();
    assert!(p1.reasons.iter().any(|x| x.contains("idempotency key reused for different actions")), "{:#?}", p1.reasons);
}

/// Manual correction is a human proposal only: listed for review, never executed.
#[test]
fn manual_correction_never_executable() {
    let mut manual = direct_def();
    manual["direct_mutation"] = json!(false);
    manual["adapter"] = json!("warehouse.manual-note@1");
    manual["effect"] = json!({"op": "none"});
    let cat = catalog_of(vec![replay_def(), manual]);
    let r = synthesize(&request(vec![finding()], cat.clone()));
    assert_eq!(r.manual_proposals.len(), 1);
    assert!(r.manual_proposals[0].manual && r.manual_proposals[0].blocked);
    assert!(r.candidates.iter().all(|c| c.actions.iter().all(|a| a.kind != ActionKind::ManualCorrection)));
    let action = r.manual_proposals[0].actions[0].clone();
    assert_eq!(validate_action(&action, &cat, None).unwrap_err(), MANUAL_ONLY);
    // Even with direct mutation allowed by policy a manual correction does not run.
    let mut permissive = cat.clone();
    permissive.allow_direct_mutation = true;
    let sim = simulate(&SimInput {
        before: views(),
        actions: vec![action],
        catalog: permissive,
        rules: rules(),
        cutoff: CUTOFF.into(),
        completeness: completeness(),
        targets: vec![Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() }],
        negative_control: None,
        precondition_hash: None,
        controls: vec![],
    });
    assert_eq!(sim.verify.verdict, Verdict::PolicyDenied);
    assert!(sim.ledger.is_empty());
}

/// Catalog structure is validated before any plan uses it.
#[test]
fn catalog_validation() {
    let mut good = catalog_of(vec![replay_def(), backfill_def(), recompute_def(&["replay_event"])]);
    good.actions[0].rollback = Some(Rollback { kind: ActionKind::RecomputeView, adapter: "warehouse.recompute-view@1".into(), note: "view only".into() });
    assert_eq!(validate_catalog(&good), Vec::<String>::new());

    let mut bad = good.clone();
    bad.actions.push(bad.actions[2].clone());
    bad.actions[1].idempotency = "maybe".into();
    bad.actions[1].side_effects.push("send_email".into());
    bad.actions[1].max_entities = 0;
    bad.actions[2].depends_on = vec![ActionKind::CompensatingEvent];
    bad.actions[0].adapter = "Prod Executor".into();
    bad.actions[0].rollback = Some(Rollback { kind: ActionKind::ReplayEvent, adapter: "missing@1".into(), note: String::new() });
    bad.actions[1].resource.max_seconds = 4000;
    bad.constraints = Some(Constraints { max_candidates: 20, ..Default::default() });
    let errs = validate_catalog(&bad).join("\n");
    for needle in [
        "duplicate kind/adapter",
        "idempotency 'maybe'",
        "side effect 'send_email'",
        "max_entities 0",
        "depends on compensating_event",
        "name@version",
        "rollback replay_event/missing@1",
        "resource.max_seconds 4000",
        "constraints.max_candidates = 20",
    ] {
        assert!(errs.contains(needle), "missing {needle:?} in\n{errs}");
    }
    let mut cyc = catalog_of(vec![replay_def(), recompute_def(&["replay_event"])]);
    cyc.actions[0].depends_on = vec![ActionKind::RecomputeView];
    assert!(validate_catalog(&cyc).iter().any(|e| e.contains("dependency cycle")));
}
