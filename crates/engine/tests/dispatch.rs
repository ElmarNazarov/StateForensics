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

/// The state at the cutoff excludes events whose event time lies after the cutoff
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

/// SF-FR-15 / SF-FR-13: rules whose operands are missing (`in` without `set`,
/// `transition` without `allowed`) or whose decimals do not fit the precision exactly are
/// refused at validation, never evaluated with an empty set or a rounded number.
#[test]
fn validate_rules_refuses_missing_operands_and_inexact_decimals() {
    let inv = |stmt: Value, tol: Option<&str>| {
        let mut i = json!({"id": "x", "version": 1, "entityType": "e", "status": "approved", "statement": stmt, "requires": ["a"]});
        if let Some(t) = tol {
            i["tolerance"] = json!({"abs": t});
        }
        i
    };
    let errors = |rules: Value| {
        let (out, c) = call(json!({"op": "validate_rules", "rules": rules}));
        assert_eq!(c, 0, "{out}");
        (out["ok"]["valid"].as_bool().unwrap(), out["ok"]["errors"].as_array().cloned().unwrap_or_default().iter().map(|e| e.as_str().unwrap_or_default().to_string()).collect::<Vec<_>>().join("; "))
    };
    let field = json!({"field": "status", "source": "a"});
    let (ok, e) = errors(json!({"invariants": [inv(json!({"op": "in", "args": [field]}), None)]}));
    assert!(!ok && e.contains("set"), "{e}");
    let (ok, e) = errors(json!({"invariants": [inv(json!({"op": "transition", "args": [field]}), None)]}));
    assert!(!ok && e.contains("allowed"), "{e}");
    let (ok, e) = errors(json!({"invariants": [inv(json!({"op": "transition", "args": [{"lit": {"t": "str", "v": "NEW"}}], "allowed": [["NEW", "DONE"]]}), None)]}));
    assert!(!ok && e.contains("field"), "{e}");
    // Well-formed counterparts are valid.
    let (ok, e) = errors(json!({"invariants": [inv(json!({"op": "in", "args": [field], "set": [{"t": "str", "v": "NEW"}]}), None)]}));
    assert!(ok, "{e}");
    let (ok, e) = errors(json!({"invariants": [inv(json!({"op": "transition", "args": [field], "allowed": [["NEW", "DONE"]]}), None)]}));
    assert!(ok, "{e}");
    // Inexact decimals: a tolerance and a conversion rate past the 28-digit precision.
    let (ok, e) = errors(json!({"invariants": [inv(json!({"op": "eq", "args": [field, field]}), Some("0.12345678901234567890123456789"))]}));
    assert!(!ok && e.contains("tolerance"), "{e}");
    let (ok, e) = errors(json!({"conversions": [{"from": "USD", "to": "EUR", "rate": "0.12345678901234567890123456789", "version": 1, "status": "approved"}]}));
    assert!(!ok && e.contains("rate"), "{e}");
}

#[test]
fn validate_rules_reports_errors() {
    let (out, _) =
        call(json!({"op": "validate_rules", "rules": {"invariants": [{"id": "x", "version": 1, "entityType": "e", "status": "draft", "statement": {"op": "eq", "args": []}, "requires": ["a"]}]}}));
    assert_eq!(out["ok"]["valid"], false);
    // An authority bounded by validTo need not be listed in requires (it is checked at
    // runtime for cutoffs inside its window); an open-ended one must be.
    let rules = |legacy_to: Option<&str>| {
        let mut legacy = json!({"entityType": "e", "field": "q", "source": "legacy", "version": 1});
        if let Some(t) = legacy_to {
            legacy["validTo"] = json!(t);
        }
        json!({"authorities": [legacy, {"entityType": "e", "field": "q", "source": "erp", "version": 2, "validFrom": "2025-01-01"}],
            "invariants": [{"id": "x", "version": 1, "entityType": "e", "status": "approved", "statement": {"op": "eq", "args": [{"field": "q", "source": "wms"}, {"authority": "q"}]}, "requires": ["erp", "wms"]}]})
    };
    let (ok, _) = call(json!({"op": "validate_rules", "rules": rules(Some("2025-01-01"))}));
    assert_eq!(ok["ok"]["valid"], true, "{ok}");
    let (bad, _) = call(json!({"op": "validate_rules", "rules": rules(None)}));
    assert_eq!(bad["ok"]["valid"], false, "{bad}");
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

/// Parquet copies of bundle tables: requested by `tables`, signed like every member, and
/// read back by `bundle_verify` into the same JSONL bytes (same SHA-256).
#[test]
fn bundle_tables_are_written_as_parquet_and_read_back() {
    let (k, _) = call(json!({"op": "keygen"}));
    let sk = k["ok"]["signing_key"].as_str().unwrap();
    let pk = k["ok"]["public_key"].as_str().unwrap();
    let manifest = json!({"bundle_version": "1", "case_id": "c", "created_at": "2026-12-20T00:00:00Z", "scope": {}, "files": [], "inputs_digest": "sha256:x", "policy": {}, "signature": null});
    let views = "{\"logical_id\":\"order_line:idt_abc\",\"entity_type\":\"order_line\"}\n";
    let (z, c) = call(json!({"op": "bundle_create", "manifest": manifest, "signing_key": sk, "tables": ["views.jsonl"],
        "files": [{"path": "views.jsonl", "content": views, "classification": "sanitized"}]}));
    assert_eq!(c, 0, "{z}");
    let (v, c) = call(json!({"op": "bundle_verify", "zip_b64": z["ok"]["zip_b64"], "trusted_keys": [pk]}));
    assert_eq!(c, 0, "{v}");
    let t = &v["ok"]["tables"]["views.parquet"];
    assert_eq!(t["jsonl"], views);
    assert_eq!(t["digest_match"], true);
    assert_eq!(t["rows"], 1);
}

fn s1_rules() -> Value {
    json!({
        "version": 1,
        "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
            "erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
            "warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}}}}},
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1, "lifecycle": {"field": "status", "in": ["APPROVED"]}}],
        "invariants": [{"id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 120, "requires": ["erp", "warehouse"], "severity": "high"}]
    })
}

/// The warehouse record for 10482|1 has no line number, so its identity is
/// unresolved; the ERP line must not be reported as a confirmed "missing record".
#[test]
fn pipeline_unresolved_counterpart_is_not_confirmed_missing() {
    let (erp, _) = call(
        json!({"op": "normalize", "salt": "demo", "schema": schema("order_line", &["order_no", "line"], json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}})),
        "records": [raw("erp", "order_line", "1", "E1", json!({"order_no": "10482", "line": "1", "qty": "10", "status": "APPROVED"}), "2026-12-20T00:00:00Z")]}),
    );
    let (wms, _) = call(
        json!({"op": "normalize", "salt": "demo", "schema": schema("reservation", &["external_order_id"], json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}})),
        "records": [raw("warehouse", "reservation", "7", "W1", json!({"external_order_id": "10482", "line_no": null, "reserved_qty": "10"}), "2026-12-20T00:00:05Z")]}),
    );
    let mut events = erp["ok"]["events"].as_array().unwrap().clone();
    events.extend(wms["ok"]["events"].as_array().unwrap().clone());
    assert_eq!(events.len(), 2, "{wms}");
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_rules(), "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    let findings = out["ok"]["reconcile"]["findings"].as_array().unwrap();
    let erp_line = findings.iter().find(|f| f["logical_id"] == "order_line:10482|1").expect("finding for the ERP line");
    assert_eq!(erp_line["category"], "AMBIGUOUS_IDENTITY", "{erp_line}");
    assert!(findings.iter().all(|f| f["category"] != "CONFIRMED_MISMATCH"), "{findings:?}");
}

