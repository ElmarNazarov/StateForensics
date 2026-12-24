use crate::build::{Edge, EdgeKind, Graph, Node, NodeKind, event_node_id};
use crate::timeline::timeline;
use chrono::{DateTime, Duration, Utc};
use serde::{Deserialize, Serialize};
use sf_diff::Finding;
use sf_diff::reconcile::Category;
use std::collections::{BTreeMap, BTreeSet, VecDeque};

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
    /// Fixture version of the lab profile the experiment ran on: the result holds for that
    /// fixture only.
    #[serde(default)]
    pub fixture_version: String,
}

/// How the divergence point relates to the other candidates.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum DivergenceOrder {
    /// The only candidate in the comparable window.
    Single,
    /// It precedes every other candidate along explicit ordering evidence.
    StrongOrder,
    /// No explicit ordering evidence relates it to some other candidates: it is first by
    /// layer and clock only, which is not causation.
    Incomparable,
}

/// Candidate divergence (§8.4): the earliest observed violated invariant or missing expected
/// event within the comparable window, with evidence refs and the observations still needed.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct DivergencePoint {
    pub finding_id: String,
    /// failure_event | missing_event | source_gap | duplicate_effect | violated_state |
    /// missing_expected_event | unknown
    pub kind: String,
    pub node: Option<String>,
    pub source: Option<String>,
    pub time: Option<String>,
    pub layer: Option<usize>,
    pub order: DivergenceOrder,
    /// In-window candidates, earliest first.
    pub candidates: Vec<String>,
    pub incomparable_with: Vec<String>,
    /// Candidates after the comparable cutoff (not ranked).
    pub outside_window: Vec<String>,
    pub comparable_cutoff: String,
    pub evidence_refs: Vec<String>,
    /// Hypotheses whose supporting evidence includes the divergence node.
    pub hypotheses: Vec<String>,
    pub next_observations: Vec<String>,
    pub statement: String,
}

/// Ranked hypotheses plus the candidate divergence point of one finding.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Explanation {
    pub hypotheses: Vec<Hypothesis>,
    pub divergence: Option<DivergencePoint>,
}

const FAILURE_STATES: &[&str] = &["FAILED", "ERROR", "REJECTED", "DEAD_LETTER", "PARTIAL_FAILURE"];
/// Hypothesis kinds that do not claim a mechanism for the difference (or argue against one):
/// an experiment never raises them to EXPERIMENT_SUPPORTED.
const NOT_MECHANISM_CLAIMS: &[&str] = &["redelivery", "late_or_pending", "rule_gap", "identity_ambiguity", "unknown_cause"];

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

fn parse_t(s: &str) -> Option<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(s).ok().map(|d| d.with_timezone(&Utc))
}

fn is_failure(n: Option<&&Node>) -> bool {
    n.and_then(|n| n.attrs.get("status")).is_some_and(|s| FAILURE_STATES.contains(&s.as_str()))
}

/// Rank rule-based hypotheses for a finding using only graph evidence.
pub fn explain(finding: &Finding, g: &Graph, experiments: &[Experiment]) -> Vec<Hypothesis> {
    explain_case(finding, g, experiments).hypotheses
}

