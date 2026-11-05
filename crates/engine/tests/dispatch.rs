use serde_json::{Value, json};

fn call(v: Value) -> (Value, i32) {
    let (s, c) = sf_engine::handle(v.to_string().as_bytes());
    (serde_json::from_str(&s).unwrap(), c)
}

fn raw(source: &str, et: &str, offset: &str, id: &str, fields: Value, t: &str) -> Value {
    json!({"source": source, "partition": "p0", "offset": offset, "event_id": id, "op": "u", "entity_type": et,
           "schema_version": "v1", "fields": fields, "observed_time": t, "event_time": t, "classification": "synthetic"})
}

fn schema(et: &str, key: &[&str], fields: Value) -> Value {
    json!({"entity_type": et, "key": key, "fields": fields, "known_schema_versions": ["v1"], "policy": {"zone": "UTC"}, "clock_uncertainty_ms": 1000})
}

#[test]
fn unknown_op_and_bad_json() {
    assert_eq!(call(json!({"op": "nope"})).1, 2);
    let (s, c) = sf_engine::handle(b"{not json");
    assert_eq!(c, 2);
    assert!(s.contains("INVALID_INPUT"));
}

/// End-to-end S1 through the pipeline: normalize two sources, match by composite key,
/// reconcile with authority and window; also S2 crosswalk and duplicate redelivery.
#[test]
fn pipeline_s1_end_to_end() {
    let (erp, c1) = call(
        json!({"op": "normalize", "salt": "demo", "schema": schema("order_line", &["order_no", "line"], json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}})),
        "records": [raw("erp", "order_line", "1", "E1", json!({"order_no": "10482", "line": "1", "qty": "10", "status": "APPROVED"}), "2026-12-20T00:00:00Z")]}),
    );
    assert_eq!(c1, 0, "{erp}");
    let (wms, c2) = call(
        json!({"op": "normalize", "salt": "demo", "schema": schema("reservation", &["external_order_id", "line_no"], json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}})),
        "records": [
            raw("warehouse", "reservation", "7", "W1", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "8"}), "2026-12-20T00:00:05Z"),
            raw("warehouse", "reservation", "9", "W1", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "8"}), "2026-12-20T00:00:05Z"),
            raw("warehouse", "reservation", "7", "W9", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "9"}), "2026-12-20T00:00:05Z")
        ]}),
    );
    assert_eq!(c2, 0);
    assert_eq!(wms["ok"]["duplicates"], 1, "redelivery at offset 9 counted");
    assert_eq!(wms["ok"]["quarantined"][0][1]["reason"], "offset_conflict");
    let mut events = erp["ok"]["events"].as_array().unwrap().clone();
    events.extend(wms["ok"]["events"].as_array().unwrap().clone());
    let rules = json!({
        "version": 1,
        "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
            "erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
            "warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}}}}},
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1, "lifecycle": {"field": "status", "in": ["APPROVED"]}}],
        "invariants": [{"id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 120, "requires": ["erp", "warehouse"], "severity": "high"}]
    });
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete, "include_views": true}));
    assert_eq!(c, 0, "{out}");
    let f = &out["ok"]["reconcile"]["findings"][0];
    assert_eq!(f["category"], "CONFIRMED_MISMATCH");
    assert_eq!(f["logical_id"], "order_line:10482|1");
    assert_eq!(f["expected"]["v"], "10");
    assert_eq!(f["actual"]["v"], "8");
    // Determinism (T-16 / NFR-05).
    let (out2, _) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(out["ok"]["digest"], out2["ok"]["digest"]);
    // Early cutoff → pending.
    let (early, _) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T00:01:00Z", "completeness": complete}));
    assert_eq!(early["ok"]["reconcile"]["findings"][0]["category"], "PENDING_WINDOW");
}

/// the state at the cutoff excludes events whose event time lies after the cutoff
/// (beyond the source's clock uncertainty); a later correction does not hide the mismatch.
#[test]
fn pipeline_cutoff_excludes_later_events() {
    let norm = |et: &str, key: &[&str], fields: Value, records: Vec<Value>| {
        let (o, c) = call(json!({"op": "normalize", "salt": "demo", "schema": schema(et, key, fields), "records": records}));
        assert_eq!(c, 0, "{o}");
        o["ok"]["events"].as_array().unwrap().clone()
    };
    let mut events = norm(
        "order_line",
        &["order_no", "line"],
        json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}}),
        vec![raw("erp", "order_line", "1", "E1", json!({"order_no": "10482", "line": "1", "qty": "10", "status": "APPROVED"}), "2026-12-20T00:00:00Z")],
    );
    events.extend(norm(
        "reservation",
        &["external_order_id", "line_no"],
        json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}),
        vec![
            raw("warehouse", "reservation", "7", "W1", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "8"}), "2026-12-20T00:00:05Z"),
            raw("warehouse", "reservation", "8", "W2", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "10"}), "2026-12-20T09:00:00Z"),
        ],
    ));
    let rules = json!({
        "version": 1,
        "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
            "erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
            "warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}}}}},
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1}],
        "invariants": [{"id": "eq", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 120, "requires": ["erp", "warehouse"], "severity": "high"}]
    });
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete", "clock_uncertainty_ms": 1000}});
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete, "include_views": true}));
    assert_eq!(c, 0, "{out}");
    let f = &out["ok"]["reconcile"]["findings"][0];
    assert_eq!(f["category"], "CONFIRMED_MISMATCH", "{out}");
    assert_eq!(f["actual"]["v"], "8");
    assert_eq!(out["ok"]["event_count"], 2, "the post-cutoff correction is not part of the state at the cutoff");
    // Inside the clock uncertainty an event may have happened before the cutoff: kept.
    let (late, _) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T08:59:59.500Z", "completeness": complete}));
    assert_eq!(late["ok"]["event_count"], 3);
}

#[test]
fn validate_rules_reports_errors() {
    let (out, _) =
        call(json!({"op": "validate_rules", "rules": {"invariants": [{"id": "x", "version": 1, "entityType": "e", "status": "draft", "statement": {"op": "eq", "args": []}, "requires": ["a"]}]}}));
    assert_eq!(out["ok"]["valid"], false);
}

#[test]
fn bundle_roundtrip_via_dispatch() {
    let (k, _) = call(json!({"op": "keygen"}));
    let sk = k["ok"]["signing_key"].as_str().unwrap();
    let pk = k["ok"]["public_key"].as_str().unwrap();
    let manifest = json!({"bundle_version": "1", "case_id": "c", "created_at": "2026-12-20T00:00:00Z", "scope": {}, "files": [], "inputs_digest": "sha256:x", "policy": {}, "signature": null});
    let (z, c) = call(json!({"op": "bundle_create", "manifest": manifest, "signing_key": sk, "files": [{"path": "findings.json", "content": "[]", "classification": "synthetic"}]}));
    assert_eq!(c, 0, "{z}");
    let (v, c) = call(json!({"op": "bundle_verify", "zip_b64": z["ok"]["zip_b64"], "trusted_keys": [pk]}));
    assert_eq!(c, 0, "{v}");
    assert_eq!(v["ok"]["files"]["findings.json"], "[]");
}
