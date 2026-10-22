use serde::{Deserialize, Serialize};
use sf_diff::Finding;
use sf_diff::reconcile::Category;
use std::collections::BTreeSet;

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
}

/// Impact scope of a finding's class (same rule/version and category). Never claims a
/// complete total when sources are incomplete or entities are unresolved (SF-FR-24).
pub fn impact_scope(focus: &Finding, all: &[Finding], incomplete_sources: &[String]) -> ImpactScope {
    let same_rule = |f: &&Finding| f.rule_id == focus.rule_id && f.rule_version == focus.rule_version;
    let affected: BTreeSet<&str> = all.iter().filter(same_rule).filter(|f| f.category == focus.category).map(|f| f.logical_id.as_str()).collect();
    let uncertain: BTreeSet<&str> = all
        .iter()
        .filter(same_rule)
        .filter(|f| matches!(f.category, Category::SourceGap | Category::AmbiguousIdentity | Category::PendingWindow | Category::PossibleMismatch))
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
    ImpactScope {
        rule: format!("{}@{}", focus.rule_id, focus.rule_version),
        category: focus.category,
        affected_count: affected.len(),
        affected_sample: affected.iter().take(100).map(|s| s.to_string()).collect(),
        uncertain_count: uncertain.len(),
        incomplete_sources: incomplete_sources.to_vec(),
        complete,
        statement,
    }
}
