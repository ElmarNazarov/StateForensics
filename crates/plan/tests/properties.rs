//! Property tests of plan synthesis: dependency order, authority, conflicts and bounds hold
//! for every candidate over random catalogs and findings (SF-NFR-19 plan part).

mod common;

use common::*;
use proptest::prelude::*;
use serde_json::json;
use sf_plan::*;
use std::collections::{BTreeMap, BTreeSet};

const KINDS: [&str; 5] = ["replay_event", "regenerate_projection", "rerun_backfill", "compensating_event", "recompute_view"];

#[derive(Debug, Clone)]
struct DefSpec {
    kind: usize,
    target: usize,
    field: usize,
    effect: usize,
    idem: usize,
    deps: Vec<usize>,
    max_entities: usize,
    seconds: u64,
    lab: usize,
}

fn def_spec() -> impl Strategy<Value = DefSpec> {
    (0..5usize, 0..3usize, 0..2usize, 0..3usize, 0..3usize, proptest::collection::vec(0..5usize, 0..3), 1..4usize, 1..900u64, 0..4usize)
        .prop_map(|(kind, target, field, effect, idem, deps, max_entities, seconds, lab)| DefSpec { kind, target, field, effect, idem, deps, max_entities, seconds, lab })
}

fn to_def(i: usize, d: &DefSpec) -> serde_json::Value {
    let target = ["warehouse", "erp", "logistics"][d.target];
    let field = ["reserved", "reserved_view"][d.field];
    let effect = match d.effect {
        0 => json!({"op": "reconcile_to_authority", "source": target, "field": field, "authority_source": "erp", "authority_field": "quantity"}),
        1 => json!({"op": "add_param", "source": target, "field": field, "param": "delta"}),
        _ => json!({"op": "copy_field", "source": target, "field": field, "from_source": "erp", "from_field": "quantity"}),
    };
    let deps: Vec<&str> = d.deps.iter().filter(|k| **k != d.kind).map(|k| KINDS[*k]).collect();
    let idempotency = ["keyed", "natural", "unknown"][d.idem];
    json!({"kind": KINDS[d.kind], "adapter": format!("gen.action-{i}@1"), "description": "generated", "status": "approved",
           "idempotency": idempotency, "reversible": i.is_multiple_of(2), "side_effects": ["lab_state_change"],
           "max_entities": d.max_entities, "target_source": target, "effect": effect, "depends_on": deps,
           "lab_profile": if d.lab == 0 { serde_json::Value::Null } else { json!(format!("lab-{}@1", d.lab)) },
           "resource": {"max_seconds": d.seconds}})
}

fn lines(n: usize) -> Vec<sf_diff::reconcile::EntityView> {
    (0..n).map(|i| line(&format!("ol:{i}"), 10 + i as i64, 3)).collect()
}

