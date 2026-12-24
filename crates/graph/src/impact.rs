use crate::build::{Edge, EdgeKind, Graph, Node, NodeKind};
use crate::hypothesis::Hypothesis;
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use sf_diff::Finding;
use sf_diff::reconcile::Category;
use std::collections::{BTreeMap, BTreeSet, VecDeque};

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ImpactScope {
    pub rule: String,
    pub category: Category,
    pub affected_count: usize,
    pub affected_sample: Vec<String>,
    pub uncertain_count: usize,
    pub incomplete_sources: Vec<String>,
    pub complete: bool,
    pub statement: String,
    /// What the rule-based counts above are counted over.
    pub scope: ImpactWindow,
    /// Entities linked to this finding through the evidence graph (shared failed upstream
    /// event, transaction, unobserved cause); absent when no graph was given.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub linked: Option<LinkedImpact>,
}

/// Scope of the rule-based impact count: the same rule version and category over the
/// evaluated entities at one cutoff.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ImpactWindow {
    pub rule: String,
    pub category: Category,
    pub entity_type: String,
    pub cutoff: String,
    #[serde(default)]
    pub comparable_cutoff: Option<String>,
    /// Sources the focus finding was evaluated over.
    pub sources: Vec<String>,
    pub basis: String,
}

/// Graph-linked impact: entities reached from the focus finding's shared evidence.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct LinkedImpact {
    pub anchors: Vec<ImpactAnchor>,
    pub linked_count: usize,
    pub affected_count: usize,
    pub unaffected_count: usize,
    pub uncertain_count: usize,
    /// Linked entities with no finding of this rule (not evaluated, or matched and not stored).
    pub no_finding_count: usize,
    pub sample: Vec<LinkedEntity>,
    /// Sources of the linking evidence.
    pub sources: Vec<String>,
    #[serde(default)]
    pub time_window: Option<TimeWindow>,
    /// The traversal or the graph was bounded: more entities may be linked.
    pub truncated: bool,
    /// True only when every linked entity has a decisive finding, no source is incomplete,
    /// no linking evidence is unobserved and nothing was truncated.
    pub complete: bool,
    pub statement: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ImpactAnchor {
    pub node: String,
    /// shared_upstream_event | failed_event | transaction | missing_upstream | source_gap
    pub kind: String,
    /// Hypotheses citing this node.
    #[serde(default)]
    pub hypotheses: Vec<String>,
    /// Entities reached from this anchor (other than the focus).
    pub reached: usize,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct LinkedEntity {
    pub logical_id: String,
    /// affected | unaffected | uncertain | no_finding
    pub status: String,
    #[serde(default)]
    pub category: Option<Category>,
    /// Anchors that reach this entity.
    pub via: Vec<String>,
    /// Linking events of this entity.
    pub evidence_refs: Vec<String>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct TimeWindow {
    pub from: String,
    pub to: String,
}

const SAMPLE: usize = 100;
const MAX_REACHED: usize = 10_000;
const FAILURE_STATES: &[&str] = &["FAILED", "ERROR", "REJECTED", "DEAD_LETTER", "PARTIAL_FAILURE"];

/// Impact scope of a finding's class (same rule/version and category). Never claims a
/// complete total when sources are incomplete or entities are unresolved (SF-FR-24).
pub fn impact_scope(focus: &Finding, all: &[Finding], incomplete_sources: &[String]) -> ImpactScope {
    let same_rule = |f: &&Finding| f.rule_id == focus.rule_id && f.rule_version == focus.rule_version;
    let affected: BTreeSet<&str> = all.iter().filter(same_rule).filter(|f| f.category == focus.category).map(|f| f.logical_id.as_str()).collect();
    let uncertain: BTreeSet<&str> = all
        .iter()
        .filter(same_rule)
        // Every non-decisive result is undetermined, rule and infrastructure unknowns included
        // (the same reading as the graph-linked count below).
        .filter(|f| !matches!(f.category, Category::Matched | Category::ExpectedDifference | Category::ConfirmedMismatch))
        .map(|f| f.logical_id.as_str())
        .collect();
    let complete = incomplete_sources.is_empty() && uncertain.is_empty();
    let statement = if complete {
        format!("{} entities covered by the evaluated sources share this finding class", affected.len())
    } else {
        format!(
            "At least {} entities affected among covered data; {} entities undetermined and sources [{}] incomplete — total is unknown",
            affected.len(),
            uncertain.len(),
            incomplete_sources.join(",")
        )
    };
    let rule = format!("{}@{}", focus.rule_id, focus.rule_version);
    let sources: BTreeSet<String> = focus.evidence.iter().map(|e| e.source.clone()).chain(focus.authority.clone()).collect();
    ImpactScope {
        scope: ImpactWindow {
            rule: rule.clone(),
            category: focus.category,
            entity_type: focus.entity_type.clone(),
            cutoff: focus.cutoff.clone(),
            comparable_cutoff: focus.comparable_cutoff.clone(),
            sources: sources.into_iter().collect(),
            basis: "same rule version and category among the entities evaluated at this cutoff".into(),
        },
        rule,
        category: focus.category,
        affected_count: affected.len(),
        affected_sample: affected.iter().take(SAMPLE).map(|s| s.to_string()).collect(),
        uncertain_count: uncertain.len(),
        incomplete_sources: incomplete_sources.to_vec(),
        complete,
        statement,
        linked: None,
    }
}

/// `impact_scope` plus the entities linked to the focus finding through the evidence graph.
pub fn impact_scope_linked(focus: &Finding, all: &[Finding], incomplete_sources: &[String], g: &Graph, hypotheses: &[Hypothesis]) -> ImpactScope {
    let mut s = impact_scope(focus, all, incomplete_sources);
    s.linked = Some(linked_impact(focus, all, incomplete_sources, g, hypotheses));
    s
}

fn is_failure(n: Option<&&Node>) -> bool {
    n.and_then(|n| n.attrs.get("status")).is_some_and(|s| FAILURE_STATES.contains(&s.as_str()))
}

fn parse_t(s: &str) -> Option<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(s).ok().map(|d| d.with_timezone(&Utc))
}

fn linked_impact(focus: &Finding, all: &[Finding], incomplete_sources: &[String], g: &Graph, hypotheses: &[Hypothesis]) -> LinkedImpact {
    let ent = format!("ent:{}", focus.logical_id);
    let nodes: BTreeMap<&str, &Node> = g.nodes.iter().map(|n| (n.id.as_str(), n)).collect();
    // Identity links usable for impact (an identity outside its crosswalk validity is not).
    let valid_identity = |e: &&Edge| e.edge_kind == EdgeKind::Identity && e.src.starts_with("ev:") && !e.conflict_flags.iter().any(|f| f == "crosswalk_invalid");
    let mut entity_of: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
    for e in g.edges.iter().filter(valid_identity) {
        if let Some(lid) = e.dst.strip_prefix("ent:") {
            entity_of.entry(e.src.as_str()).or_default().insert(lid);
        }
    }
    let focus_events: BTreeSet<&str> = g.edges.iter().filter(valid_identity).filter(|e| e.dst == ent).map(|e| e.src.as_str()).collect();
    // Linking edges: observed, unflagged explicit causation; effects of one unobserved cause.
    let linking = |e: &&Edge| e.edge_kind.is_causal_strong() && e.conflict_flags.is_empty() && (e.confidence == "observed" || e.src.starts_with("missing"));
    let mut fwd: BTreeMap<&str, Vec<&str>> = BTreeMap::new();
    let mut back: BTreeMap<&str, Vec<&str>> = BTreeMap::new();
    for e in g.edges.iter().filter(linking) {
        fwd.entry(e.src.as_str()).or_default().push(e.dst.as_str());
        back.entry(e.dst.as_str()).or_default().push(e.src.as_str());
    }
    // Causes of the focus entity's events, up to 2 hops.
    let mut upstream: BTreeSet<&str> = BTreeSet::new();
    let mut frontier: BTreeSet<&str> = focus_events.clone();
    for _ in 0..2 {
        let next: BTreeSet<&str> = frontier.iter().flat_map(|n| back.get(n).into_iter().flatten().copied()).filter(|n| !focus_events.contains(n)).collect();
        frontier = next.difference(&upstream).copied().collect();
        upstream.extend(next);
    }
    let cites = |node: &str| hypotheses.iter().filter(|h| h.supporting_refs.iter().any(|r| r == node)).map(|h| h.id.clone()).collect::<Vec<_>>();
    let mut anchors: BTreeMap<&str, &'static str> = BTreeMap::new();
    for n in &upstream {
        if n.starts_with("missing") {
            anchors.insert(n, "missing_upstream");
        } else if nodes.get(n).is_some_and(|x| x.kind.is_observation()) {
            anchors.insert(n, if is_failure(nodes.get(n)) { "failed_event" } else { "shared_upstream_event" });
        }
    }
    for n in focus_events.iter().filter(|n| is_failure(nodes.get(*n))) {
        anchors.insert(n, "failed_event");
    }
    let path: BTreeSet<&str> = focus_events.iter().chain(upstream.iter()).copied().collect();
    for e in g.edges.iter().filter(|e| e.edge_kind == EdgeKind::Transaction && path.contains(e.dst.as_str())) {
        anchors.insert(e.src.as_str(), "transaction");
    }
    for h in hypotheses {
        for r in &h.supporting_refs {
            if nodes.get(r.as_str()).is_some_and(|n| n.kind == NodeKind::SnapshotGap) {
                anchors.insert(r.as_str(), "source_gap");
            }
        }
    }

    // Reach other entities from each anchor: effects up to 2 hops along linking edges,
    // members of a shared transaction.
    let mut truncated = g.truncated;
    let mut reached_by: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new(); // event → anchors
    let mut total = 0usize;
    for (a, kind) in &anchors {
        let mut seen: BTreeSet<&str> = BTreeSet::new();
        match *kind {
            "transaction" => {
                for e in g.edges.iter().filter(|e| e.edge_kind == EdgeKind::Transaction && e.src == *a) {
                    seen.insert(e.dst.as_str());
                }
            }
            "source_gap" => {}
            _ => {
                let mut q: VecDeque<(&str, usize)> = VecDeque::from([(*a, 0)]);
                while let Some((n, d)) = q.pop_front() {
                    if d >= 2 {
                        continue;
                    }
                    for &m in fwd.get(n).into_iter().flatten() {
                        if m != *a && seen.insert(m) {
                            q.push_back((m, d + 1));
                        }
                    }
                }
            }
        }
        for n in seen {
            total += 1;
            if total > MAX_REACHED {
                truncated = true;
                break;
            }
            reached_by.entry(n).or_default().insert(a);
        }
    }
    let mut linked: BTreeMap<&str, (BTreeSet<&str>, BTreeSet<&str>)> = BTreeMap::new(); // lid → (anchors, events)
    for (ev, via) in &reached_by {
        for lid in entity_of.get(ev).into_iter().flatten().filter(|l| **l != focus.logical_id) {
            let slot = linked.entry(lid).or_default();
            slot.0.extend(via.iter().copied());
            slot.1.insert(ev);
        }
    }
    let same_rule: BTreeMap<&str, &Finding> = all.iter().filter(|f| f.rule_id == focus.rule_id && f.rule_version == focus.rule_version).map(|f| (f.logical_id.as_str(), f)).collect();
    let mut entities: Vec<LinkedEntity> = linked
        .iter()
        .map(|(lid, (via, evs))| {
            let f = same_rule.get(lid);
            let status = match f.map(|f| f.category) {
                Some(Category::ConfirmedMismatch) => "affected",
                Some(Category::Matched | Category::ExpectedDifference) => "unaffected",
                Some(_) => "uncertain",
                None => "no_finding",
            };
            LinkedEntity {
                logical_id: lid.to_string(),
                status: status.into(),
                category: f.map(|f| f.category),
                via: via.iter().map(|s| s.to_string()).collect(),
                evidence_refs: evs.iter().map(|s| s.to_string()).collect(),
            }
        })
        .collect();
    entities.sort_by(|a, b| a.logical_id.cmp(&b.logical_id));
    let count = |s: &str| entities.iter().filter(|e| e.status == s).count();
    let (affected, unaffected, uncertain, no_finding) = (count("affected"), count("unaffected"), count("uncertain"), count("no_finding"));
    let linking_events: BTreeSet<&str> = linked.values().flat_map(|(_, evs)| evs.iter().copied()).collect();
    let sources: BTreeSet<String> = linking_events.iter().filter_map(|e| nodes.get(e).and_then(|n| n.source.clone())).collect();
    let times: Vec<(DateTime<Utc>, String)> = linking_events.iter().filter_map(|e| nodes.get(e).and_then(|n| n.time.clone())).filter_map(|t| parse_t(&t).map(|p| (p, t))).collect();
    let time_window = times.iter().min_by_key(|(p, _)| *p).zip(times.iter().max_by_key(|(p, _)| *p)).map(|(a, b)| TimeWindow { from: a.1.clone(), to: b.1.clone() });
    let unobserved = anchors.values().filter(|k| matches!(**k, "missing_upstream" | "source_gap")).count();
    let complete = !truncated && incomplete_sources.is_empty() && uncertain == 0 && no_finding == 0 && unobserved == 0;
    let anchor_list: Vec<ImpactAnchor> =
        anchors.iter().map(|(n, k)| ImpactAnchor { node: n.to_string(), kind: k.to_string(), hypotheses: cites(n), reached: linked.values().filter(|(via, _)| via.contains(n)).count() }).collect();
    let statement = if anchors.is_empty() {
        "No shared upstream event, transaction or unobserved cause links this finding to other entities in the evidence graph; linked impact is unknown, not zero".to_string()
    } else if complete {
        format!("{} entities are linked to this finding through shared evidence: {affected} affected, {unaffected} unaffected", entities.len())
    } else {
        let mut why = Vec::new();
        if uncertain + no_finding > 0 {
            why.push(format!("{} undetermined", uncertain + no_finding));
        }
        if !incomplete_sources.is_empty() {
            why.push(format!("sources [{}] incomplete", incomplete_sources.join(",")));
        }
        if unobserved > 0 {
            why.push(format!("{unobserved} linking event(s) or range(s) unobserved"));
        }
        if truncated {
            why.push("evidence bounded".into());
        }
        format!("At least {affected} of {} graph-linked entities affected; {} — total is unknown", entities.len(), why.join("; "))
    };
    LinkedImpact {
        anchors: anchor_list,
        linked_count: entities.len(),
        affected_count: affected,
        unaffected_count: unaffected,
        uncertain_count: uncertain,
        no_finding_count: no_finding,
        sample: entities.into_iter().take(SAMPLE).collect(),
        sources: sources.into_iter().collect(),
        time_window,
        truncated,
        complete,
        statement,
    }
}
