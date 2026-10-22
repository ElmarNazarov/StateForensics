//! Reconciliation engine (spec §8.1, §8.3; SF-FR-14..18, 23, 24).

pub mod dsl;
pub mod project;
pub mod reconcile;
pub mod rules;

pub use project::{EvidenceRef, SourceState, project_events};
pub use reconcile::{Category, Completeness, EntityView, Finding, ReconcileInput, ReconcileOutput, reconcile};
pub use rules::{Authority, Invariant, RuleSpec};