proptest! {
    #![proptest_config(ProptestConfig { cases: 96, ..ProptestConfig::default() })]

    #[test]
    fn every_candidate_respects_order_authority_conflicts_and_bounds(
        specs in proptest::collection::vec(def_spec(), 1..6),
        n in 1..4usize,
        max_candidates in 1..11usize,
        max_entities in 1..5usize,
    ) {
        let cat = catalog_of(specs.iter().enumerate().map(|(i, d)| to_def(i, d)).collect());
        let v = lines(n);
        let fs = findings_for(&v);
        prop_assume!(!fs.is_empty());
        let mut req = request(fs.clone(), cat.clone());
        req.before = v;
        req.constraints.max_candidates = max_candidates;
        req.constraints.max_entities = max_entities;
        let r = synthesize(&req);
        let c = &r.constraints;
        prop_assert!(r.candidates.len() <= c.max_candidates);
        prop_assert!(r.generated <= sf_plan::synth::GENERATION_BUDGET);
        for (rank, cand) in r.candidates.iter().enumerate() {
            prop_assert_eq!(cand.rank, Some(rank + 1));
            prop_assert!(!cand.blocked && cand.reasons.is_empty());
            prop_assert!(!cand.actions.is_empty());
            prop_assert!(cand.actions.len() <= c.max_actions);
            prop_assert!(cand.touched_entities <= c.max_entities);
            prop_assert!(cand.estimated_seconds <= c.max_wall_seconds);
            prop_assert!(cand.lab_profiles.len() <= c.max_labs);
            prop_assert!(cand.idempotency_known);
            let mut keys = BTreeSet::new();
            let mut per_def: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
            let mut additive: BTreeMap<(&str, &str, &str), usize> = BTreeMap::new();
            let mut writers: BTreeMap<(&str, &str, &str), BTreeSet<&str>> = BTreeMap::new();
            for (i, a) in cand.actions.iter().enumerate() {
                let def = cat.actions.iter().find(|d| d.adapter == a.adapter).unwrap();
                prop_assert!(a.kind != ActionKind::ManualCorrection);
                // Authority: no valid candidate writes the finding's authoritative source.
                let f = fs.iter().find(|f| f.logical_id == a.logical_id).unwrap();
                prop_assert_ne!(f.authority.as_deref(), Some(def.target_source.as_str()));
                // Dependency order: every required kind runs earlier, indices point backwards.
                for k in &def.depends_on {
                    prop_assert!(cand.actions[..i].iter().any(|x| x.kind == *k), "{:?} before {}", k, a.adapter);
                }
                prop_assert!(a.depends_on.iter().all(|j| *j < i));
                prop_assert!(keys.insert(a.idempotency_key.clone()), "duplicate idempotency key");
                per_def.entry(def.adapter.as_str()).or_default().insert(a.logical_id.as_str());
                if let Some((s, fld)) = def.effect.writes() {
                    writers.entry((a.logical_id.as_str(), s, fld)).or_default().insert(def.adapter.as_str());
                    if matches!(def.effect, ModelEffect::AddParam { .. }) {
                        *additive.entry((a.logical_id.as_str(), s, fld)).or_default() += 1;
                    }
                }
            }
            for (adapter, lids) in &per_def {
                let def = cat.actions.iter().find(|d| d.adapter == *adapter).unwrap();
                prop_assert!(lids.len() <= def.max_entities);
            }
            // Conflicts: an additive write never shares a field with another adapter's write.
            for (k, n) in &additive {
                prop_assert!(*n == 0 || writers[k].len() == 1, "additive conflict on {:?}", k);
            }
        }
        // Deterministic and reproducible.
        let again = synthesize(&req);
        prop_assert_eq!(&again.digest, &r.digest);
        prop_assert_eq!(again.candidates.iter().map(|c| c.id.clone()).collect::<Vec<_>>(), r.candidates.iter().map(|c| c.id.clone()).collect::<Vec<_>>());
        // Every assessed action set is either a candidate or a rejection with a reason.
        prop_assert!(r.rejected.iter().all(|c| c.blocked && !c.reasons.is_empty()));
    }

    #[test]
    fn catalog_dependency_cycles_are_reported(specs in proptest::collection::vec(def_spec(), 1..6)) {
        let cat = catalog_of(specs.iter().enumerate().map(|(i, d)| to_def(i, d)).collect());
        let kinds: BTreeSet<ActionKind> = cat.actions.iter().map(|d| d.kind).collect();
        let errors = validate_catalog(&cat);
        // Reference cycle detection by repeated removal of kinds with no remaining dependency.
        let mut left = kinds.clone();
        loop {
            let free: Vec<ActionKind> = left.iter().copied().filter(|k| cat.actions.iter().filter(|d| d.kind == *k).all(|d| d.depends_on.iter().all(|x| !left.contains(x) || !kinds.contains(x)))).collect();
            if free.is_empty() { break; }
            for k in free { left.remove(&k); }
        }
        prop_assert_eq!(!left.is_empty(), errors.iter().any(|e| e.contains("dependency cycle")), "{:?}", errors);
    }
}
