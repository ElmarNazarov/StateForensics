use crate::dsl::Expr;
use serde::{Deserialize, Serialize};
use sf_canonical::{Conversion, Value};
use std::collections::BTreeMap;

// Every struct below rejects unknown fields: a RuleSpec field the engine does not model is
// an error, never silently dropped (SF-FR-15).

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Lifecycle {
    pub field: String,
    #[serde(rename = "in")]
    pub in_: Vec<String>,
}

/// Field authority: which source is authoritative for a logical field, optionally only
/// while the source record is in a lifecycle state (e.g. accounting `POSTED`).
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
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

/// Comparison tolerance of `eq`/`ne`. `scale`: both operands are rounded to that many
/// fractional digits (round half to even) before the comparison; `abs`: the largest absolute
/// difference still equal (applied after rounding). Reported values are never rounded.
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct Tolerance {
    #[serde(default)]
    pub abs: Option<String>,
    #[serde(default)]
    pub scale: Option<u32>,
}

/// A known-bad case the invariant must flag: the per-source field values of one entity at
/// instant `at`. Rule validation evaluates the invariant against it; the precondition (if
/// any) must hold and the statement must be violated (`false`), otherwise the rule set is
/// refused (the rule would not detect its own declared defect).
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct NegativeControl {
    #[serde(default)]
    pub description: String,
    /// Evaluation instant (RFC 3339) for authority and conversion validity.
    pub at: String,
    /// Source → logical field → canonical value.
    pub sources: BTreeMap<String, BTreeMap<String, Value>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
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
    #[serde(default, rename = "negativeControl", skip_serializing_if = "Option::is_none")]
    pub negative_control: Option<NegativeControl>,
}

fn medium() -> String {
    "medium".into()
}

/// The part of RuleSpec v1 the engine evaluates (schemas/rule/rule-spec.v1.schema.json).
/// The control plane strips the document-level fields it handles itself (name, labels,
/// matching policy, recovery catalog) before calling the engine.
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
#[serde(deny_unknown_fields)]
pub struct RuleSpec {
    #[serde(default)]
    pub version: u32,
    #[serde(default)]
    pub authorities: Vec<Authority>,
    #[serde(default)]
    pub conversions: Vec<Conversion>,
    #[serde(default)]
    pub invariants: Vec<Invariant>,
    /// Entity type → source → logical field → source field (mapping is applied by the
    /// pipeline, which parses it strictly).
    #[serde(default, rename = "entityTypes")]
    pub entity_types: BTreeMap<String, serde_json::Value>,
}
