//! Recovery planning (spec §8.5; SF-FR-22 experiment side, SF-FR-25..30). Nothing here can
//! touch a live system: actions are typed records interpreted only by the reference state
//! model or by lab adapters bound to isolated fixture services.

pub mod catalog;
pub mod experiment;
pub mod model;
pub mod synth;
pub mod verify;

pub use catalog::{ActionDef, ActionKind, Catalog, Constraints, ModelEffect, Precondition, ProposedAction, Resource, Rollback, validate_action, validate_catalog};
pub use experiment::{ExperimentInput, ExperimentOutput, evaluate as evaluate_experiment};
pub use model::{LabState, SimInput, SimOutput, simulate};
pub use synth::{Candidate, PlanRequest, PlanResult, synthesize};
pub use verify::{Check, FieldChange, Verdict, VerifyInput, VerifyOutput, diff_states, mismatch_class, state_digest, verify};