/// Hypotheses (with supporting and conflicting evidence) and the candidate divergence point.
pub fn explain_case(finding: &Finding, g: &Graph, experiments: &[Experiment]) -> Explanation {
    let ent = format!("ent:{}", finding.logical_id);
    let nodes: BTreeMap<&str, &Node> = g.nodes.iter().map(|n| (n.id.as_str(), n)).collect();
    // Events attached to the entity. An identity link outside its crosswalk validity is
    // conflicting evidence, never support.
    let identity = |e: &&Edge| e.edge_kind == EdgeKind::Identity && e.dst == ent && e.src.starts_with("ev:");
    let invalid_identity: BTreeSet<&str> = g.edges.iter().filter(identity).filter(|e| e.conflict_flags.iter().any(|f| f == "crosswalk_invalid")).map(|e| e.src.as_str()).collect();
    let entity_events: BTreeSet<&str> = g.edges.iter().filter(identity).map(|e| e.src.as_str()).filter(|s| !invalid_identity.contains(s)).collect();
    // Events on a directed causal path through the entity's events: up to 2 hops upstream
    // (causes) and 2 hops downstream (effects). Going up and then down again would reach
    // sibling effects of a shared cause (other entities), which say nothing about this one.
    let strong: Vec<&Edge> = g.edges.iter().filter(|e| e.edge_kind.is_causal_strong() && !e.is_ambiguous()).collect();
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
    let failures: Vec<&str> = causal.iter().filter(|id| is_failure(nodes.get(*id))).copied().collect();
    if actual_low && !failures.is_empty() {
        // The link must be an observed, unflagged causal edge between a failure and another
        // event on the entity's causal path (no clock conflict, cycle or ambiguous ref).
        let linked: Vec<&Edge> = strong
            .iter()
            .copied()
            .filter(|e| {
                e.confidence == "observed"
                    && e.conflict_flags.is_empty()
                    && causal.contains(e.src.as_str())
                    && causal.contains(e.dst.as_str())
                    // The failure is the effect of a non-failed upstream event. An edge leaving the
                    // failure (a retry caused by the failed event) says nothing about its cause.
                    && failures.contains(&e.dst.as_str())
                    && !failures.contains(&e.src.as_str())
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
        // A later non-failed event of the same entity in the failing source, after the failure
        // in the strong order, contradicts a lasting failure (the processing may have recovered).
        let succ = successors(g);
        for f in &failures {
            let src = nodes.get(f).and_then(|n| n.source.as_deref());
            for later in reachable(f, &succ) {
                if entity_events.contains(later) && nodes.get(later).and_then(|n| n.source.as_deref()) == src && !is_failure(nodes.get(later)) {
                    h.conflicting_refs.push(later.to_string());
                }
            }
        }
        h.intervention_candidates = vec!["replay_event".into(), "rerun_backfill".into()];
        h.next_observations.push("Failure reason payload / dead-letter record of the failed handler".into());
        out.push(h);
    }

    // 2. Duplicate processing: one upstream event with several downstream effects in a
    // mismatched source, over observed unflagged edges, where the effects repeat one effect
    // (same operation, status and handler). Two different effects (RESERVED then SHIPPED) of
    // one cause are a workflow, not a duplicate.
    let mut duplicate_effects: Vec<(String, String)> = Vec::new();
    if actual_high {
        let handler_of: BTreeMap<&str, &str> = g.edges.iter().filter(|e| e.edge_kind == EdgeKind::HandledBy).map(|e| (e.src.as_str(), e.dst.as_str())).collect();
        let effect_key = |id: &str| {
            let attr = |k: &str| nodes.get(id).and_then(|n| n.attrs.get(k)).cloned();
            (attr("op"), attr("status"), handler_of.get(id).map(|h| h.to_string()))
        };
        let mut fanout: BTreeMap<(&str, _), Vec<&str>> = BTreeMap::new();
        for e in g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ExplicitCausation && e.confidence == "observed" && e.conflict_flags.is_empty() && !e.is_ambiguous()) {
            if entity_events.contains(e.dst.as_str()) && nodes.get(e.dst.as_str()).and_then(|n| n.source.as_ref()).is_some_and(|s| mismatched_sources.contains(s)) {
                fanout.entry((e.src.as_str(), effect_key(&e.dst))).or_default().push(e.dst.as_str());
            }
        }
        for ((cause, _), effects) in fanout.iter().filter(|(_, v)| v.len() > 1) {
            let mut h = hyp(
                finding,
                "duplicate_processing",
                EvidenceClass::MechanismSupported,
                format!("Upstream event {cause} produced {} distinct downstream effects (duplicate processing)", effects.len()),
            );
            h.supporting_refs = std::iter::once(cause.to_string()).chain(effects.iter().map(|s| s.to_string())).collect();
            h.intervention_candidates = vec!["compensating_event".into()];
            h.next_observations.push(format!("Idempotency key / handler log of the repeated effects of {cause}"));
            duplicate_effects.extend(effects.iter().map(|x| (x.to_string(), cause.to_string())));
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
    let missing_edges: Vec<&Edge> =
        g.edges.iter().filter(|e| e.confidence == "unknown" && (causal.contains(e.dst.as_str()) || causal.contains(e.src.as_str())) && e.src.starts_with("missing")).collect();
    let missing: Vec<&str> = missing_edges.iter().map(|e| e.src.as_str()).collect();
    let gaps: Vec<&str> = g.nodes.iter().filter(|n| n.kind == NodeKind::SnapshotGap && n.source.as_ref().is_some_and(|s| mismatched_sources.contains(s))).map(|n| n.id.as_str()).collect();
    if !missing.is_empty() || !gaps.is_empty() {
        let mut h = hyp(finding, "unobserved_events", EvidenceClass::Correlated, "Referenced events or offset ranges were not observed; a gap in logging cannot prove missed processing".into());
        h.supporting_refs = missing.iter().chain(gaps.iter()).map(|s| s.to_string()).collect();
        h.supporting_refs.sort();
        h.supporting_refs.dedup();
        h.missing_evidence = h.supporting_refs.iter().map(|r| format!("events for {r}")).collect();
        // Events observed inside a declared gap's offset range contradict the gap.
        for gid in &gaps {
            h.conflicting_refs.extend(observed_inside_gap(g, gid));
        }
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

    // 5. Timing or shared context only.
    let timing: Vec<&Edge> = g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ObservedPrecedes && entity_events.contains(e.src.as_str())).collect();
    let context: Vec<&Edge> = g.edges.iter().filter(|e| e.edge_kind == EdgeKind::DependencyHypothesis && (entity_events.contains(e.src.as_str()) || entity_events.contains(e.dst.as_str()))).collect();
    if out.iter().all(|h| h.evidence_class >= EvidenceClass::Correlated)
        && !(timing.is_empty() && context.is_empty())
        && matches!(finding.category, Category::ConfirmedMismatch | Category::PossibleMismatch)
    {
        let mut statement = "Changes are ordered in time across sources, but no explicit identifier links them; timing is not causation".to_string();
        if !context.is_empty() {
            statement.push_str("; events that share only a correlation or trace context are hypotheses, not causation");
        }
        let mut h = hyp(finding, "timing_only", EvidenceClass::Correlated, statement);
        h.supporting_refs = timing.iter().map(|e| e.src.clone()).chain(context.iter().flat_map(|e| [e.src.clone(), e.dst.clone()])).collect();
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

    // A graph cut at its bound may miss conflicting evidence (a later recovery, another
    // cause): no rule-based mechanism on it is definitive.
    if g.truncated {
        for h in out.iter_mut() {
            if h.evidence_class == EvidenceClass::MechanismSupported {
                h.evidence_class = EvidenceClass::Correlated;
                h.statement.push_str(" [graph truncated at its bound: not definitive]");
            }
            h.missing_evidence.push("evidence beyond the truncated graph bound (raise the bound or narrow the focus)".into());
        }
    }

    // A reproduced experiment supports only a hypothesis that claims the mechanism it tested.
    // Hypotheses that argue the mechanism does not explain the difference (redelivery is
    // deduplicated) or that state a fact about the data (pending, rule or identity gaps) are
    // not upgraded; the trial is recorded against them as conflicting evidence instead.
    for x in experiments.iter().filter(|x| x.reproduced) {
        let fixture = if x.fixture_version.is_empty() { String::new() } else { format!(", fixture {}", x.fixture_version) };
        for h in out.iter_mut().filter(|h| h.kind == x.hypothesis_kind) {
            if NOT_MECHANISM_CLAIMS.contains(&h.kind.as_str()) {
                h.conflicting_refs.push(format!("trial:{}", x.trial_id));
                continue;
            }
            h.evidence_class = EvidenceClass::ExperimentSupported;
            h.statement = format!("{} — reproduced by controlled lab intervention {} on fixture profile {}{fixture} (not a historical fact)", h.statement, x.trial_id, x.profile);
            h.supporting_refs.push(format!("trial:{}", x.trial_id));
        }
    }

    // Conflicting evidence shared by all hypotheses: ordering edges flagged as clock conflict,
    // cycle or ambiguous that touch the hypothesis' evidence (or, for hypotheses without
    // evidence of their own, the entity's events), and identity links outside their validity.
    let flagged: Vec<&Edge> = g.edges.iter().filter(|e| e.edge_kind.is_order_strong() && !e.conflict_flags.is_empty()).collect();
    for h in out.iter_mut() {
        let own: BTreeSet<&str> = h.supporting_refs.iter().map(String::as_str).collect();
        let generic_scope = own.is_empty() || matches!(h.kind.as_str(), "unknown_cause" | "timing_only");
        let touches = |n: &str| own.contains(n) || (generic_scope && entity_events.contains(n));
        let mut conflicting: BTreeSet<String> = h.conflicting_refs.drain(..).collect();
        for e in &flagged {
            if !(touches(&e.src) || touches(&e.dst)) {
                continue;
            }
            // The counterpart of the hypothesis' own evidence (own refs are dropped below).
            conflicting.insert(e.src.clone());
            conflicting.insert(e.dst.clone());
            let note = format!("Resolve {} on {} → {} (clock source, unique ids or offsets) before relying on that link", e.conflict_flags.join("+"), e.src, e.dst);
            if !h.next_observations.contains(&note) {
                h.next_observations.push(note);
            }
        }
        for inv in &invalid_identity {
            conflicting.insert(inv.to_string());
        }
        if !invalid_identity.is_empty() {
            h.next_observations.push(format!("Review the crosswalk validity of {} (event time outside the entry's validity)", invalid_identity.iter().copied().collect::<Vec<_>>().join(",")));
        }
        h.conflicting_refs = conflicting.into_iter().filter(|c| !own.contains(c.as_str())).collect();
    }

    let divergence = divergence_point(
        finding,
        g,
        &nodes,
        &DivergenceInput { causal: &causal, failures: &failures, missing_edges: &missing_edges, gaps: &gaps, duplicate_effects: &duplicate_effects, mismatched_sources: &mismatched_sources },
        &out,
    );
    let explains = |h: &Hypothesis| divergence.as_ref().and_then(|d| d.node.as_ref()).is_some_and(|n| h.supporting_refs.contains(n));

    // Within one evidence class, specific mechanisms outrank the generic fallbacks
    // (timing-only, unknown cause, lateness, redelivery), which say what is *not* known; then
    // less missing evidence; remaining ties go to hypotheses that explain the divergence point.
    let generic = |k: &str| matches!(k, "timing_only" | "unknown_cause" | "late_or_pending" | "redelivery");
    out.sort_by(|a, b| (a.evidence_class, generic(&a.kind), a.missing_evidence.len(), !explains(a), &a.id).cmp(&(b.evidence_class, generic(&b.kind), b.missing_evidence.len(), !explains(b), &b.id)));
    Explanation { hypotheses: out, divergence }
}

/// Successors along unflagged strong ordering edges (the timeline's partial order).
fn successors(g: &Graph) -> BTreeMap<&str, Vec<&str>> {
    let mut succ: BTreeMap<&str, Vec<&str>> = BTreeMap::new();
    for e in g.edges.iter().filter(|e| e.edge_kind.is_order_strong() && !e.is_ambiguous() && !e.conflict_flags.iter().any(|f| f == "cycle")) {
        succ.entry(e.src.as_str()).or_default().push(e.dst.as_str());
    }
    succ
}

/// Nodes strictly after `from` in the strong order (bounded by the graph size).
fn reachable<'a>(from: &str, succ: &BTreeMap<&'a str, Vec<&'a str>>) -> BTreeSet<&'a str> {
    let mut seen: BTreeSet<&str> = BTreeSet::new();
    let mut q: VecDeque<&str> = succ.get(from).into_iter().flatten().copied().collect();
    while let Some(n) = q.pop_front() {
        if seen.insert(n) {
            q.extend(succ.get(n).into_iter().flatten().copied());
        }
    }
    seen
}

/// Events of the gap's source and partition whose offsets fall inside the declared range.
fn observed_inside_gap(g: &Graph, gid: &str) -> Vec<String> {
    let Some(gap) = g.nodes.iter().find(|n| n.id == gid) else { return vec![] };
    let (Some(part), Some(from), Some(to)) = (gap.attrs.get("partition"), gap.attrs.get("from").and_then(|f| f.parse::<u128>().ok()), gap.attrs.get("to").and_then(|t| t.parse::<u128>().ok())) else {
        return vec![];
    };
    g.nodes
        .iter()
        .filter(|n| n.kind.is_observation() && n.source == gap.source)
        .filter(|n| {
            n.attrs.get("positions").is_some_and(|p| p.split(',').any(|pos| pos.rsplit_once('/').is_some_and(|(pp, o)| pp == part && o.parse::<u128>().is_ok_and(|o| (from..=to).contains(&o)))))
        })
        .map(|n| n.id.clone())
        .collect()
}

struct DivergenceInput<'a> {
    causal: &'a BTreeSet<&'a str>,
    failures: &'a [&'a str],
    missing_edges: &'a [&'a Edge],
    gaps: &'a [&'a str],
    duplicate_effects: &'a [(String, String)],
    mismatched_sources: &'a BTreeSet<String>,
}