fn validate(rules: Value) -> Vec<String> {
    let (out, c) = call(json!({"op": "validate_rules", "rules": rules}));
    assert_eq!(c, 0, "{out}");
    out["ok"]["errors"].as_array().unwrap().iter().map(|e| e.as_str().unwrap().to_string()).collect()
}

#[test]
fn validate_rules_accepts_s1() {
    assert_eq!(validate(s1_rules()), Vec::<String>::new());
}

/// Every source an invariant reads must be listed in `requires`.
#[test]
fn validate_rules_rejects_unrequired_referenced_source() {
    let mut r = s1_rules();
    r["invariants"][0]["requires"] = json!(["erp"]);
    let errs = validate(r);
    assert!(errs.iter().any(|e| e.contains("warehouse") && e.contains("requires")), "{errs:?}");
}

/// Authority validity bounds must be parseable instants.
#[test]
fn validate_rules_rejects_unparsable_validity() {
    let mut r = s1_rules();
    r["authorities"][0]["validFrom"] = json!("next tuesday");
    let errs = validate(r.clone());
    assert!(errs.iter().any(|e| e.contains("validFrom")), "{errs:?}");
    r["authorities"][0]["validFrom"] = json!("2026-06-01");
    r["authorities"][0]["validTo"] = json!("2026-07-01T00:00:00+02:00");
    assert_eq!(validate(r), Vec::<String>::new());
}

/// One approved version per invariant id.
#[test]
fn validate_rules_rejects_two_approved_versions_of_one_id() {
    let mut r = s1_rules();
    let mut v2 = r["invariants"][0].clone();
    v2["version"] = json!(2);
    r["invariants"].as_array_mut().unwrap().push(v2.clone());
    let errs = validate(r.clone());
    assert!(errs.iter().any(|e| e.contains("warehouse-reserved-eq-erp-qty") && e.contains("approved")), "{errs:?}");
    r["invariants"][1]["status"] = json!("draft");
    assert_eq!(validate(r), Vec::<String>::new());
}

/// The investigation focus keeps upstream events that retained events name by
/// causation or parent span, even when they belong to another entity and share no
/// correlation id; otherwise the graph would call an observed cause "not observed".
#[test]
fn focus_keeps_causation_linked_upstream_events() {
    let (erp, _) = call(json!({"op": "normalize", "schema": schema("order", &["order_no"], json!({"order_no": {"type": "id"}})),
        "records": [raw("erp", "order", "1", "E1", json!({"order_no": "10"}), "2026-12-20T00:00:00Z"),
                    raw("erp", "order", "2", "E2", json!({"order_no": "11"}), "2026-12-20T00:00:00Z")]}));
    let mut header = raw("erp", "order", "3", "E3", json!({"order_no": "12"}), "2026-12-20T00:00:00Z");
    header["span_ref"] = json!("s-erp-1");
    let (erp2, _) = call(json!({"op": "normalize", "schema": schema("order", &["order_no"], json!({"order_no": {"type": "id"}})), "records": [header]}));
    let mut w1 = raw("wms", "reservation", "7", "W1", json!({"order_no": "10", "line": "1"}), "2026-12-20T00:00:05Z");
    w1["causation_ref"] = json!("E1");
    w1["parent_span_ref"] = json!("s-erp-1");
    let (wms, c) = call(json!({"op": "normalize", "schema": schema("reservation", &["order_no", "line"], json!({"order_no": {"type": "id"}, "line": {"type": "id"}})), "records": [w1]}));
    assert_eq!(c, 0, "{wms}");
    let mut events = erp["ok"]["events"].as_array().unwrap().clone();
    events.extend(erp2["ok"]["events"].as_array().unwrap().clone());
    events.extend(wms["ok"]["events"].as_array().unwrap().clone());
    let rules = json!({"version": 1, "entityTypes": {
        "order": {"key": ["order_no"], "sources": {"erp": {"entityType": "order"}}},
        "order_line": {"key": ["order_no", "line"], "sources": {"wms": {"entityType": "reservation"}}}}});
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T00:10:00Z", "include_events": true, "focus": ["order_line:10|1"]}));
    assert_eq!(c, 0, "{out}");
    let ids: Vec<&str> = out["ok"]["events"].as_array().unwrap().iter().map(|e| e["event_id"].as_str().unwrap()).collect();
    assert!(ids.contains(&"E1"), "causation-linked upstream event kept: {ids:?}");
    assert!(ids.contains(&"E3"), "parent-span-linked upstream event kept: {ids:?}");
    assert!(!ids.contains(&"E2"), "unrelated event excluded: {ids:?}");
}

fn norm_events(et: &str, key: &[&str], fields: Value, records: Vec<Value>) -> Vec<Value> {
    let (o, c) = call(json!({"op": "normalize", "salt": "demo", "schema": schema(et, key, fields), "records": records}));
    assert_eq!(c, 0, "{o}");
    o["ok"]["events"].as_array().unwrap().clone()
}

