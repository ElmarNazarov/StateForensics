use crate::build::{EdgeKind, Graph, NodeKind};
use serde::{Deserialize, Serialize};
use sf_diff::Finding;
use sf_diff::reconcile::Category;
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum EvidenceClass {
    ExperimentSupported,
    MechanismSupported,
    ObservedFact,
    Correlated,
    Unknown,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Hypothesis {
    pub id: String,
    pub kind: String,
    pub statement: String,
    pub evidence_class: EvidenceClass,
    #[serde(default)]
    pub supporting_refs: Vec<String>,
    #[serde(default)]
    pub conflicting_refs: Vec<String>,
    #[serde(default)]
    pub missing_evidence: Vec<String>,
    #[serde(default)]
    pub next_observations: Vec<String>,
    /// rule | ai
    pub origin: String,
    #[serde(default)]
    pub intervention_candidates: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Experiment {
    pub hypothesis_kind: String,
    pub trial_id: String,
    pub reproduced: bool,
    pub profile: String,
}

const FAILURE_STATES: &[&str] = &["FAILED", "ERROR", "REJECTED", "DEAD_LETTER", "PARTIAL_FAILURE"];

fn hyp(finding: &Finding, kind: &str, class: EvidenceClass, statement: String) -> Hypothesis {
    Hypothesis {
        id: format!("h-{}-{}", finding.finding_id, kind),
        kind: kind.into(),
        statement,
        evidence_class: class,
        supporting_refs: vec![],
        conflicting_refs: vec![],
        missing_evidence: vec![],
        next_observations: vec![],
        origin: "rule".into(),
        intervention_candidates: vec![],
    }
}

/// Rank rule-based hypotheses for a finding using only graph evidence.
pub fn explain(finding: &Finding, g: &Graph, experiments: &[Experiment]) -> Vec<Hypothesis> {
    let ent = format!("ent:{}", finding.logical_id);
    let nodes: BTreeMap<&str, &crate::build::Node> = g.nodes.iter().map(|n| (n.id.as_str(), n)).collect();
    let entity_events: BTreeSet<&str> = g.edges.iter().filter(|e| e.edge_kind == EdgeKind::Identity && e.dst == ent && e.src.starts_with("ev:")).map(|e| e.src.as_str()).collect();
    // Events on a directed causal path through the entity's events: up to 2 hops upstream
    // (causes) and 2 hops downstream (effects). Going up and then down again would reach
    // sibling effects of a shared cause (other entities), which say nothing about this one.
    let strong: Vec<&crate::build::Edge> = g.edges.iter().filter(|e| e.edge_kind.is_causal_strong() && !e.is_ambiguous()).collect();
    let mut upstream: BTreeSet<&str> = entity_events.clone();
    let mut downstream: BTreeSet<&str> = entity_events.clone();
    for _ in 0..2 {
        let (up, down) = (upstream.clone(), downstream.clone());
        for e in &strong {
            if up.contains(e.dst.as_str()) {
                upstream.insert(e.src.as_str());
            }
            if down.contains(e.src.as_str()) {
                downstream.insert(e.dst.as_str());
            }
        }
    }
    let causal: BTreeSet<&str> = upstream.union(&downstream).copied().collect();
    let authority = finding.authority.clone();
    let mismatched_sources: BTreeSet<String> = finding.evidence.iter().map(|e| e.source.clone()).filter(|s| Some(s) != authority.as_ref()).collect();
    let actual_low = matches!((&finding.expected, &finding.actual), (Some(e), Some(a)) if a.as_decimal().zip(e.as_decimal()).is_some_and(|(x, y)| x.0 < y.0))
        || finding.unknowns.iter().any(|u| matches!(u, sf_diff::dsl::Unknown::MissingRecord { .. }));
    let actual_high = matches!((&finding.expected, &finding.actual), (Some(e), Some(a)) if a.as_decimal().zip(e.as_decimal()).is_some_and(|(x, y)| x.0 > y.0));
    let mut out = Vec::new();

    if matches!(finding.category, Category::UnknownRule) {
        let mut h = hyp(finding, "rule_gap", EvidenceClass::ObservedFact, format!("No approved rule/authority/conversion decides this comparison: {}", finding.reason));
        h.next_observations.push("Reviewer approves authority, unit conversion or invariant version".into());
        out.push(h);
    }
    if matches!(finding.category, Category::AmbiguousIdentity) {
        let mut h = hyp(finding, "identity_ambiguity", EvidenceClass::ObservedFact, "Identity is ambiguous; no comparison is decisive until a reviewed crosswalk exists".into());
        h.next_observations.push("Review match candidates for this entity".into());
        out.push(h);
    }

    // 1. Processing failure explicitly linked to the entity's events.
    let failures: Vec<&str> = causal.iter().filter(|id| nodes.get(*id).and_then(|n| n.attrs.get("status")).is_some_and(|s| FAILURE_STATES.contains(&s.as_str()))).copied().collect();
    if actual_low && !failures.is_empty() {
        // The link must be an observed, unflagged causal edge between a failure and another
        // event on the entity's causal path (no clock conflict, cycle or ambiguous ref).
        let linked: Vec<&crate::build::Edge> = strong
            .iter()
            .copied()
            .filter(|e| {
                e.confidence == "observed"
                    && e.conflict_flags.is_empty()
                    && causal.contains(e.src.as_str())
                    && causal.contains(e.dst.as_str())
                    && (failures.contains(&e.dst.as_str()) || failures.contains(&e.src.as_str()))
            })
            .collect();
        let (class, why) = if linked.is_empty() {
            (EvidenceClass::Correlated, "failure record present for the entity but no explicit causal link to the upstream change")
        } else {
            (EvidenceClass::MechanismSupported, "failure record explicitly caused by the upstream change")
        };
        let srcs: BTreeSet<String> = failures.iter().filter_map(|f| nodes.get(f).and_then(|n| n.source.clone())).collect();
        let mut h = hyp(
            finding,
            "downstream_processing_failure",
            class,
            format!("Downstream processing failed in {} ({why}); the expected effect was not applied", srcs.into_iter().collect::<Vec<_>>().join(",")),
        );
        h.supporting_refs = failures.iter().map(|s| s.to_string()).collect();
        h.supporting_refs.extend(linked.iter().map(|e| e.src.clone()));
        h.supporting_refs.sort();
        h.supporting_refs.dedup();
        h.intervention_candidates = vec!["replay_event".into(), "rerun_backfill".into()];
        h.next_observations.push("Failure reason payload / dead-letter record of the failed handler".into());
        out.push(h);
    }

    // 2. Duplicate processing: one upstream event with several downstream effects in a mismatched source.
    if actual_high {
        let mut fanout: BTreeMap<&str, Vec<&str>> = BTreeMap::new();
        for e in g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ExplicitCausation && e.confidence == "observed") {
            if entity_events.contains(e.dst.as_str()) && nodes.get(e.dst.as_str()).and_then(|n| n.source.as_ref()).is_some_and(|s| mismatched_sources.contains(s)) {
                fanout.entry(e.src.as_str()).or_default().push(e.dst.as_str());
            }
        }
        for (cause, effects) in fanout.iter().filter(|(_, v)| v.len() > 1) {
            let mut h = hyp(
                finding,
                "duplicate_processing",
                EvidenceClass::MechanismSupported,
                format!("Upstream event {cause} produced {} distinct downstream effects (duplicate processing)", effects.len()),
            );
            h.supporting_refs = std::iter::once(cause.to_string()).chain(effects.iter().map(|s| s.to_string())).collect();
            h.intervention_candidates = vec!["compensating_event".into()];
            out.push(h);
        }
        let redelivered: Vec<&str> = entity_events.iter().filter(|id| nodes.get(*id).is_some_and(|n| n.attrs.contains_key("redelivered"))).copied().collect();
        if !redelivered.is_empty() {
            let mut h = hyp(
                finding,
                "redelivery",
                EvidenceClass::ObservedFact,
                "The same source event was delivered more than once (at-least-once); deduplicated by event id, so redelivery alone does not explain the difference".into(),
            );
            h.supporting_refs = redelivered.iter().map(|s| s.to_string()).collect();
            out.push(h);
        }
    }

    // 3. Missing referenced upstream events or ingestion gaps.
    let missing: Vec<&str> = g
        .edges
        .iter()
        .filter(|e| e.confidence == "unknown" && (causal.contains(e.dst.as_str()) || causal.contains(e.src.as_str())))
        .map(|e| e.src.as_str())
        .filter(|s| s.starts_with("missing"))
        .collect();
    let gaps: Vec<&str> = g.nodes.iter().filter(|n| n.kind == NodeKind::SnapshotGap && n.source.as_ref().is_some_and(|s| mismatched_sources.contains(s))).map(|n| n.id.as_str()).collect();
    if !missing.is_empty() || !gaps.is_empty() {
        let mut h = hyp(finding, "unobserved_events", EvidenceClass::Correlated, "Referenced events or offset ranges were not observed; a gap in logging cannot prove missed processing".into());
        h.supporting_refs = missing.iter().chain(gaps.iter()).map(|s| s.to_string()).collect();
        h.supporting_refs.sort();
        h.supporting_refs.dedup();
        h.missing_evidence = h.supporting_refs.iter().map(|r| format!("events for {r}")).collect();
        h.intervention_candidates = vec!["rerun_backfill".into()];
        out.push(h);
    }

    // 4. Late arrival / still pending.
    if matches!(finding.category, Category::PendingWindow) || finding.revision > 1 {
        let mut h = hyp(
            finding,
            "late_or_pending",
            EvidenceClass::ObservedFact,
            format!("Finding is time-dependent (revision {}, category {:?}); late events may revise it", finding.revision, finding.category),
        );
        h.next_observations.push("Re-evaluate after the allowed lateness window and source watermark advance".into());
        out.push(h);
    }

    // 5. Timing only.
    let timing: Vec<&crate::build::Edge> = g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ObservedPrecedes && entity_events.contains(e.src.as_str())).collect();
    if out.iter().all(|h| h.evidence_class >= EvidenceClass::Correlated) && !timing.is_empty() && matches!(finding.category, Category::ConfirmedMismatch | Category::PossibleMismatch) {
        let mut h = hyp(finding, "timing_only", EvidenceClass::Correlated, "Changes are ordered in time across sources, but no explicit identifier links them; timing is not causation".into());
        h.supporting_refs = timing.iter().map(|e| e.src.clone()).collect();
        h.supporting_refs.sort();
        h.supporting_refs.dedup();
        h.missing_evidence.push("explicit causation/correlation/trace identifiers between the sources".into());
        out.push(h);
    }

    if out.iter().all(|h| h.evidence_class == EvidenceClass::Unknown || h.kind == "late_or_pending" || h.kind == "redelivery")
        && matches!(finding.category, Category::ConfirmedMismatch | Category::PossibleMismatch)
    {
        let mut h = hyp(finding, "unknown_cause", EvidenceClass::Unknown, "Cause unknown: no explicit evidence links the divergence to a mechanism".into());
        h.missing_evidence = mismatched_sources.iter().flat_map(|s| [format!("processing/dead-letter records of {s}"), format!("causation or trace ids between {s} and its upstream")]).collect();
        out.push(h);
    }

    for x in experiments.iter().filter(|x| x.reproduced) {
        for h in out.iter_mut().filter(|h| h.kind == x.hypothesis_kind) {
            h.evidence_class = EvidenceClass::ExperimentSupported;
            h.statement = format!("{} — reproduced by controlled lab intervention {} on fixture profile {} (not a historical fact)", h.statement, x.trial_id, x.profile);
            h.supporting_refs.push(format!("trial:{}", x.trial_id));
        }
    }
    // Within one evidence class, specific mechanisms outrank the generic fallbacks
    // (timing-only, unknown cause, lateness, redelivery), which say what is *not* known.
    let generic = |k: &str| matches!(k, "timing_only" | "unknown_cause" | "late_or_pending" | "redelivery");
    out.sort_by(|a, b| (a.evidence_class, generic(&a.kind), a.missing_evidence.len(), &a.id).cmp(&(b.evidence_class, generic(&b.kind), b.missing_evidence.len(), &b.id)));
    out
}

