//! SF-NFR-05 / SF-T-16: the same snapshot, mapping, rules and input give the same match,
//! finding and plan digests across separate engine processes, across rayon thread counts
//! and whatever the order the events are delivered in.

use serde_json::{Value, json};
use std::io::Write;
use std::process::{Command, Stdio};

fn call(v: Value) -> Value {
    let (s, c) = sf_engine::handle(v.to_string().as_bytes());
    assert_eq!(c, 0, "{s}");
    serde_json::from_str(&s).unwrap()
}

/// Run the engine binary in a fresh process with `threads` rayon workers.
fn engine_process(req: &Value, threads: usize) -> String {
    let mut child = Command::new(env!("CARGO_BIN_EXE_sf-engine"))
        .env("RAYON_NUM_THREADS", threads.to_string())
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .expect("spawn sf-engine");
    let body = req.to_string();
    let mut stdin = child.stdin.take().unwrap();
    let writer = std::thread::spawn(move || stdin.write_all(body.as_bytes()));
    let out = child.wait_with_output().expect("engine output");
    writer.join().unwrap().unwrap();
    assert!(out.status.success(), "engine failed: {}", String::from_utf8_lossy(&out.stdout));
    String::from_utf8(out.stdout).unwrap()
}

fn raw(source: &str, et: &str, offset: usize, id: &str, fields: Value, t: &str) -> Value {
    json!({"source": source, "partition": "p0", "offset": offset.to_string(), "event_id": id, "op": "u", "entity_type": et,
           "schema_version": "v1", "fields": fields, "observed_time": t, "event_time": t, "classification": "synthetic"})
}

fn schema(et: &str, key: &[&str], fields: Value) -> Value {
    json!({"entity_type": et, "key": key, "fields": fields, "known_schema_versions": ["v1"], "policy": {"zone": "UTC"}, "clock_uncertainty_ms": 1000})
}

/// Small deterministic generator (no external RNG crate): xorshift64*.
struct Seeded(u64);
impl Seeded {
    fn next(&mut self) -> u64 {
        self.0 ^= self.0 >> 12;
        self.0 ^= self.0 << 25;
        self.0 ^= self.0 >> 27;
        self.0.wrapping_mul(0x2545_F491_4F6C_DD1D)
    }
    fn below(&mut self, n: u64) -> u64 {
        self.next() % n
    }
}

const CITIES: &[&str] = &["Riga", "Tallinn", "Vilnius", "Oslo", "Turku", "Malmo", "Gdansk", "Kaunas"];
const NAMES: &[&str] = &["Acme Ltd", "Zeta Logistics", "Nordic Parts", "Baltic Supply", "Kappa Trading", "Delta Foods", "Orbit Retail", "Polar Goods"];