/// A child whose parent ref cannot be resolved is not
/// attached anywhere, so a parent's aggregate over that child source is undecidable
/// (AMBIGUOUS_IDENTITY), never an under-counted sum confirmed as a mismatch.
#[test]
fn unresolved_parent_ref_makes_parent_aggregate_ambiguous() {
    let mut events = norm_events(
        "order",
        &["order_no"],
        json!({"order_no": {"type": "id"}, "total": {"type": "integer"}}),
        vec![raw("erp", "order", "1", "E1", json!({"order_no": "AB12", "total": "50"}), "2026-12-20T00:00:00Z")],
    );
    events.extend(norm_events(
        "line",
        &["order_no", "line"],
        json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "amount": {"type": "integer"}}),
        vec![raw("wms", "line", "1", "W1", json!({"order_no": "ZK-9", "line": "1", "amount": "50"}), "2026-12-20T00:00:00Z")],
    ));
    let rules = json!({
        "version": 1,
        "entityTypes": {
            "order": {"key": ["order_no"], "sources": {"erp": {"entityType": "order"}, "wms": {"entityType": "order", "useCrosswalk": true}}},
            "order_line": {"key": ["order_no", "line"], "parent": {"entityType": "order", "key": ["order_no"]}, "sources": {"wms": {"entityType": "line"}}}},
        "invariants": [{"id": "header-eq-lines", "version": 1, "entityType": "order", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "total", "source": "erp"}, {"children": {"entityType": "order_line", "field": "amount", "source": "wms"}, "agg": "sum"}]},
            "lagSeconds": 0, "requires": ["erp", "wms"]}]
    });
    let complete = json!({"erp": {"status": "complete"}, "wms": {"status": "complete"}});
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-21T00:00:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    let f = out["ok"]["reconcile"]["findings"].as_array().unwrap().iter().find(|f| f["logical_id"] == "order:AB12").cloned().unwrap();
    assert_eq!(f["category"], "AMBIGUOUS_IDENTITY", "{f}");
}

/// A crosswalk entry whose logicalId lacks the '<entityType>:' prefix (the crosswalk schema
/// does not require it) still applies, normalised to the one entity type whose binding
/// for that source uses the crosswalk; with several such entity types it applies to none.
#[test]
fn legacy_unprefixed_crosswalk_logical_id_is_normalised() {
    let mut events = norm_events(
        "customer",
        &["customer_id"],
        json!({"customer_id": {"type": "id"}, "name": {"type": "string"}}),
        vec![raw("erp", "customer", "1", "E1", json!({"customer_id": "42", "name": "Acme"}), "2026-12-20T00:00:00Z")],
    );
    events.extend(norm_events(
        "contact",
        &["crm_id"],
        json!({"crm_id": {"type": "id"}, "name": {"type": "string"}}),
        vec![raw("crm", "contact", "1", "C1", json!({"crm_id": "C-1", "name": "Acme"}), "2026-12-20T00:00:00Z")],
    ));
    let rules = |extra: bool| {
        let mut ets = json!({"customer": {"key": ["customer_id"], "sources": {"erp": {"entityType": "customer"}, "crm": {"entityType": "contact", "useCrosswalk": true}}}});
        if extra {
            ets["account"] = json!({"key": ["crm_id"], "sources": {"crm": {"entityType": "contact", "useCrosswalk": true}}});
        }
        json!({"version": 1, "entityTypes": ets,
            "invariants": [{"id": "name-eq", "version": 1, "entityType": "customer", "status": "approved",
                "statement": {"op": "eq", "args": [{"field": "name", "source": "crm"}, {"field": "name", "source": "erp"}]}, "lagSeconds": 0, "requires": ["erp", "crm"]}]})
    };
    let xw = json!([{"source": "crm", "externalId": "C-1", "logicalId": "42", "status": "approved"}]);
    let complete = json!({"erp": {"status": "complete"}, "crm": {"status": "complete"}});
    let (out, c) = call(json!({"op": "pipeline", "rules": rules(false), "events": events, "crosswalk": xw, "cutoff": "2026-12-21T00:00:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    let f = &out["ok"]["reconcile"]["findings"][0];
    assert_eq!((f["logical_id"].as_str(), f["category"].as_str()), (Some("customer:42"), Some("MATCHED")), "{out}");
    // Ambiguous scope: not applied to either entity type (the record stays unresolved).
    let (out, _) = call(json!({"op": "pipeline", "rules": rules(true), "events": events, "crosswalk": xw, "cutoff": "2026-12-21T00:00:00Z", "completeness": complete}));
    let f = out["ok"]["reconcile"]["findings"].as_array().unwrap().iter().find(|f| f["logical_id"] == "customer:42").cloned().unwrap();
    assert_ne!(f["category"], "MATCHED", "{f}");
}

fn s1_events(wms_time: &str) -> Vec<Value> {
    let mut events = norm_events(
        "order_line",
        &["order_no", "line"],
        json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}}),
        vec![raw("erp", "order_line", "1", "E1", json!({"order_no": "10482", "line": "1", "qty": "10", "status": "APPROVED"}), "2026-12-20T00:00:00Z")],
    );
    events.extend(norm_events(
        "reservation",
        &["external_order_id", "line_no"],
        json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}),
        vec![raw("warehouse", "reservation", "7", "W1", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "10"}), wms_time)],
    ));
    events
}

fn s1_eq_rules() -> Value {
    json!({
        "version": 1,
        "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
            "erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
            "warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}}}}},
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1}],
        "invariants": [{"id": "eq", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 120, "requires": ["erp", "warehouse"], "severity": "high"}]
    })
}

/// A record whose only observations in a source lie after the
/// cutoff is not absent at the cutoff, it is unknown: never "expected record missing in
/// complete source".
#[test]
fn record_observed_only_after_cutoff_is_unknown_not_missing() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": s1_events("2026-12-20T09:00:00Z"), "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    assert_eq!(out["ok"]["event_count"], 1);
    let f = &out["ok"]["reconcile"]["findings"][0];
    assert_eq!(f["category"], "SOURCE_GAP", "{f}");
    assert!(f["reason"].as_str().unwrap().contains("after the cutoff"), "{f}");
}

/// Membership of the latest complete snapshot applies only at cutoffs at or after
/// that snapshot. A key missing from a later snapshot may still have existed at an earlier
/// cutoff, so its state there is unknown, not absent.
#[test]
fn snapshot_absence_applies_only_from_the_snapshot_on() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let absent = json!([{"source": "erp", "entity_type": "order_line", "key": "10482\u{1f}1", "as_of": "2026-12-20T05:00:00Z"}]);
    let events = s1_events("2026-12-20T00:00:05Z");
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete, "snapshot_absent": absent}));
    assert_eq!(c, 0, "{out}");
    let f = &out["ok"]["reconcile"]["findings"][0];
    assert_eq!(f["category"], "SOURCE_GAP", "{f}");
    // From the snapshot on, the deleted row is absent: its events are not used at all.
    let (out, _) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": events, "cutoff": "2026-12-20T06:00:00Z", "completeness": complete, "snapshot_absent": absent}));
    assert_eq!(out["ok"]["event_count"], 1, "{out}");
    assert_eq!(out["ok"]["entity_count"], 1);
}

