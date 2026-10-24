use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize, Hash)]
#[serde(rename_all = "snake_case")]
pub enum ActionKind {
    ReplayEvent,
    RegenerateProjection,
    RerunBackfill,
    CompensatingEvent,
    RecomputeView,
    ManualCorrection,
}

/// Effect of an action in the reference state model.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(tag = "op", rename_all = "snake_case")]
pub enum ModelEffect {
    /// Bring `field` of `source` to the authoritative value (idempotent handler semantics).
    ReconcileToAuthority { source: String, field: String, authority_source: String, authority_field: String },
    /// Add `params[param]` to `field` (re-applies an event's delta; idempotent only with keys).
    AddParam { source: String, field: String, param: String },
    /// Overwrite `field` with `params[param]` (direct mutation).
    SetParam { source: String, field: String, param: String },
    /// No modeled state change (proposal only).
    None,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ActionDef {
    pub kind: ActionKind,
    /// Approved typed adapter id, e.g. `warehouse.replay-reservation@1`.
    pub adapter: String,
    pub description: String,
    pub status: String,
    /// keyed | natural | unknown
    pub idempotency: String,
    pub reversible: bool,
    /// Declared side effects; anything other than lab/mocked effects is rejected.
    pub side_effects: Vec<String>,
    pub max_entities: usize,
    /// Source this action changes in the lab. Must not be the authority for the target field.
    pub target_source: String,
    pub effect: ModelEffect,
    /// Lab adapter profile implementing the action, if any (`None` → model only).
    #[serde(default)]
    pub lab_profile: Option<String>,
    /// Actions that must run first (by kind).
    #[serde(default)]
    pub depends_on: Vec<ActionKind>,
    /// True for direct field writes; forbidden unless `allow_direct_mutation` in policy.
    #[serde(default)]
    pub direct_mutation: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Catalog {
    pub version: u32,
    pub actions: Vec<ActionDef>,
    #[serde(default)]
    pub allow_direct_mutation: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ProposedAction {
    pub kind: ActionKind,
    pub adapter: String,
    pub logical_id: String,
    #[serde(default)]
    pub params: BTreeMap<String, String>,
    pub idempotency_key: String,
    #[serde(default)]
    pub precondition_hash: Option<String>,
    #[serde(default)]
    pub depends_on: Vec<usize>,
}

const ALLOWED_SIDE_EFFECTS: &[&str] = &["lab_state_change", "mocked_outbound", "lab_ack_ledger", "none"];
const FORBIDDEN_PARAM_KEYS: &[&str] = &["sql", "query", "command", "cmd", "shell", "script", "endpoint", "url", "host", "dsn", "connection", "password", "token"];

/// Validate a proposed action against the approved catalog (T-24).
pub fn validate_action<'c>(a: &ProposedAction, cat: &'c Catalog, current_precondition: Option<&str>) -> Result<&'c ActionDef, String> {
    let def = cat.actions.iter().find(|d| d.kind == a.kind && d.adapter == a.adapter).ok_or_else(|| format!("action {:?}/{} is not in the approved catalog", a.kind, a.adapter))?;
    if def.status != "approved" {
        return Err(format!("adapter {} is not approved", def.adapter));
    }
    if let Some(bad) = a.params.keys().find(|k| FORBIDDEN_PARAM_KEYS.contains(&k.to_lowercase().as_str())) {
        return Err(format!("parameter '{bad}' is forbidden: no arbitrary SQL, commands or live endpoints"));
    }
    if let Some(v) = a.params.values().find(|v| {
        let l = v.to_lowercase();
        l.contains("://") || l.contains("update ") || l.contains("delete ") || l.contains("insert ") || l.contains("drop ")
    }) {
        return Err(format!("parameter value '{v}' looks like a live endpoint or SQL statement"));
    }
    if let Some(s) = def.side_effects.iter().find(|s| !ALLOWED_SIDE_EFFECTS.contains(&s.as_str())) {
        return Err(format!("side effect '{s}' is not allowed (only lab/mocked effects)"));
    }
    if def.direct_mutation && !cat.allow_direct_mutation {
        return Err("direct mutation is forbidden by policy".into());
    }
    if let (Some(want), Some(cur)) = (a.precondition_hash.as_deref(), current_precondition)
        && want != cur
    {
        return Err("stale precondition: evidence changed since the plan was created".into());
    }
    if a.idempotency_key.is_empty() {
        return Err("missing idempotency key".into());
    }
    Ok(def)
}
