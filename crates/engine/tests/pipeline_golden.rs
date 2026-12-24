//! SF-NFR-01 regression guard: memory work on the batch pipeline must not change any result.
//! A fixed synthetic dataset (matched, mismatched, missing and extra lines, updates, deletes,
//! late events, a deleted-upstream record, a quarantined identity, earlier findings to revise
//! and fuzzy-scored records without a crosswalk entry) is run through the `pipeline` op from
//! an events file, writing findings to a file and inline. The response digests and the bytes
//! of the findings file are pinned: a change to them is a change of results, not of memory.

use serde_json::{Value, json};

fn call(v: &Value) -> Value {
    let (s, c) = sf_engine::handle(v.to_string().as_bytes());
    assert_eq!(c, 0, "{s}");
    serde_json::from_str(&s).unwrap()
}

fn hex(b: &[u8]) -> String {
    sf_canonical::sha256_hex(b)
}

fn raw(source: &str, et: &str, offset: usize, id: &str, op: &str, fields: Value, t: &str) -> Value {
    json!({"source": source, "partition": "p0", "offset": offset.to_string(), "event_id": id, "op": op, "entity_type": et,
           "schema_version": "v1", "fields": fields, "observed_time": t, "event_time": t, "classification": "synthetic"})
}

fn schema(et: &str, key: &[&str], fields: Value) -> Value {
    json!({"entity_type": et, "key": key, "fields": fields, "known_schema_versions": ["v1"], "policy": {"zone": "UTC"}, "clock_uncertainty_ms": 1000})
}

/// xorshift64* (no RNG crate): the dataset is the same on every platform.
struct Seeded(u64);
impl Seeded {
    fn below(&mut self, n: u64) -> u64 {
        self.0 ^= self.0 >> 12;
        self.0 ^= self.0 << 25;
        self.0 ^= self.0 >> 27;
        self.0.wrapping_mul(0x2545_F491_4F6C_DD1D) % n
    }
}

const CITIES: &[&str] = &["Riga", "Tallinn", "Vilnius", "Oslo"];
const NAMES: &[&str] = &["Acme Ltd", "Zeta Logistics", "Nordic Parts", "Baltic Supply"];

fn normalize(et: &str, key: &[&str], fields: Value, records: Vec<Value>) -> (Vec<Value>, Vec<Value>) {
    let out = call(&json!({"op": "normalize", "salt": "golden", "schema": schema(et, key, fields), "records": records}));
    let q = out["ok"]["quarantined"].as_array().unwrap().iter().filter_map(|q| q[1].get("identity").cloned()).filter(|v| !v.is_null()).collect();
    (out["ok"]["events"].as_array().unwrap().clone(), q)
}