/// With `include_views`, the pipeline returns the case inputs besides the
/// views (unknown_at_cutoff, unresolved, orphaned). A later `reconcile` of the focused views
/// with them reaches the pipeline's category; without them a record observed only after the
/// cutoff looks absent and the result could be a false "expected record missing".
#[test]
fn case_inputs_let_reconcile_reproduce_the_pipeline_category() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let req = |extra: Value| {
        let mut v = json!({"op": "pipeline", "rules": s1_eq_rules(), "events": s1_events("2026-12-20T09:00:00Z"), "cutoff": "2026-12-20T00:10:00Z",
            "completeness": complete, "include_views": true, "focus": ["order_line:10482|1"]});
        v.as_object_mut().unwrap().extend(extra.as_object().unwrap().clone());
        v
    };
    let (out, c) = call(req(json!({})));
    assert_eq!(c, 0, "{out}");
    assert_eq!(out["ok"]["reconcile"]["findings"][0]["category"], "SOURCE_GAP");
    let ci = &out["ok"]["case_inputs"];
    assert_eq!(ci["unknown_at_cutoff"]["order_line:10482|1"]["sources"], json!(["warehouse"]), "{ci}");
    let views = out["ok"]["views"].clone();
    let (rec, c) = call(json!({"op": "reconcile", "rules": s1_eq_rules(), "cutoff": "2026-12-20T00:10:00Z", "entities": views, "completeness": complete,
        "unknown_at_cutoff": ci["unknown_at_cutoff"], "unresolved": ci["unresolved"], "orphaned": ci["orphaned"]}));
    assert_eq!(c, 0, "{rec}");
    assert_eq!(rec["ok"]["findings"][0]["category"], "SOURCE_GAP", "{rec}");
    // Without include_views (batch reconciliation) the case inputs are not returned.
    let (out, _) = call(req(json!({"include_views": false})));
    assert!(out["ok"].get("case_inputs").is_none(), "{out}");
}

/// Knowledge time (ADR-0004): an event without an event time is known from when it was
/// observed (read). Observed after the cutoff (beyond the clock uncertainty), it is not part
/// of the state at the cutoff, so the record's state there is unknown, never "present".
#[test]
fn event_without_event_time_is_known_from_its_observed_time() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete", "clock_uncertainty_ms": 1000}});
    let strip = |observed: &str| {
        let mut evs = s1_events(observed);
        for e in evs.iter_mut().filter(|e| e["source"] == "warehouse") {
            e["event_time"] = Value::Null;
            e["observed_time"] = json!(observed);
        }
        evs
    };
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": strip("2026-12-20T09:00:00Z"), "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    assert_eq!(out["ok"]["event_count"], 1, "{out}");
    assert_eq!(out["ok"]["reconcile"]["findings"][0]["category"], "SOURCE_GAP");
    // Observed before the cutoff (or within the clock uncertainty after it): projected.
    let (out, _) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": strip("2026-12-20T00:10:00.500Z"), "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(out["ok"]["event_count"], 2, "{out}");
}

fn validate_full(req: Value) -> (Vec<String>, Vec<String>) {
    let mut r = req;
    r["op"] = json!("validate_rules");
    let (out, c) = call(r);
    assert_eq!(c, 0, "{out}");
    let list = |k: &str| out["ok"][k].as_array().unwrap().iter().map(|e| e.as_str().unwrap().to_string()).collect::<Vec<_>>();
    (list("errors"), list("warnings"))
}

/// SF-FR-14 / SF-T-14: two approved authorities for one (entity type, field) whose validity
/// overlaps and whose lifecycles are not exclusive are refused; bounded windows or disjoint
/// states of one lifecycle field are accepted; lifecycle gates on different records are
/// accepted with a warning (both may apply: UNKNOWN_RULE at run time).
#[test]
fn validate_rules_rejects_overlapping_authorities() {
    let with = |extra: Value| {
        let mut r = s1_rules();
        r["authorities"].as_array_mut().unwrap().push(extra);
        r
    };
    let errs = validate(with(json!({"entityType": "order_line", "field": "quantity", "source": "warehouse", "version": 1})));
    assert!(errs.iter().any(|e| e.contains("overlap") && e.contains("order_line.quantity@1 (erp)") && e.contains("(warehouse)")), "{errs:?}");
    // A second version of the same authority overlapping in time is refused too.
    let errs = validate(with(json!({"entityType": "order_line", "field": "quantity", "source": "erp", "version": 2, "lifecycle": {"field": "status", "in": ["APPROVED", "SHIPPED"]}})));
    assert!(errs.iter().any(|e| e.contains("overlap")), "{errs:?}");
    // Disjoint states of one lifecycle field of the same source: exclusive.
    assert_eq!(validate(with(json!({"entityType": "order_line", "field": "quantity", "source": "erp", "version": 2, "lifecycle": {"field": "status", "in": ["DRAFT"]}}))), Vec::<String>::new());
    // Successive validity windows: exclusive.
    let mut seq = s1_rules();
    seq["authorities"][0]["validTo"] = json!("2026-01-01");
    seq["authorities"].as_array_mut().unwrap().push(json!({"entityType": "order_line", "field": "quantity", "source": "erp", "version": 2, "validFrom": "2026-01-01"}));
    assert_eq!(validate(seq), Vec::<String>::new());
    // A draft authority does not count.
    assert_eq!(validate(with(json!({"entityType": "order_line", "field": "quantity", "source": "warehouse", "version": 1, "status": "draft"}))), Vec::<String>::new());
    // Gates on different records: accepted, with a warning.
    let (errs, warns) =
        validate_full(json!({"rules": with(json!({"entityType": "order_line", "field": "quantity", "source": "warehouse", "version": 1, "lifecycle": {"field": "state", "in": ["BOOKED"]}}))}));
    assert!(errs.is_empty(), "{errs:?}");
    assert!(warns.iter().any(|w| w.contains("ambiguous")), "{warns:?}");
}

