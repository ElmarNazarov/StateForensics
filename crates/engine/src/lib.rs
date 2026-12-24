//! JSON request dispatcher for the deterministic engine. Requests: `{"op": "...", ...}`.
//! Responses: `{"ok": ...}` or `{"error": {"code", "message"}}` with exit codes 0 / 2.

pub mod pipeline;
pub mod validate;

use base64::Engine;
use serde::Deserialize;
use serde_json::{Value as J, json};
use sf_artifact::{BundleFile, BundleLimits, Manifest, create_bundle_with_tables, generate_keypair, verify_bundle};

pub const ENGINE_VERSION: &str = env!("CARGO_PKG_VERSION");

fn err(code: &str, msg: impl std::fmt::Display) -> (String, i32) {
    (json!({"error": {"code": code, "message": msg.to_string()}}).to_string(), 2)
}

fn ok(v: J) -> (String, i32) {
    (json!({"ok": v, "engine_version": ENGINE_VERSION}).to_string(), 0)
}

fn parse<T: for<'de> Deserialize<'de>>(v: J) -> Result<T, (String, i32)> {
    serde_json::from_value(v).map_err(|e| err("INVALID_INPUT", e))
}

macro_rules! tryp {
    ($e:expr) => {
        match $e {
            Ok(v) => v,
            Err(e) => return e,
        }
    };
}

#[derive(Deserialize)]
struct BundleCreate {
    manifest: Manifest,
    files: Vec<BundleFile>,
    signing_key: String,
    /// JSONL members that also get a Parquet copy.
    #[serde(default)]
    tables: Vec<String>,
}

#[derive(Deserialize)]
struct BundleVerify {
    zip_b64: String,
    #[serde(default)]
    trusted_keys: Vec<String>,
}

#[derive(Deserialize)]
struct Explain {
    finding: sf_diff::Finding,
    graph: sf_graph::GraphInput,
    #[serde(default)]
    all_findings: Vec<sf_diff::Finding>,
    #[serde(default)]
    incomplete_sources: Vec<String>,
    #[serde(default)]
    experiments: Vec<sf_graph::Experiment>,
    #[serde(default)]
    ai_proposals: Vec<sf_graph::Hypothesis>,
}

