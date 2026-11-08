//! Forensic evidence graph (spec §8.4, SF-FR-19..22, 24).
//!
//! Strong edges come only from explicit identifiers (causation id, trace parent, shared
//! transaction, contiguous offsets, declared FK). Timestamps yield at most a weak
//! `observed_precedes` edge labelled `inferred` — time order is never causation.

pub mod build;
pub mod hypothesis;
pub mod impact;
pub mod timeline;

pub use build::{CauseIndex, Edge, EdgeKind, GapMarker, Graph, GraphInput, Node, NodeKind, ResolvedCause, build};
pub use hypothesis::{EvidenceClass, Experiment, Hypothesis, explain, ground_proposals};
pub use impact::{ImpactScope, impact_scope};
pub use timeline::{TimelineEntry, timeline};