/// SF-FR-15 / SF-T-13: conversions, tolerances, severities and key normalisations are
/// checked; unknown RuleSpec fields are an input error, not silently dropped.
#[test]
fn validate_rules_checks_conversions_tolerances_and_normalisation() {
    let mut r = s1_rules();
    r["conversions"] = json!([
        {"from": "USD", "to": "EUR", "rate": "0.9", "version": 1, "status": "approved", "validFrom": "2026-01-01", "asOf": "2026-02-01"},
        {"from": "USD", "to": "EUR", "rate": "0.8", "version": 1, "status": "approved", "validFrom": "2026-01-01"},
        {"from": "GBP", "to": "EUR", "rate": "0", "version": 1, "status": "approved"},
        {"from": "CHF", "to": "EUR", "rate": "1.05", "version": 1, "status": "approved", "validTo": "later"}
    ]);
    r["invariants"][0]["tolerance"] = json!({"abs": "-1", "scale": 40});
    r["invariants"][0]["severity"] = json!("urgent");
    r["entityTypes"]["order_line"]["sources"]["erp"]["normalize"] = json!({"order_no": "strip"});
    let errs = validate(r);
    for needle in
        ["validFrom '2026-01-01' and asOf", "two approved rates", "GBP->EUR@1: rate '0'", "validTo 'later'", "tolerance.abs", "tolerance.scale", "severity 'urgent'", "normalize.order_no: 'strip'"]
    {
        assert!(errs.iter().any(|e| e.contains(needle)), "missing '{needle}' in {errs:?}");
    }
    let mut ok = s1_rules();
    ok["conversions"] = json!([
        {"from": "USD", "to": "EUR", "rate": "0.9", "version": 1, "status": "approved", "validFrom": "2026-01-01", "validTo": "2026-07-01"},
        {"from": "USD", "to": "EUR", "rate": "0.8", "version": 1, "status": "approved", "validFrom": "2026-07-01"}
    ]);
    ok["invariants"][0]["tolerance"] = json!({"abs": "0.01", "scale": 2});
    ok["entityTypes"]["order_line"]["sources"]["erp"]["normalize"] = json!({"order_no": "strip-leading-zeros-forbidden"});
    assert_eq!(validate(ok), Vec::<String>::new());
    // Unknown fields: the request is refused with an input error.
    let mut unknown = s1_rules();
    unknown["invariants"][0]["lagSecond"] = json!(5);
    let (out, c) = call(json!({"op": "validate_rules", "rules": unknown}));
    assert_eq!(c, 2, "{out}");
    assert!(out["error"]["message"].as_str().unwrap().contains("lagSecond"), "{out}");
    let mut unknown_binding = s1_rules();
    unknown_binding["entityTypes"]["order_line"]["sources"]["erp"]["keyFields"] = json!(["x"]);
    assert!(validate(unknown_binding.clone()).iter().any(|e| e.contains("keyFields")));
    let (out, c) = call(json!({"op": "pipeline", "rules": unknown_binding, "events": [], "cutoff": "2026-12-20T00:00:00Z"}));
    assert_eq!(c, 2, "{out}");
}

/// SF-FR-15: a negative control is evaluated at validation: the declared known-bad state
/// must be flagged (CONFIRMED_MISMATCH), otherwise the rule set is refused.
#[test]
fn validate_rules_evaluates_negative_control() {
    let control = |reserved: &str, status: &str| {
        let mut r = s1_rules();
        r["invariants"][0]["precondition"] = json!({"op": "eq", "args": [{"field": "status", "source": "erp"}, {"lit": {"t": "str", "v": "APPROVED"}}]});
        r["invariants"][0]["negativeControl"] = json!({"description": "two items lost", "at": "2026-12-20T00:10:00Z", "sources": {
            "erp": {"status": {"t": "str", "v": status}, "quantity": {"t": "dec", "v": "10"}},
            "warehouse": {"reserved": {"t": "dec", "v": reserved}}}});
        r
    };
    assert_eq!(validate(control("8", "APPROVED")), Vec::<String>::new());
    let errs = validate(control("10", "APPROVED"));
    assert!(errs.iter().any(|e| e.contains("negative control 'two items lost'") && e.contains("Matched")), "{errs:?}");
    let errs = validate(control("8", "DRAFT"));
    assert!(errs.iter().any(|e| e.contains("precondition does not hold")), "{errs:?}");
    let mut bad = control("8", "APPROVED");
    bad["invariants"][0]["negativeControl"]["at"] = json!("yesterday");
    assert!(validate(bad).iter().any(|e| e.contains("RFC 3339")));
    let mut missing = s1_rules();
    missing["invariants"][0]["negativeControl"] = json!({});
    assert_eq!(call(json!({"op": "validate_rules", "rules": missing})).1, 2, "a control without `at`/`sources` is malformed");
}

/// SF-NFR-02 / SF-FR-12: fuzzy matching without blocking keys (a global all-pairs block) is
/// refused at validation; a valid policy passes.
#[test]
fn validate_rules_rejects_fuzzy_without_blocking_keys() {
    let fz = |keys: Value| json!({"rules": s1_rules(), "matching": {"fuzzy": {"enabled": true, "blockingKeys": keys, "features": [{"field": "name", "kind": "jaro_winkler"}]}}});
    let (errs, _) = validate_full(fz(json!([])));
    assert!(errs.iter().any(|e| e.contains("blocking key")), "{errs:?}");
    let (errs, _) = validate_full(fz(json!(["city"])));
    assert!(errs.is_empty(), "{errs:?}");
    let (errs, _) = validate_full(json!({"rules": s1_rules(), "matching": {"fuzzy": {"enabled": true, "blockingKeys": ["city"], "features": [{"field": "name", "kind": "soundex"}]}}}));
    assert!(errs.iter().any(|e| e.contains("soundex")), "{errs:?}");
}

/// SF-FR-17: the pipeline keys finding ids by the finding scope it is given; the result
/// digest is the same in every scope.
#[test]
fn pipeline_finding_scope_keys_finding_ids() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let run = |scope: &str| {
        let (out, c) =
            call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": s1_events("2026-12-20T00:00:05Z"), "cutoff": "2026-12-20T00:10:00Z", "completeness": complete, "finding_scope": scope}));
        assert_eq!(c, 0, "{out}");
        out
    };
    let (a, b, none) = (run("rules-a"), run("rules-b"), run(""));
    let id = |o: &Value| o["ok"]["reconcile"]["findings"][0]["finding_id"].as_str().unwrap().to_string();
    assert_ne!(id(&a), id(&b));
    assert_ne!(id(&a), id(&none));
    assert_eq!(a["ok"]["digest"], b["ok"]["digest"]);
    assert_eq!(a["ok"]["reconcile"]["digest"], none["ok"]["reconcile"]["digest"]);
}