/// Ground AI proposals: reject any proposal citing nodes that do not exist; cap class at
/// CORRELATED (AI cannot assert observed facts, mechanisms or experiments).
pub fn ground_proposals(proposals: Vec<Hypothesis>, g: &Graph) -> (Vec<Hypothesis>, Vec<(String, String)>) {
    let ids: BTreeSet<&str> = g.nodes.iter().map(|n| n.id.as_str()).collect();
    let mut ok = Vec::new();
    let mut rejected = Vec::new();
    for mut p in proposals {
        if let Some(bad) = p.supporting_refs.iter().chain(p.conflicting_refs.iter()).find(|r| !ids.contains(r.as_str())) {
            rejected.push((p.id.clone(), format!("unknown evidence reference '{bad}'")));
            continue;
        }
        if p.supporting_refs.is_empty() {
            rejected.push((p.id.clone(), "no supporting evidence references".into()));
            continue;
        }
        p.origin = "ai".into();
        if p.evidence_class < EvidenceClass::Correlated {
            p.evidence_class = EvidenceClass::Correlated;
        }
        p.intervention_candidates.retain(|c| ["replay_event", "regenerate_projection", "rerun_backfill", "compensating_event", "recompute_view", "manual_correction"].contains(&c.as_str()));
        ok.push(p);
    }
    (ok, rejected)
}