fn dataset() -> (Value, Vec<Value>) {
    let mut rng = Seeded(0x5eed_0001);
    let (mut erp, mut wms, mut crm) = (Vec::new(), Vec::new(), Vec::new());
    let t0 = "2026-12-20T00:00:00Z";
    for i in 0..1500usize {
        let order = format!("SO{:06}", i / 3);
        let line = (i % 3 + 1).to_string();
        let qty = 1 + rng.below(40);
        erp.push(raw("erp", "order_line", i, &format!("E{i}"), "u", json!({"order_no": order, "line": line, "qty": qty.to_string(), "status": "APPROVED"}), t0));
        let w = |id: String, q: u64, op: &str, t: &str| raw("warehouse", "reservation", i, &id, op, json!({"external_order_id": order, "line_no": line, "reserved_qty": q.to_string()}), t);
        match rng.below(20) {
            0 => {}                                                                  // missing in the warehouse
            1 => wms.push(w(format!("W{i}"), qty + 2, "u", "2026-12-20T00:00:05Z")), // mismatch
            2 => {
                // corrected after the cutoff: the mismatch at the cutoff stays
                wms.push(w(format!("W{i}"), qty + 1, "u", "2026-12-20T00:00:05Z"));
                wms.push(w(format!("W{i}b"), qty, "u", "2026-12-20T03:00:00Z"));
            }
            3 => {
                // updated before the cutoff: the latest state matches
                wms.push(w(format!("W{i}"), qty + 5, "u", "2026-12-20T00:00:05Z"));
                wms.push(w(format!("W{i}b"), qty, "u", "2026-12-20T00:01:00Z"));
            }
            4 => {
                // deleted in the warehouse before the cutoff
                wms.push(w(format!("W{i}"), qty, "u", "2026-12-20T00:00:05Z"));
                wms.push(w(format!("W{i}d"), qty, "d", "2026-12-20T00:02:00Z"));
            }
            5 => wms.push(w(format!("W{i}"), qty, "u", "2026-12-20T05:00:00Z")), // only seen after the cutoff
            _ => wms.push(w(format!("W{i}"), qty, "u", "2026-12-20T00:00:05Z")),
        }
    }
    for i in 0..40usize {
        // extra reservations with no ERP line
        wms.push(raw("warehouse", "reservation", 5000 + i, &format!("X{i}"), "u", json!({"external_order_id": format!("SX{i:05}"), "line_no": "1", "reserved_qty": "3"}), t0));
    }
    // a reservation whose key does not normalise: quarantined, its identity kept
    wms.push(raw("warehouse", "reservation", 9000, "Q1", "u", json!({"external_order_id": "SO000007", "line_no": "2", "reserved_qty": "not-a-number"}), t0));
    for i in 0..120usize {
        let name = format!("{} {}", NAMES[rng.below(NAMES.len() as u64) as usize], rng.below(10));
        crm.push(raw("crm", "account", i, &format!("C{i}"), "u", json!({"account_id": format!("C-{i}"), "name": name, "city": CITIES[rng.below(CITIES.len() as u64) as usize]}), t0));
    }
    let (mut events, _) = normalize("order_line", &["order_no", "line"], json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}}), erp);
    let (w, quarantined) =
        normalize("reservation", &["external_order_id", "line_no"], json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}), wms);
    events.extend(w);
    events.extend(normalize("account", &["account_id"], json!({"account_id": {"type": "id"}, "name": {"type": "string"}, "city": {"type": "string"}}), crm).0);
    assert!(!quarantined.is_empty(), "the dataset carries a quarantined identity");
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
    let req = json!({"op": "pipeline", "rules": rules, "cutoff": "2026-12-20T00:10:00Z",
        "completeness": {"erp": {"status": "complete"}, "warehouse": {"status": "complete"}, "crm": {"status": "complete"}},
        "matching": {"fuzzy": {"enabled": true, "blockingKeys": ["city"], "features": [{"field": "name", "kind": "jaro_winkler"}], "threshold": 0.85, "margin": 0.02, "maxCandidates": 5}},
        "finding_scope": "golden", "quarantined": quarantined,
        "snapshot_absent": [{"source": "warehouse", "entity_type": "reservation", "key": "SO000011\u{1f}1", "as_of": "2026-12-20T00:05:00Z"}]});
    (req, events)
}

/// Findings of a first run, revised by the second (earlier findings passed in).
fn previous(req: &Value, events: &[Value]) -> Value {
    let mut first = req.clone();
    first["events"] = json!(events);
    first["cutoff"] = json!("2026-12-20T00:00:30Z");
    let out = call(&first);
    let f: Vec<Value> = out["ok"]["reconcile"]["findings"].as_array().unwrap().iter().filter(|f| f["category"] != "MATCHED").cloned().collect();
    assert!(!f.is_empty());
    json!(f)
}

