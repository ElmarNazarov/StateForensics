//! Forensic evidence graph (spec §8.4, SF-FR-19..22, 24).
//!
//! Strong edges come only from explicit identifiers (causation id, trace parent, a
//! correlation ref naming the producing event, an outbox row in the business change's
//! transaction, shared transaction, contiguous offsets, declared FK). Timestamps and shared
//! correlation/trace context yield at most weak edges (`observed_precedes`,
//! `dependency_hypothesis`) labelled `inferred` — time order is never causation.

pub mod build;
pub mod hypothesis;
pub mod impact;
pub mod timeline;

pub use build::{CauseIndex, ClockValidity, CrosswalkCheck, CrosswalkValidity, Direction, Edge, EdgeKind, GapMarker, Graph, GraphInput, IdentityLink, Node, NodeKind, ResolvedCause, build};
pub use hypothesis::{DivergenceOrder, DivergencePoint, EvidenceClass, Experiment, Explanation, Hypothesis, explain, explain_case, ground_proposals};
pub use impact::{ImpactAnchor, ImpactScope, ImpactWindow, LinkedEntity, LinkedImpact, TimeWindow, impact_scope, impact_scope_linked};
pub use timeline::{SourceCoverage, TimelineEntry, coverage, timeline};