/// Outbox/sibling fixture: ERP lines 10482/1 and 10482/2 change in transaction t-1 together
/// with an outbox row O1 (entity "outbox", bound to no logical entity type); the warehouse
/// consumes O1 for both lines (W1 FAILED with 8 of 10, W2 fine); W3 is an unrelated line; the
/// 1C reservation C1 for 10482/1 is matched through a crosswalk entry valid only from 00:00:30.
fn outbox_case() -> (Vec<Value>, Value, Value, Value) {
    let ol = |offset: &str, id: &str, line: &str, qty: &str| {
        let mut r = raw("erp", "order_line", offset, id, json!({"order_no": "10482", "line": line, "qty": qty}), "2026-12-20T00:00:00Z");
        r["transaction_ref"] = json!("t-1");
        r
    };
    let mut events = norm_events(
        "order_line",
        &["order_no", "line"],
        json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}}),
        vec![ol("1", "L1", "1", "10"), ol("2", "L2", "2", "5")],
    );
    let mut o1 = raw("erp", "outbox", "3", "O1", json!({"msg_id": "m-1"}), "2026-12-20T00:00:00Z");
    o1["transaction_ref"] = json!("t-1");
    events.extend(norm_events("outbox", &["msg_id"], json!({"msg_id": {"type": "id"}}), vec![o1]));
    let res = |offset: &str, id: &str, order: &str, line: &str, qty: &str, status: &str, t: &str, cause: Option<&str>| {
        let mut r = raw("warehouse", "reservation", offset, id, json!({"external_order_id": order, "line_no": line, "reserved_qty": qty, "status": status}), t);
        if let Some(c) = cause {
            r["causation_ref"] = json!(c);
        }
        r
    };
    events.extend(norm_events(
        "reservation",
        &["external_order_id", "line_no"],
        json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}, "status": {"type": "string"}}),
        vec![
            res("7", "W1", "10482", "1", "8", "FAILED", "2026-12-20T00:00:05Z", Some("erp:O1")),
            res("8", "W2", "10482", "2", "5", "RESERVED", "2026-12-20T00:00:06Z", Some("erp:O1")),
            res("20", "W3", "10499", "1", "1", "FAILED", "2026-12-20T00:00:07Z", None),
        ],
    ));
    events.extend(norm_events(
        "reservation",
        &["doc"],
        json!({"doc": {"type": "id"}, "reserved_qty": {"type": "integer"}}),
        vec![raw("onec", "reservation", "1", "C1", json!({"doc": "C-77", "reserved_qty": "8"}), "2026-12-20T00:00:10Z")],
    ));
    let rules = json!({
        "version": 1,
        "entityTypes": {"order_line": {"key": ["order_no", "line"], "sources": {
            "erp": {"entityType": "order_line", "fieldMap": {"quantity": "qty"}},
            "warehouse": {"entityType": "reservation", "fieldMap": {"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}},
            "onec": {"entityType": "reservation", "useCrosswalk": true}}}},
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1}],
        "invariants": [{"id": "eq", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 0, "requires": ["erp", "warehouse"], "severity": "high"}]
    });
    let xw = json!([{"source": "onec", "externalId": "C-77", "logicalId": "order_line:10482|1", "status": "approved", "validFrom": "2026-12-20T00:00:30Z"}]);
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}, "onec": {"status": "complete"}});
    (events, rules, xw, complete)
}

/// SF-FR-19 / SF-FR-24: with a focus, the pipeline keeps the outbox row committed with the
/// focused change (a context event bound to no entity type), the downstream effects of the
/// focus' upstream causes (siblings, for graph-linked impact) and returns identity provenance
/// with crosswalk validity; unrelated events stay out. The graph then flags the crosswalk link
/// whose validity does not cover the event time and links change → outbox → consumer.
#[test]
fn focus_keeps_outbox_context_siblings_and_identity_provenance() {
    let (events, rules, xw, complete) = outbox_case();
    let lid = "order_line:10482|1";
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "crosswalk": xw, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete,
        "include_events": true, "focus": [lid]}));
    assert_eq!(c, 0, "{out}");
    let evs = out["ok"]["events"].as_array().unwrap().clone();
    let ids: Vec<&str> = evs.iter().map(|e| e["event_id"].as_str().unwrap()).collect();
    for want in ["L1", "L2", "O1", "W1", "W2", "C1"] {
        assert!(ids.contains(&want), "{want} kept: {ids:?}");
    }
    assert!(!ids.contains(&"W3"), "unrelated event excluded: {ids:?}");
    let o1 = evs.iter().find(|e| e["event_id"] == "O1").unwrap();
    assert!(o1["logical_entity_id"].is_null(), "a context event is attached to no logical entity: {o1}");
    assert_eq!(out["ok"]["focus_truncated"], false);
    let identity = out["ok"]["identity"].as_array().unwrap().clone();
    let link = |src: &str, id: &str| identity.iter().find(|l| l["source"] == src && l["event_id"] == id).cloned().unwrap_or_else(|| panic!("{src}:{id} in {identity:?}"));
    assert_eq!(link("erp", "L1")["method"], "composite");
    assert_eq!(link("onec", "C1")["method"], "crosswalk");
    assert_eq!(link("onec", "C1")["valid_from"], "2026-12-20T00:00:30Z");
    assert_eq!(link("onec", "C1")["logical_id"], lid);
    assert!(identity.iter().all(|l| l["event_id"] != "O1"));

    let (g, c) = call(json!({"op": "graph", "events": evs, "identity": identity, "crosswalk_revision": 4, "focus": [lid]}));
    assert_eq!(c, 0, "{g}");
    let edges = g["ok"]["graph"]["edges"].as_array().unwrap();
    let find = |src: &str, dst: &str, kind: &str| edges.iter().find(|e| e["src"] == src && e["dst"] == dst && e["edge_kind"] == kind).cloned();
    let xl = find("ev:onec:C1", &format!("ent:{lid}"), "identity").expect("identity edge");
    assert_eq!(xl["crosswalk"]["revision"], 4, "{xl}");
    assert_eq!(xl["crosswalk"]["validity"], "outside_validity", "{xl}");
    assert!(xl["conflict_flags"].as_array().unwrap().contains(&json!("crosswalk_invalid")), "{xl}");
    assert!(find("ev:erp:L1", "ev:erp:O1", "outbox").is_some(), "business change → outbox: {edges:?}");
    assert!(find("ev:erp:O1", "ev:warehouse:W1", "explicit_causation").is_some());
    let o1n = g["ok"]["graph"]["nodes"].as_array().unwrap().iter().find(|n| n["id"] == "ev:erp:O1").cloned().unwrap();
    assert_eq!(o1n["kind"], "queue_message");
}

