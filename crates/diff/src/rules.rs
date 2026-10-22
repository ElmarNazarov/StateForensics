use crate::dsl::Expr;
use serde::{Deserialize, Serialize};
use sf_canonical::Conversion;
use std::collections::BTreeMap;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Lifecycle {
    pub field: String,
    #[serde(rename = "in")]
    pub in_: Vec<String>,
}

/// Field authority: which source is authoritative for a logical field, optionally only
/// while the source record is in a lifecycle state (e.g. accounting `POSTED`).
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Authority {
    #[serde(rename = "entityType")]
    pub entity_type: String,
    pub field: String,
    pub source: String,
    pub version: u32,
    #[serde(default)]
    pub lifecycle: Option<Lifecycle>,
    #[serde(default = "approved")]
    pub status: String,
    #[serde(default, rename = "validFrom")]
    pub valid_from: Option<String>,
    #[serde(default, rename = "validTo")]
    pub valid_to: Option<String>,
}

fn approved() -> String {
    "approved".into()
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Tolerance {
    #[serde(default)]
    pub abs: Option<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Invariant {
    pub id: String,
    pub version: u32,
    #[serde(rename = "entityType")]
    pub entity_type: String,
    #[serde(default)]
    pub description: String,
    pub status: String,
    #[serde(default)]
    pub precondition: Option<Expr>,
    pub statement: Expr,
    #[serde(default)]
    pub tolerance: Tolerance,
    #[serde(default, rename = "lagSeconds")]
    pub lag_seconds: u64,
    pub requires: Vec<String>,
    #[serde(default, rename = "expectedDifference")]
    pub expected_difference: Option<Expr>,
    #[serde(default = "medium")]
    pub severity: String,
}

fn medium() -> String {
    "medium".into()
}

/// The subset of RuleSpec v1 the engine evaluates (schemas/rule/rule-spec.v1.schema.json).
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct RuleSpec {
    #[serde(default)]
    pub version: u32,
    #[serde(default)]
    pub authorities: Vec<Authority>,
    #[serde(default)]
    pub conversions: Vec<Conversion>,
    #[serde(default)]
    pub invariants: Vec<Invariant>,
    /// Entity type → source → logical field → source field (informational; mapping is applied upstream).
    #[serde(default, rename = "entityTypes")]
    pub entity_types: BTreeMap<String, serde_json::Value>,
}