#[test]
fn pipeline_results_are_pinned() {
    let (mut req, events) = dataset();
    req["previous"] = previous(&req, &events);
    let dir = std::env::temp_dir().join(format!("sf-golden-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let ev_path = dir.join("events.jsonl");
    let out_path = dir.join("findings.jsonl");
    std::fs::write(&ev_path, events.iter().map(|e| e.to_string() + "\n").collect::<String>()).unwrap();

    // Inline: findings in the response.
    let mut inline = req.clone();
    inline["events_path"] = json!(ev_path.to_str().unwrap());
    let a = call(&inline);
    // To a file: findings written line by line, none in the response.
    let mut file = inline.clone();
    file["output_path"] = json!(out_path.to_str().unwrap());
    let b = call(&file);
    let written = std::fs::read(&out_path).unwrap();
    // With views in the output the pipeline keeps every view: the same findings and digests.
    let mut views = inline.clone();
    views["include_views"] = json!(true);
    let c = call(&views);
    assert_eq!(c["ok"]["reconcile"], a["ok"]["reconcile"], "views kept or not, the reconciliation is the same");
    assert_eq!(c["ok"]["digest"], a["ok"]["digest"]);
    assert_eq!(c["ok"]["entity_count"], a["ok"]["entity_count"]);
    std::fs::remove_dir_all(&dir).ok();

    let lines: Vec<Value> = String::from_utf8(written.clone()).unwrap().lines().map(|l| serde_json::from_str(l).unwrap()).collect();
    assert_eq!(&json!(lines), &a["ok"]["reconcile"]["findings"], "the findings file holds exactly the inline findings");
    assert!(b["ok"]["reconcile"]["findings"].as_array().unwrap().is_empty());
    let mut rest = b["ok"].clone();
    rest["reconcile"]["findings"] = json!([]);
    let mut rest_a = a["ok"].clone();
    rest_a["reconcile"]["findings"] = json!([]);
    assert_eq!(rest, rest_a, "file output changes nothing else in the response");

    let summary = &b["ok"]["reconcile"]["summary"];
    let got = json!({
        "digest": b["ok"]["digest"],
        "result_digest": b["ok"]["reconcile"]["digest"],
        "lineage_digest": b["ok"]["reconcile"]["lineage_digest"],
        "previous_digest": b["ok"]["reconcile"]["previous_digest"],
        "matching_digests": b["ok"]["matching"].as_array().unwrap().iter().map(|m| m["digest"].clone()).collect::<Vec<_>>(),
        "by_category": summary["by_category"],
        "response_sha256": hex(rest.to_string().as_bytes()),
        "findings_sha256": hex(&written),
        "findings": written.iter().filter(|c| **c == b'\n').count(),
    });
    eprintln!("{got:#}");
    assert_eq!(got, golden());
}

/// Recorded from the pipeline before the memory changes, and re-recorded from main's pipeline
/// (which has no streaming path) after the completeness-before-classification change: the earlier
/// run's in-window agreements are PENDING_WINDOW instead of MATCHED, so the previous findings, their
/// lineage and the revision numbers of this run's findings changed; categories and the result
/// digest did not. Never edit these to make a change pass.
fn golden() -> Value {
    json!({
        "by_category": {"AMBIGUOUS_IDENTITY": 120, "CONFIRMED_MISMATCH": 214, "MATCHED": 1074, "SOURCE_GAP": 212, "UNKNOWN_RULE": 40},
        "digest": "sha256:ed607023327baf15409583a6f76417b411d559568f75a13d34ae93ec8c05b61b",
        "findings": 1660,
        "findings_sha256": "25baaa44ef8f467fbba26aafb6ff2a0d8e7314acf437096559d53fa83e6876e1",
        "lineage_digest": "sha256:f22f0aea0a1212729f0d27778711f541f8cbf5467ba1b2fd05325ec2132daf1a",
        "matching_digests": ["sha256:f3a444dbcbdb020c4f7a459848e0cc9fc11acc2c5cc596f75f10d5402ea967e9"],
        "previous_digest": "sha256:2448f9ed6fba19d0970d775901e187d765d890a2751dc07e52516cb5e47eb000",
        "response_sha256": "306d068eebded9d916639e670ad10377dbbe479e66e733f292ecc52ace1abaa3",
        "result_digest": "sha256:165d0616445fdcdcbc8cd56c3a6af336f233d1b3d7d433d6f2c4104c23233b1f"
    })
}

/// The per-entity (streaming) path and the path that keeps every view give the same
/// reconciliation under the order and completeness semantics: time-ordered rows of a file whose
/// clock-uncertainty intervals overlap (the latest value is unknown), an offset feed with a
/// snapshot re-read (sampled history), and offset gaps that an entity's later change covers or
/// does not.
#[test]
fn streaming_and_materialised_paths_agree_on_order_and_gap_semantics() {
    let at = |p: &str, mut e: Value| {
        e["partition"] = json!(p);
        e
    };
    let erp =
        |i: usize, id: &str, order: &str, qty: &str, t: &str| at("file:erp.csv", raw("erp", "order_line", i, id, "u", json!({"order_no": order, "line": "1", "qty": qty, "status": "APPROVED"}), t));
    let wms = |i: usize, id: &str, op: &str, order: &str, qty: &str, t: &str| {
        at("wp", raw("warehouse", "reservation", i, id, op, json!({"external_order_id": order, "line_no": "1", "reserved_qty": qty}), t))
    };
    let erp_rows = vec![
        // SO1: two rows 400 ms apart with 1 s clock uncertainty: which quantity is latest is unknown
        erp(1, "E1a", "SO1", "5", "2026-12-20T00:00:00Z"),
        erp(2, "E1b", "SO1", "6", "2026-12-20T00:00:00.400Z"),
        erp(3, "E2", "SO2", "4", "2026-12-20T00:00:00Z"),
        erp(4, "E3", "SO3", "7", "2026-12-20T00:00:00Z"),
        erp(5, "E4", "SO4", "8", "2026-12-20T00:00:00Z"),
    ];
    let wms_rows = vec![
        wms(1, "W1", "u", "SO1", "6", "2026-12-20T00:00:01Z"),
        // SO2: an update, then a snapshot re-read of the same entity (sampled history)
        wms(2, "W2", "u", "SO2", "3", "2026-12-20T00:00:01Z"),
        wms(7, "W2r", "r", "SO2", "4", "2026-12-20T00:00:02Z"),
        // SO3: last change after the gap (offsets 3..5): the gap only hides older changes
        wms(10, "W3", "u", "SO3", "7", "2026-12-20T00:00:01Z"),
        // SO4: last change before the gap: its state may be hidden in the gap
        wms(2, "W4", "u", "SO4", "8", "2026-12-20T00:00:01Z"),
    ];
    let (mut events, _) =
        normalize("order_line", &["order_no", "line"], json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}}), erp_rows);
    events
        .extend(normalize("reservation", &["external_order_id", "line_no"], json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}), wms_rows).0);
    let (mut req, _) = dataset();
    req["events"] = json!(events);
    req["quarantined"] = json!([]);
    req["snapshot_absent"] = json!([]);
    req["completeness"] = json!({"erp": {"status": "complete"}, "crm": {"status": "complete"},
        "warehouse": {"status": "gap", "note": "lost offsets", "offset_gaps": [{"partition": "wp", "from": "3", "to": "5"}], "beyond_gaps": {"status": "complete"}}});
    let streamed = call(&req);
    let mut views = req.clone();
    views["include_views"] = json!(true);
    let kept = call(&views);
    assert_eq!(streamed["ok"]["reconcile"], kept["ok"]["reconcile"], "both paths reconcile alike");
    assert_eq!(streamed["ok"]["digest"], kept["ok"]["digest"]);
    let by: std::collections::BTreeMap<String, String> =
        streamed["ok"]["reconcile"]["findings"].as_array().unwrap().iter().map(|f| (f["logical_id"].as_str().unwrap().to_string(), f["category"].as_str().unwrap().to_string())).collect();
    let cat = |order: &str| by.iter().find(|(k, _)| k.contains(order)).map(|(_, c)| c.as_str()).unwrap_or("none").to_string();
    assert_eq!(cat("SO1"), "SOURCE_GAP", "{by:?}");
    assert_eq!(cat("SO3"), "MATCHED", "{by:?}");
    assert_eq!(cat("SO4"), "SOURCE_GAP", "{by:?}");
    let views = kept["ok"]["views"].as_array().map(Vec::len).unwrap_or(0);
    assert!(views > 0, "the materialised run keeps its views");
}
