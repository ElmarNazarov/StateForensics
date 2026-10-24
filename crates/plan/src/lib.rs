//! Recovery planning (spec §8.5; SF-FR-25..30). Nothing here can touch a live system:
//! actions are typed records interpreted only by the reference state model or by lab
//! adapters bound to isolated fixture services.

pub mod catalog;
pub mod model;
pub mod synth;
pub mod verify;

pub use catalog::{ActionDef, ActionKind, Catalog, ModelEffect, ProposedAction, validate_action};
pub use model::{LabState, SimInput, SimOutput, simulate};
pub use synth::{Candidate, PlanRequest, PlanResult, synthesize};
pub use verify::{Check, Verdict, VerifyInput, VerifyOutput, verify};