/// SF-FR-21 / SF-FR-22 / SF-FR-24: the explain op returns the divergence point (the failed
/// consumer, earliest in window) and a graph-linked impact that reaches the sibling sharing the
/// outbox message, with its finding status and the scope of the rule-based count.
#[test]
fn explain_returns_divergence_point_and_graph_linked_impact() {
    let (events, rules, xw, complete) = outbox_case();
    let lid = "order_line:10482|1";
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "crosswalk": xw, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete,
        "include_events": true, "focus": [lid]}));
    assert_eq!(c, 0, "{out}");
    let findings = out["ok"]["reconcile"]["findings"].as_array().unwrap().clone();
    let f = findings.iter().find(|f| f["logical_id"] == lid).cloned().unwrap();
    assert_eq!(f["category"], "CONFIRMED_MISMATCH", "{f}");
    let graph = json!({"events": out["ok"]["events"], "identity": out["ok"]["identity"], "findings": [f], "focus": [lid], "completeness": complete, "cutoff": "2026-12-20T00:10:00Z"});
    let (ex, c) = call(json!({"op": "explain", "finding": f, "graph": graph, "all_findings": findings}));
    assert_eq!(c, 0, "{ex}");
    let ok = &ex["ok"];
    assert_eq!(ok["hypotheses"][0]["kind"], "downstream_processing_failure", "{ok}");
    assert_eq!(ok["hypotheses"][0]["evidence_class"], "MECHANISM_SUPPORTED");
    assert_eq!(ok["divergence"]["node"], "ev:warehouse:W1", "{}", ok["divergence"]);
    assert_eq!(ok["divergence"]["kind"], "failure_event");
    assert!(!ok["divergence"]["next_observations"].as_array().unwrap().is_empty());
    let linked = &ok["impact"]["linked"];
    let sib = linked["sample"].as_array().unwrap().iter().find(|e| e["logical_id"] == "order_line:10482|2").cloned().unwrap_or_else(|| panic!("{linked}"));
    assert_eq!(sib["status"], "unaffected", "the sibling's MATCHED finding is reported: {sib}");
    assert!(linked["sample"].as_array().unwrap().iter().all(|e| e["logical_id"] != "order_line:10499|1"), "{linked}");
    assert_eq!(ok["impact"]["scope"]["rule"], "eq@1");
}

/// SF-FR-24 / SF-T-23: without the sibling findings of the run the impact count covers the
/// focus only, so it is never reported as complete.
#[test]
fn explain_without_sibling_findings_reports_incomplete_impact() {
    let (events, rules, xw, complete) = outbox_case();
    let lid = "order_line:10482|1";
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "crosswalk": xw, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete,
        "include_events": true, "focus": [lid]}));
    assert_eq!(c, 0, "{out}");
    let f = out["ok"]["reconcile"]["findings"].as_array().unwrap().iter().find(|f| f["logical_id"] == lid).cloned().unwrap();
    let graph = json!({"events": out["ok"]["events"], "identity": out["ok"]["identity"], "findings": [f], "focus": [lid], "completeness": complete, "cutoff": "2026-12-20T00:10:00Z"});
    let (ex, c) = call(json!({"op": "explain", "finding": f, "graph": graph}));
    assert_eq!(c, 0, "{ex}");
    let impact = &ex["ok"]["impact"];
    assert_eq!(impact["complete"], false, "{impact}");
    assert!(impact["statement"].as_str().unwrap().contains("unknown"), "{impact}");
}

fn wms_schema() -> Value {
    schema("reservation", &["external_order_id", "line_no"], json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}))
}

fn erp_events(lines: &[(&str, &str)]) -> Vec<Value> {
    let recs = lines
        .iter()
        .enumerate()
        .map(|(i, (no, qty))| raw("erp", "order_line", &(i + 1).to_string(), &format!("E{i}"), json!({"order_no": no, "line": "1", "qty": qty, "status": "APPROVED"}), "2026-12-20T00:00:00Z"))
        .collect();
    norm_events("order_line", &["order_no", "line"], json!({"order_no": {"type": "id"}, "line": {"type": "id"}, "qty": {"type": "integer"}, "status": {"type": "string"}}), recs)
}

/// A quarantined record keeps the identity of its entity when its key fields normalise: an
/// event with the key fields only, salted like the accepted events of the source.
#[test]
fn quarantined_record_with_a_valid_key_keeps_its_identity() {
    let recs = json!([
        raw("warehouse", "reservation", "1", "W1", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "10"}), "2026-12-20T00:00:05Z"),
        raw("warehouse", "reservation", "2", "W2", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "8", "replay_of": "W1"}), "2026-12-20T00:00:30Z"),
        raw("warehouse", "reservation", "3", "W3", json!({"line_no": "1", "reserved_qty": "8", "replay_of": "W1"}), "2026-12-20T00:00:40Z"),
    ]);
    let (out, c) = call(json!({"op": "normalize", "salt": "demo", "schema": wms_schema(), "records": recs}));
    assert_eq!(c, 0, "{out}");
    let q = out["ok"]["quarantined"].as_array().unwrap();
    assert_eq!(q.len(), 2, "{out}");
    let id = &q[0][1]["identity"];
    assert_eq!(q[0][1]["reason"], "undeclared_field");
    assert_eq!(id["source_key_ref"], out["ok"]["events"][0]["source_key_ref"], "{id}");
    assert_eq!(id["fields"], json!({"external_order_id": {"t": "id", "v": "10482"}, "line_no": {"t": "id", "v": "1"}}), "{id}");
    assert_eq!(id["event_time"], "2026-12-20T00:00:30.000Z");
    // Without its key the record identifies no entity: no identity, the type-level gap stays.
    assert!(q[1][1].get("identity").is_none_or(Value::is_null), "{}", q[1][1]);
}

fn quarantine_case(late_time: &str) -> (Vec<Value>, Vec<Value>) {
    let mut events = erp_events(&[("10482", "10"), ("10483", "5")]);
    let recs = json!([
        raw("warehouse", "reservation", "1", "W1", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "10"}), "2026-12-20T00:00:05Z"),
        raw("warehouse", "reservation", "2", "W2", json!({"external_order_id": "10483", "line_no": "1", "reserved_qty": "5"}), "2026-12-20T00:00:05Z"),
        raw("warehouse", "reservation", "3", "W3", json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": "15", "merged_from": "10484"}), late_time),
    ]);
    let (out, c) = call(json!({"op": "normalize", "salt": "demo", "schema": wms_schema(), "records": recs}));
    assert_eq!(c, 0, "{out}");
    events.extend(out["ok"]["events"].as_array().unwrap().iter().cloned());
    let stubs = out["ok"]["quarantined"].as_array().unwrap().iter().map(|q| q[1]["identity"].clone()).collect();
    (events, stubs)
}

/// A newer record of an entity was quarantined: the entity's state in that source is
/// unknown, so an agreeing older value is SOURCE_GAP, never MATCHED. Other entities of the
/// source keep their result.
#[test]
fn quarantined_newer_record_makes_an_agreeing_entity_a_source_gap() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let (events, stubs) = quarantine_case("2026-12-20T00:00:30Z");
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": events, "quarantined": stubs, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete, "include_views": true}));
    assert_eq!(c, 0, "{out}");
    let by: std::collections::BTreeMap<String, Value> = out["ok"]["reconcile"]["findings"].as_array().unwrap().iter().map(|f| (f["logical_id"].as_str().unwrap().to_string(), f.clone())).collect();
    let f = &by["order_line:10482|1"];
    assert_eq!(f["category"], "SOURCE_GAP", "{f}");
    assert!(f["reason"].as_str().unwrap().contains("quarantined"), "{f}");
    assert_eq!(by["order_line:10483|1"]["category"], "MATCHED");
    // The case inputs carry the quarantine, so a later reconcile of the views agrees.
    assert_eq!(out["ok"]["case_inputs"]["unknown_at_cutoff"]["order_line:10482|1"]["quarantined"], json!(["warehouse"]), "{}", out["ok"]["case_inputs"]);
    // Without the quarantined identities the older agreeing value would read as MATCHED.
    let (out, _) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(out["ok"]["reconcile"]["findings"][0]["category"], "MATCHED");
}