pub fn handle(input: &[u8]) -> (String, i32) {
    let req: J = match serde_json::from_slice(input) {
        Ok(v) => v,
        Err(e) => return err("INVALID_INPUT", format!("request is not JSON: {e}")),
    };
    let op = req.get("op").and_then(J::as_str).unwrap_or("").to_string();
    match op.as_str() {
        "version" => ok(
            json!({"version": ENGINE_VERSION, "ops": ["normalize", "match", "project", "reconcile", "pipeline", "graph", "explain", "plan", "simulate", "verify", "experiment", "validate_rules", "validate_catalog", "keygen", "bundle_create", "bundle_verify"]}),
        ),
        "normalize" => {
            let r: pipeline::NormalizeReq = tryp!(parse(req));
            ok(serde_json::to_value(pipeline::normalize(&r)).unwrap())
        }
        "match" => {
            let r: sf_match::MatchInput = tryp!(parse(req));
            ok(serde_json::to_value(sf_match::run(&r)).unwrap())
        }
        "project" => {
            #[derive(Deserialize)]
            struct P {
                events: Vec<sf_canonical::CanonicalEvent>,
            }
            let r: P = tryp!(parse(req));
            ok(serde_json::to_value(sf_diff::project_events(&r.events)).unwrap())
        }
        "reconcile" => {
            #[derive(Deserialize)]
            struct R {
                #[serde(flatten)]
                input: sf_diff::ReconcileInput,
                #[serde(default)]
                finding_scope: String,
            }
            let r: R = tryp!(parse(req));
            match sf_diff::reconcile::reconcile_with(&r.input, &sf_diff::reconcile::ReconcileOptions { finding_scope: r.finding_scope }) {
                Ok(o) => ok(serde_json::to_value(o).unwrap()),
                Err(e) => err("INVALID_INPUT", e),
            }
        }
        "pipeline" => {
            let r: pipeline::PipelineReq = tryp!(parse(req));
            match pipeline::run(&r) {
                Ok(o) => ok(serde_json::to_value(o).unwrap()),
                Err(e) => err("INVALID_INPUT", e),
            }
        }
        "graph" => {
            let r: sf_graph::GraphInput = tryp!(parse(req));
            let g = sf_graph::build(&r);
            let t = sf_graph::timeline(&g);
            ok(json!({"graph": g, "timeline": t}))
        }
        "explain" => {
            let r: Explain = tryp!(parse(req));
            let g = sf_graph::build(&r.graph);
            let ex = sf_graph::explain_case(&r.finding, &g, &r.experiments);
            // Without the run's other findings the count covers the focus only: never complete.
            let siblings_missing = r.all_findings.is_empty();
            let all = if siblings_missing { vec![r.finding.clone()] } else { r.all_findings };
            // Linked impact follows the rule-based hypotheses' evidence only (AI proposals are
            // grounded but never widen the impact set).
            let mut impact = sf_graph::impact_scope_linked(&r.finding, &all, &r.incomplete_sources, &g, &ex.hypotheses);
            if siblings_missing {
                impact.complete = false;
                impact.statement = format!("At least {} entities affected; the other findings of the run were not supplied, so the total is unknown", impact.affected_count);
            }
            let mut hyps = ex.hypotheses;
            let (ai_ok, ai_rejected) = sf_graph::ground_proposals(r.ai_proposals, &g);
            hyps.extend(ai_ok);
            ok(json!({"hypotheses": hyps, "rejected_ai": ai_rejected, "impact": impact, "divergence": ex.divergence, "graph_digest": g.digest}))
        }
        "plan" => {
            let r: sf_plan::PlanRequest = tryp!(parse(req));
            ok(serde_json::to_value(sf_plan::synthesize(&r)).unwrap())
        }
        "simulate" => {
            let r: sf_plan::SimInput = tryp!(parse(req));
            ok(serde_json::to_value(sf_plan::simulate(&r)).unwrap())
        }
        "verify" => {
            let r: sf_plan::VerifyInput = tryp!(parse(req));
            ok(serde_json::to_value(sf_plan::verify(&r)).unwrap())
        }
        "experiment" => {
            let r: sf_plan::ExperimentInput = tryp!(parse(req));
            ok(serde_json::to_value(sf_plan::evaluate_experiment(&r)).unwrap())
        }
        "validate_catalog" => {
            #[derive(Deserialize)]
            struct V {
                catalog: J,
            }
            let r: V = tryp!(parse(req));
            let errors = match serde_json::from_value::<sf_plan::Catalog>(r.catalog) {
                Ok(c) => sf_plan::validate_catalog(&c),
                Err(e) => vec![format!("catalog: {e}")],
            };
            ok(json!({"valid": errors.is_empty(), "errors": errors}))
        }
        "validate_rules" => {
            #[derive(Deserialize)]
            struct V {
                rules: sf_diff::RuleSpec,
                #[serde(default)]
                matching: Option<pipeline::MatchingSpec>,
            }
            let r: V = tryp!(parse(req));
            let rep = validate::validate_rules(&r.rules, r.matching.as_ref());
            ok(json!({"valid": rep.errors.is_empty(), "errors": rep.errors, "warnings": rep.warnings}))
        }
        "keygen" => {
            let (sk, pk) = generate_keypair();
            ok(json!({"signing_key": sk, "public_key": pk}))
        }
        "bundle_create" => {
            let r: BundleCreate = tryp!(parse(req));
            match create_bundle_with_tables(r.manifest, &r.files, &r.tables, &r.signing_key) {
                Ok(z) => ok(json!({"zip_b64": base64::engine::general_purpose::STANDARD.encode(z)})),
                Err(e) => err("POLICY_DENIED", e),
            }
        }
        "bundle_verify" => {
            let r: BundleVerify = tryp!(parse(req));
            let bytes = match base64::engine::general_purpose::STANDARD.decode(&r.zip_b64) {
                Ok(b) => b,
                Err(e) => return err("INVALID_INPUT", e),
            };
            match verify_bundle(&bytes, &r.trusted_keys, BundleLimits::default()) {
                Ok(v) => ok(serde_json::to_value(v).unwrap()),
                Err(e) => err("INVALID_INPUT", e),
            }
        }
        other => err("UNSUPPORTED", format!("unknown op '{other}'")),
    }
}