/// Seeded synthetic input: ERP lines, warehouse reservations (some short, some missing) and
/// CRM records without a crosswalk entry (unmatched, scored by fuzzy matching in parallel).
fn seeded_pipeline(lines: usize, crm: usize, seed: u64) -> (Value, Vec<Value>) {
    let mut rng = Seeded(seed);
    let mut erp = Vec::new();
    let mut wms = Vec::new();
    for i in 0..lines {
        let order = format!("{:06}", 100_000 + i);
        let qty = 1 + rng.below(20);
        let city = CITIES[rng.below(CITIES.len() as u64) as usize];
        let name = format!("{} {}", NAMES[rng.below(NAMES.len() as u64) as usize], rng.below(40));
        erp.push(raw(
            "erp",
            "order_line",
            i,
            &format!("E{i}"),
            json!({"order_no": order, "line": "1", "qty": qty.to_string(), "status": "APPROVED", "name": name, "city": city}),
            "2026-12-20T00:00:00Z",
        ));
        match rng.below(10) {
            0 => {} // missing in the warehouse
            1 => wms.push(raw("warehouse", "reservation", i, &format!("W{i}"), json!({"external_order_id": order, "line_no": "1", "reserved_qty": (qty - 1).to_string()}), "2026-12-20T00:00:05Z")),
            _ => wms.push(raw("warehouse", "reservation", i, &format!("W{i}"), json!({"external_order_id": order, "line_no": "1", "reserved_qty": qty.to_string()}), "2026-12-20T00:00:05Z")),
        }
    }
    let mut crm_records = Vec::new();
    for i in 0..crm {
        let city = CITIES[rng.below(CITIES.len() as u64) as usize];
        let name = format!("{} {}", NAMES[rng.below(NAMES.len() as u64) as usize], rng.below(40));
        crm_records.push(raw("crm", "account", i, &format!("C{i}"), json!({"account_id": format!("C-{i}"), "name": name, "city": city}), "2026-12-20T00:00:01Z"));
    }
    let norm = |et: &str, key: &[&str], fields: Value, records: Vec<Value>| -> Vec<Value> {
        let out = call(json!({"op": "normalize", "salt": "determinism", "schema": schema(et, key, fields), "records": records}));
        assert!(out["ok"]["quarantined"].as_array().unwrap().is_empty(), "{}", out["ok"]["quarantined"]);
        out["ok"]["events"].as_array().unwrap().clone()
    };
    let mut events = norm(
        "order_line",
        &["order_no", "line"],
        json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}, "name": {"type": "string"}, "city": {"type": "string"}}),
        erp,
    );
    events.extend(norm("reservation", &["external_order_id", "line_no"], json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}), wms));
    events.extend(norm("account", &["account_id"], json!({"account_id": {"type": "id"}, "name": {"type": "string"}, "city": {"type": "string"}}), crm_records));
    let rules = json!({
        "version": 1,
        "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
            "erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
            "warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}},
            "crm": {"entityType": "account", "useCrosswalk": true}}}},
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1, "lifecycle": {"field": "status", "in": ["APPROVED"]}}],
        "invariants": [{"id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 120, "requires": ["erp", "warehouse"], "severity": "high"}]
    });
    let req = json!({"op": "pipeline", "rules": rules, "events": events.clone(), "cutoff": "2026-12-20T00:10:00Z",
        "completeness": {"erp": {"status": "complete"}, "warehouse": {"status": "complete"}, "crm": {"status": "complete"}},
        "matching": {"fuzzy": {"enabled": true, "blockingKeys": ["city"], "features": [{"field": "name", "kind": "jaro_winkler"}], "threshold": 0.85, "margin": 0.02, "maxCandidates": 5}},
        "finding_scope": "determinism"});
    (req, events)
}

fn plan_request(finding: &Value) -> Value {
    let refs: Vec<String> = finding["evidence"].as_array().unwrap().iter().map(|e| format!("ev:{}:{}", e["source"].as_str().unwrap(), e["event_id"].as_str().unwrap())).collect();
    json!({"op": "plan", "case_digest": "sha256:case", "findings": [finding],
        "hypotheses": [{"id": format!("h-{}", finding["finding_id"].as_str().unwrap()), "kind": "downstream_processing_failure", "statement": "warehouse dropped items",
            "evidence_class": "MECHANISM_SUPPORTED", "supporting_refs": refs, "origin": "rule", "intervention_candidates": ["replay_event"]}],
        "catalog": {"version": 1, "actions": [
            {"kind": "replay_event", "adapter": "warehouse.replay-reservation@1", "description": "Replay approved ERP order event into the warehouse handler (idempotent by key)",
             "status": "approved", "idempotency": "keyed", "reversible": true, "side_effects": ["lab_state_change", "lab_ack_ledger", "mocked_outbound"],
             "max_entities": 1000, "target_source": "warehouse", "lab_profile": "compose-demo@1",
             "effect": {"op": "reconcile_to_authority", "source": "warehouse", "field": "reserved", "authority_source": "erp", "authority_field": "quantity"}},
            {"kind": "manual_correction", "adapter": "warehouse.direct-set@1", "description": "Directly overwrite reserved quantity",
             "status": "approved", "idempotency": "natural", "reversible": false, "side_effects": ["lab_state_change"], "direct_mutation": true,
             "max_entities": 1000, "target_source": "warehouse", "effect": {"op": "set_param", "source": "warehouse", "field": "reserved", "param": "expected"}}]}})
}