/// A quarantined record whose event time lies after the cutoff (plus clock uncertainty) is
/// not part of the state at the cutoff and changes nothing there.
#[test]
fn quarantined_record_after_the_cutoff_leaves_the_state_at_the_cutoff() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let (events, stubs) = quarantine_case("2026-12-20T09:00:00Z");
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": events, "quarantined": stubs, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    for f in out["ok"]["reconcile"]["findings"].as_array().unwrap() {
        assert_eq!(f["category"], "MATCHED", "{f}");
    }
}

/// Within one partition with declared offsets, state follows the offset order, not event
/// time: a replay at a later offset that re-applies an older value (older event time) is
/// the current state.
#[test]
fn declared_offset_order_wins_over_event_time() {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let mut events = erp_events(&[("10482", "10")]);
    let w = |off: &str, id: &str, qty: &str, t: &str| {
        let mut r = raw("warehouse", "reservation", off, id, json!({"external_order_id": "10482", "line_no": "1", "reserved_qty": qty}), t);
        r["observed_time"] = json!("2026-12-20T00:05:00Z");
        r
    };
    let recs = json!([w("101", "W1", "7", "2026-12-20T00:00:30Z"), w("104", "W2", "10", "2026-12-20T00:01:30Z"), w("140", "W3", "7", "2026-12-20T00:00:30Z")]);
    let (out, c) = call(json!({"op": "normalize", "salt": "demo", "schema": wms_schema(), "records": recs}));
    assert_eq!(c, 0, "{out}");
    events.extend(out["ok"]["events"].as_array().unwrap().iter().cloned());
    let (out, c) = call(json!({"op": "pipeline", "rules": s1_eq_rules(), "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete, "include_views": true}));
    assert_eq!(c, 0, "{out}");
    let f = &out["ok"]["reconcile"]["findings"][0];
    assert_eq!(f["category"], "CONFIRMED_MISMATCH", "{f}");
    assert_eq!(f["actual"], json!({"t": "dec", "v": "7"}), "{f}");
    let wh = out["ok"]["views"].as_array().unwrap().iter().find(|v| v["logical_id"] == "order_line:10482|1").unwrap()["sources"]["warehouse"].clone();
    assert_eq!(wh["order_basis"], "offset", "{wh}");
}

fn key_case(erp_key: &str, wms_key: &str, normalize: Option<&str>) -> Value {
    let complete = json!({"erp": {"status": "complete"}, "warehouse": {"status": "complete"}});
    let mut events = erp_events(&[(erp_key, "10"), ("10483", "5")]);
    events.extend(norm_events(
        "reservation",
        &["external_order_id", "line_no"],
        json!({"external_order_id": {"type": "id"}, "line_no": {"type": "id"}, "reserved_qty": {"type": "integer"}}),
        vec![
            raw("warehouse", "reservation", "1", "W1", json!({"external_order_id": wms_key, "line_no": "1", "reserved_qty": "10"}), "2026-12-20T00:00:05Z"),
            raw("warehouse", "reservation", "2", "W2", json!({"external_order_id": "10483", "line_no": "1", "reserved_qty": "5"}), "2026-12-20T00:00:05Z"),
        ],
    ));
    let mut rules = s1_eq_rules();
    if let Some(n) = normalize {
        rules["entityTypes"]["order_line"]["sources"]["erp"]["normalize"] = json!({"order_no": n});
        rules["entityTypes"]["order_line"]["sources"]["warehouse"]["normalize"] = json!({"order_no": n});
    }
    let (out, c) = call(json!({"op": "pipeline", "rules": rules, "events": events, "cutoff": "2026-12-20T00:10:00Z", "completeness": complete}));
    assert_eq!(c, 0, "{out}");
    out
}

fn categories(out: &Value) -> std::collections::BTreeMap<String, String> {
    out["ok"]["reconcile"]["findings"].as_array().unwrap().iter().map(|f| (f["logical_id"].as_str().unwrap().to_string(), f["category"].as_str().unwrap().to_string())).collect()
}

/// A key that differs from another only by a confusable character of another script
/// (Cyrillic Ka for Latin K) is not proof that either record is missing: both entities are
/// AMBIGUOUS_IDENTITY, never CONFIRMED_MISMATCH.
#[test]
fn confusable_keys_are_ambiguous_not_missing() {
    let out = key_case("KND-4410", "\u{41a}ND-4410", None);
    let got = categories(&out);
    assert_eq!(got["order_line:KND-4410|1"], "AMBIGUOUS_IDENTITY", "{got:?}");
    assert_eq!(got["order_line:\u{41a}ND-4410|1"], "AMBIGUOUS_IDENTITY", "{got:?}");
    assert_eq!(got["order_line:10483|1"], "MATCHED", "{got:?}");
    let conflicts = &out["ok"]["matching"][0]["conflicts"];
    assert!(conflicts.as_array().unwrap().iter().any(|c| c["kind"] == "confusable_key"), "{conflicts}");
}

/// NFC and NFD spellings of one key are canonically equivalent: without an approved
/// normalisation they are AMBIGUOUS_IDENTITY (not silently merged, not missing); with the
/// approved `nfc` key normalisation they are one entity.
#[test]
fn canonically_equivalent_keys_are_ambiguous_unless_nfc_is_approved() {
    let (nfc, nfd) = ("CAF\u{c9}-12", "CAFE\u{301}-12");
    let got = categories(&key_case(nfc, nfd, None));
    assert_eq!(got[&format!("order_line:{nfc}|1")], "AMBIGUOUS_IDENTITY", "{got:?}");
    assert_eq!(got[&format!("order_line:{nfd}|1")], "AMBIGUOUS_IDENTITY", "{got:?}");
    let got = categories(&key_case(nfc, nfd, Some("nfc")));
    assert_eq!(got[&format!("order_line:{nfc}|1")], "MATCHED", "{got:?}");
    assert_eq!(got.len(), 2, "{got:?}");
}

/// ASCII look-alikes (O and 0) are distinct identifiers in ASCII key schemes: they are not
/// flagged, so the existing result (a confirmed missing record) stays.
#[test]
fn ascii_lookalike_keys_are_not_flagged() {
    let got = categories(&key_case("A-10", "A-1O", None));
    assert_eq!(got["order_line:A-10|1"], "CONFIRMED_MISMATCH", "{got:?}");
}