struct Candidate {
    node: String,
    kind: &'static str,
    /// Source the divergence is about (the missing record's source for a missing expected event).
    source: Option<String>,
    /// Time used for the comparable-window check (the effect's time for a missing cause).
    anchor: Option<String>,
    anchor_unc: u64,
    refs: Vec<String>,
    next: String,
}

fn divergence_point(finding: &Finding, g: &Graph, nodes: &BTreeMap<&str, &Node>, d: &DivergenceInput, hyps: &[Hypothesis]) -> Option<DivergencePoint> {
    if !matches!(finding.category, Category::ConfirmedMismatch | Category::PossibleMismatch) {
        return None;
    }
    let comparable = finding.comparable_cutoff.clone().unwrap_or_else(|| finding.cutoff.clone());
    let time_of = |id: &str| nodes.get(id).and_then(|n| n.time.clone());
    let unc_of = |id: &str| nodes.get(id).map_or(0, |n| n.uncertainty_ms);
    let source_of = |id: &str| nodes.get(id).and_then(|n| n.source.clone());
    let mut cands: Vec<Candidate> = Vec::new();
    for e in d.missing_edges {
        cands.push(Candidate {
            node: e.src.clone(),
            kind: "missing_event",
            source: None,
            anchor: time_of(&e.dst),
            anchor_unc: unc_of(&e.dst),
            refs: vec![e.src.clone(), e.dst.clone()],
            next: format!("Locate or backfill the event referenced by {} ({})", e.dst, nodes.get(e.src.as_str()).map_or("", |n| n.label.as_str())),
        });
    }
    for gid in d.gaps {
        let before = g.edges.iter().find(|e| e.dst == *gid).map(|e| e.src.clone());
        cands.push(Candidate {
            node: gid.to_string(),
            kind: "source_gap",
            source: source_of(gid),
            anchor: before.as_deref().and_then(time_of),
            anchor_unc: before.as_deref().map_or(0, unc_of),
            refs: std::iter::once(gid.to_string()).chain(before).collect(),
            next: format!("Backfill the declared {}", nodes.get(gid).map_or(gid.to_string(), |n| n.label.clone())),
        });
    }
    for f in d.failures {
        cands.push(Candidate {
            node: f.to_string(),
            kind: "failure_event",
            source: source_of(f),
            anchor: time_of(f),
            anchor_unc: unc_of(f),
            refs: std::iter::once(f.to_string()).chain(nodes.get(f).map(|n| n.refs.clone()).unwrap_or_default()).collect(),
            next: format!("Failure reason / dead-letter record of {f}"),
        });
    }
    for (effect, cause) in d.duplicate_effects {
        cands.push(Candidate {
            node: effect.clone(),
            kind: "duplicate_effect",
            source: source_of(effect),
            anchor: time_of(effect),
            anchor_unc: unc_of(effect),
            refs: vec![effect.clone(), cause.clone()],
            next: format!("Idempotency key / handler log of the repeated effects of {cause}"),
        });
    }
    if cands.is_empty() {
        // No failure, gap or missing reference: the mismatched source's evidence for the
        // violated state, or (for a missing record) the authority change it never reflected.
        for ev in finding.evidence.iter().filter(|e| d.mismatched_sources.contains(&e.source)) {
            let id = event_node_id(&ev.source, &ev.event_id);
            if nodes.contains_key(id.as_str()) {
                cands.push(Candidate {
                    anchor: time_of(&id),
                    anchor_unc: unc_of(&id),
                    source: Some(ev.source.clone()),
                    kind: "violated_state",
                    refs: vec![id.clone(), ev.digest.clone()],
                    next: format!("Field-level change history of {id} to find the first change that diverged from {}", finding.authority.as_deref().unwrap_or("the authority")),
                    node: id,
                });
            }
        }
        for u in &finding.unknowns {
            let sf_diff::dsl::Unknown::MissingRecord { source } = u else { continue };
            for ev in finding.evidence.iter().filter(|e| Some(&e.source) == finding.authority.as_ref()) {
                let id = event_node_id(&ev.source, &ev.event_id);
                if nodes.contains_key(id.as_str()) {
                    cands.push(Candidate {
                        anchor: time_of(&id),
                        anchor_unc: unc_of(&id),
                        source: Some(source.clone()),
                        kind: "missing_expected_event",
                        refs: vec![id.clone(), ev.digest.clone()],
                        next: format!("Evidence whether {source} received the change {id}: consumer offsets, dead letters or a fresh snapshot of {source}"),
                        node: id,
                    });
                }
            }
        }
    }
    // One candidate per node (first kind wins: missing, gap, failure, duplicate, state).
    let mut seen = BTreeSet::new();
    cands.retain(|c| seen.insert(c.node.clone()));
    let cut = parse_t(&comparable);
    let after = |c: &Candidate| c.anchor.as_deref().and_then(parse_t).zip(cut).is_some_and(|(t, cut)| t - Duration::milliseconds(c.anchor_unc as i64) > cut);
    let (outside, mut inside): (Vec<Candidate>, Vec<Candidate>) = cands.into_iter().partition(after);
    let outside_window: Vec<String> = outside.iter().map(|c| c.node.clone()).collect();
    let tl = timeline(g);
    let layer: BTreeMap<&str, usize> = tl.iter().map(|e| (e.node.as_str(), e.layer)).collect();
    let key = |c: &Candidate| (layer.get(c.node.as_str()).copied().unwrap_or(usize::MAX), c.anchor.as_deref().and_then(parse_t), c.node.clone());
    inside.sort_by_key(key);
    let base = DivergencePoint {
        finding_id: finding.finding_id.clone(),
        kind: "unknown".into(),
        node: None,
        source: None,
        time: None,
        layer: None,
        order: DivergenceOrder::Single,
        candidates: vec![],
        incomparable_with: vec![],
        outside_window,
        comparable_cutoff: comparable.clone(),
        evidence_refs: vec![],
        hypotheses: vec![],
        next_observations: vec![],
        statement: String::new(),
    };
    if inside.is_empty() {
        let mut next: Vec<String> = d.mismatched_sources.iter().map(|s| format!("Processing, dead-letter or change history of {s} for {} up to {comparable}", finding.logical_id)).collect();
        if d.causal.is_empty() {
            next.push("Explicit causation, correlation or trace ids linking the sources".into());
        }
        return Some(DivergencePoint {
            next_observations: next,
            statement: format!("No observed violation or missing expected event within the comparable window (≤ {comparable}); the divergence point is unknown"),
            ..base
        });
    }
    let succ = successors(g);
    let after_of: BTreeMap<&str, BTreeSet<&str>> = inside.iter().map(|c| (c.node.as_str(), reachable(&c.node, &succ))).collect();
    let preceded = |c: &Candidate| inside.iter().any(|o| o.node != c.node && after_of[o.node.as_str()].contains(c.node.as_str()));
    let minimal: Vec<&Candidate> = inside.iter().filter(|c| !preceded(c)).collect();
    let primary = minimal.first().copied().unwrap_or(&inside[0]);
    let order = if inside.len() == 1 {
        DivergenceOrder::Single
    } else if minimal.len() == 1 {
        DivergenceOrder::StrongOrder
    } else {
        DivergenceOrder::Incomparable
    };
    let incomparable_with: Vec<String> = minimal.iter().filter(|c| c.node != primary.node).map(|c| c.node.clone()).collect();
    let mut next = vec![primary.next.clone()];
    if order == DivergenceOrder::Incomparable {
        next.push(format!("Find explicit causation, correlation or trace ids between {} and {} to order them (timestamps cannot)", primary.node, incomparable_with.join(",")));
    }
    let mut refs: Vec<String> = primary.refs.clone();
    refs.sort();
    refs.dedup();
    let ordering = match order {
        DivergenceOrder::Single => "the only candidate in the window".to_string(),
        DivergenceOrder::StrongOrder => format!("it precedes the other {} candidate(s) along explicit ordering evidence", inside.len() - 1),
        DivergenceOrder::Incomparable => format!("no explicit ordering evidence relates it to {} other candidate(s); it is first by layer and clock only, not by causation", incomparable_with.len()),
    };
    Some(DivergencePoint {
        kind: primary.kind.into(),
        node: Some(primary.node.clone()),
        source: primary.source.clone(),
        time: time_of(&primary.node),
        layer: layer.get(primary.node.as_str()).copied(),
        order,
        candidates: inside.iter().map(|c| c.node.clone()).collect(),
        incomparable_with,
        evidence_refs: refs,
        hypotheses: hyps.iter().filter(|h| h.supporting_refs.contains(&primary.node)).map(|h| h.id.clone()).collect(),
        next_observations: next,
        statement: format!("Earliest candidate divergence within the comparable window (≤ {comparable}): {} at {}; {ordering}", primary.kind, primary.node),
        ..base
    })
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