/// SF-NFR-05: one rayon worker vs eight, each in its own engine process: byte-identical
/// pipeline output (match, finding and result digests) and identical plan digests.
#[test]
fn engine_processes_agree_across_thread_counts() {
    let (req, _) = seeded_pipeline(1200, 60, 0x5eed_0001);
    let one = engine_process(&req, 1);
    let eight = engine_process(&req, 8);
    assert_eq!(one, eight, "pipeline output differs between 1 and 8 rayon threads");
    let out: Value = serde_json::from_str(&one).unwrap();
    let ok = &out["ok"];
    let matching = ok["matching"].as_array().unwrap();
    assert!(matching[0]["stats"]["fuzzy_candidates"].as_u64().unwrap() > 0, "the parallel fuzzy path must be exercised: {}", matching[0]["stats"]);
    let findings = ok["reconcile"]["findings"].as_array().unwrap();
    let confirmed = findings.iter().find(|f| f["category"] == "CONFIRMED_MISMATCH").expect("seeded input has mismatches");
    let plan = plan_request(confirmed);
    let p1: Value = serde_json::from_str(&engine_process(&plan, 1)).unwrap();
    let p8: Value = serde_json::from_str(&engine_process(&plan, 8)).unwrap();
    assert!(!p1["ok"]["candidates"].as_array().unwrap().is_empty(), "{p1}");
    assert_eq!(p1["ok"]["digest"], p8["ok"]["digest"]);
    assert_eq!(p1, p8);
}

/// SF-NFR-05: the order in which events are delivered does not change the match digests,
/// the result digest or the findings (in a separate process).
#[test]
fn delivery_order_does_not_change_digests() {
    let (req, events) = seeded_pipeline(300, 20, 0x5eed_0002);
    let a: Value = serde_json::from_str(&engine_process(&req, 4)).unwrap();
    let mut reversed = req.clone();
    let mut evs = events.clone();
    evs.reverse();
    evs.rotate_left(17);
    reversed["events"] = json!(evs);
    let b: Value = serde_json::from_str(&engine_process(&reversed, 2)).unwrap();
    assert_eq!(a["ok"]["digest"], b["ok"]["digest"]);
    assert_eq!(a["ok"]["reconcile"]["digest"], b["ok"]["reconcile"]["digest"]);
    assert_eq!(a["ok"]["reconcile"]["findings"], b["ok"]["reconcile"]["findings"]);
    let digests = |v: &Value| v["ok"]["matching"].as_array().unwrap().iter().map(|m| m["digest"].clone()).collect::<Vec<_>>();
    assert_eq!(digests(&a), digests(&b));
}

proptest::proptest! {
    #![proptest_config(proptest::prelude::ProptestConfig { cases: 24, ..Default::default() })]
    /// SF-NFR-19 (engine): pipeline digests are independent of event order, including
    /// several events of one record with equal timestamps (representative tie-break).
    #[test]
    fn pipeline_digest_independent_of_event_order(seed in 1u64..u64::MAX, rot in 0usize..50) {
        let (req, events) = seeded_pipeline(12, 4, seed);
        let mut more = events.clone();
        // A second warehouse event for line 0 with the same event time and offset-less
        // delivery: only the tie-break decides the representative.
        if let Some(w) = events.iter().find(|e| e["source"] == "warehouse") {
            let mut dup = w.clone();
            dup["event_id"] = json!("W-tie");
            dup["offset"] = json!(null);
            more.push(dup);
        }
        let mut a_req = req.clone();
        a_req["events"] = json!(more.clone());
        let a = call(a_req);
        let mut shuffled = more;
        let n = shuffled.len();
        shuffled.rotate_left(rot % n);
        shuffled.reverse();
        let mut b_req = req;
        b_req["events"] = json!(shuffled);
        let b = call(b_req);
        proptest::prop_assert_eq!(&a["ok"]["digest"], &b["ok"]["digest"]);
        proptest::prop_assert_eq!(&a["ok"]["reconcile"]["findings"], &b["ok"]["reconcile"]["findings"]);
    }
}
