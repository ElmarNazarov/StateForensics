use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize, Hash)]
#[serde(rename_all = "snake_case")]
pub enum ActionKind {
    ReplayEvent,
    RegenerateProjection,
    RerunBackfill,
    CompensatingEvent,
    RecomputeView,
    ManualCorrection,
}

impl ActionKind {
    pub fn name(self) -> &'static str {
        match self {
            ActionKind::ReplayEvent => "replay_event",
            ActionKind::RegenerateProjection => "regenerate_projection",
            ActionKind::RerunBackfill => "rerun_backfill",
            ActionKind::CompensatingEvent => "compensating_event",
            ActionKind::RecomputeView => "recompute_view",
            ActionKind::ManualCorrection => "manual_correction",
        }
    }
}

/// Effect of an action in the reference state model.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(tag = "op", rename_all = "snake_case")]
pub enum ModelEffect {
    /// Bring `field` of `source` to the authoritative value (idempotent handler semantics).
    ReconcileToAuthority { source: String, field: String, authority_source: String, authority_field: String },
    /// Add `params[param]` to `field` (re-applies an event's delta; idempotent only with keys).
    AddParam { source: String, field: String, param: String },
    /// Overwrite `field` with `params[param]` (direct mutation).
    SetParam { source: String, field: String, param: String },
    /// Copy another field of the entity into `field` (projection rebuild / derived view
    /// recomputation from the system's own durable data).
    CopyField { source: String, field: String, from_source: String, from_field: String },
    /// No modeled state change (proposal only).
    None,
}

impl ModelEffect {
    /// The (source, field) the effect writes, if any.
    pub fn writes(&self) -> Option<(&str, &str)> {
        match self {
            ModelEffect::ReconcileToAuthority { source, field, .. }
            | ModelEffect::AddParam { source, field, .. }
            | ModelEffect::SetParam { source, field, .. }
            | ModelEffect::CopyField { source, field, .. } => Some((source, field)),
            ModelEffect::None => None,
        }
    }
    /// The (source, field) pairs the effect reads besides params.
    pub fn reads(&self) -> Vec<(&str, &str)> {
        match self {
            ModelEffect::ReconcileToAuthority { authority_source, authority_field, .. } => vec![(authority_source, authority_field)],
            ModelEffect::CopyField { from_source, from_field, .. } => vec![(from_source, from_field)],
            ModelEffect::AddParam { source, field, .. } => vec![(source, field)],
            _ => vec![],
        }
    }
}

/// Typed precondition of an action, evaluated against the finding and the frozen case state
/// before an action is proposed (§8.5 "each action declares preconditions").
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(tag = "check", rename_all = "snake_case")]
pub enum Precondition {
    /// The entity has a present record in `source`.
    SourcePresent { source: String },
    /// `source.field` holds a value (not absent or null) in the entity's state.
    FieldPresent { source: String, field: String },
    /// The finding's mismatch class is one of `in` (`actual_lt_expected`, `actual_gt_expected`,
    /// `one_side_missing`, `differs`).
    MismatchClass {
        #[serde(rename = "in")]
        any_of: Vec<String>,
    },
    /// The finding's authority source is `source`.
    AuthorityIs { source: String },
}

impl Precondition {
    pub fn describe(&self) -> String {
        match self {
            Precondition::SourcePresent { source } => format!("record present in {source}"),
            Precondition::FieldPresent { source, field } => format!("{source}.{field} present"),
            Precondition::MismatchClass { any_of } => format!("mismatch class in {any_of:?}"),
            Precondition::AuthorityIs { source } => format!("authority is {source}"),
        }
    }
}

/// Declared resource budget of one execution of the action in a lab (§8.5 "resource").
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Resource {
    /// Upper bound of lab wall-clock seconds per action execution.
    #[serde(default = "d60")]
    pub max_seconds: u64,
}
fn d60() -> u64 {
    60
}
impl Default for Resource {
    fn default() -> Self {
        Resource { max_seconds: 60 }
    }
}

/// Approved rollback or compensation of an action, if one exists. It is reported, never
/// executed automatically (§8.5 "report rollback/compensation possibilities separately").
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Rollback {
    pub kind: ActionKind,
    pub adapter: String,
    #[serde(default)]
    pub note: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ActionDef {
    pub kind: ActionKind,
    /// Approved typed adapter id, e.g. `warehouse.replay-reservation@1`.
    pub adapter: String,
    pub description: String,
    pub status: String,
    /// keyed | natural | unknown
    pub idempotency: String,
    pub reversible: bool,
    /// Declared side effects; anything other than lab/mocked effects is rejected.
    pub side_effects: Vec<String>,
    /// Affected-entity limit of this action in one plan.
    pub max_entities: usize,
    /// Source this action changes in the lab. Must not be the authority for the target field.
    pub target_source: String,
    pub effect: ModelEffect,
    /// Lab adapter profile implementing the action, if any (`None` → model only).
    #[serde(default)]
    pub lab_profile: Option<String>,
    /// Actions that must run first (by kind).
    #[serde(default)]
    pub depends_on: Vec<ActionKind>,
    /// True for direct field writes; forbidden unless `allow_direct_mutation` in policy.
    #[serde(default)]
    pub direct_mutation: bool,
    /// Typed preconditions; an action whose precondition does not hold is not proposed.
    #[serde(default)]
    pub preconditions: Vec<Precondition>,
    /// Authoritative source the action relies on (it reads its values). When declared it must
    /// be the finding's authority.
    #[serde(default)]
    pub authority: Option<String>,
    #[serde(default)]
    pub resource: Resource,
    /// Approved rollback / compensation, reported separately.
    #[serde(default)]
    pub rollback: Option<Rollback>,
}

/// Plan synthesis bounds (§8.5): candidates 10, actions per plan 100, affected entities 1k,
/// wall clock 30 min, 2 labs. A catalog or request may only tighten them.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Constraints {
    #[serde(default = "c10")]
    pub max_candidates: usize,
    #[serde(default = "c100")]
    pub max_actions: usize,
    #[serde(default = "c1000")]
    pub max_entities: usize,
    #[serde(default = "c1800")]
    pub max_wall_seconds: u64,
    #[serde(default = "c2")]
    pub max_labs: usize,
}
fn c10() -> usize {
    10
}
fn c100() -> usize {
    100
}
fn c1000() -> usize {
    1000
}
fn c1800() -> u64 {
    1800
}
fn c2() -> usize {
    2
}
impl Default for Constraints {
    fn default() -> Self {
        Constraints { max_candidates: 10, max_actions: 100, max_entities: 1000, max_wall_seconds: 1800, max_labs: 2 }
    }
}

impl Constraints {
    /// The tighter of `self`, `other` and the hard bounds.
    pub fn effective(&self, other: Option<&Constraints>) -> Constraints {
        let hard = Constraints::default();
        let o = other.cloned().unwrap_or_default();
        Constraints {
            max_candidates: self.max_candidates.min(o.max_candidates).min(hard.max_candidates),
            max_actions: self.max_actions.min(o.max_actions).min(hard.max_actions),
            max_entities: self.max_entities.min(o.max_entities).min(hard.max_entities),
            max_wall_seconds: self.max_wall_seconds.min(o.max_wall_seconds).min(hard.max_wall_seconds),
            max_labs: self.max_labs.min(o.max_labs).min(hard.max_labs),
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Catalog {
    pub version: u32,
    pub actions: Vec<ActionDef>,
    #[serde(default)]
    pub allow_direct_mutation: bool,
    /// Approved per-project bounds (may only tighten the defaults).
    #[serde(default)]
    pub constraints: Option<Constraints>,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ProposedAction {
    pub kind: ActionKind,
    pub adapter: String,
    pub logical_id: String,
    #[serde(default)]
    pub params: BTreeMap<String, String>,
    pub idempotency_key: String,
    #[serde(default)]
    pub precondition_hash: Option<String>,
    #[serde(default)]
    pub depends_on: Vec<usize>,
}

pub const ALLOWED_SIDE_EFFECTS: &[&str] = &["lab_state_change", "mocked_outbound", "lab_ack_ledger", "none"];
const IDEMPOTENCY: &[&str] = &["keyed", "natural", "unknown"];
const STATUSES: &[&str] = &["approved", "draft", "retired"];
const FORBIDDEN_PARAM_KEYS: &[&str] = &["sql", "query", "command", "cmd", "shell", "script", "endpoint", "url", "host", "dsn", "connection", "password", "token"];

/// Error text for a manual correction: it is a proposal for a human, never executed.
pub const MANUAL_ONLY: &str = "manual_correction is a human proposal only (NEEDS_REVIEW): never executed by the model or a lab";

/// Validate a proposed action against the approved catalog (T-24).
pub fn validate_action<'c>(a: &ProposedAction, cat: &'c Catalog, current_precondition: Option<&str>) -> Result<&'c ActionDef, String> {
    let def = cat.actions.iter().find(|d| d.kind == a.kind && d.adapter == a.adapter).ok_or_else(|| format!("action {:?}/{} is not in the approved catalog", a.kind, a.adapter))?;
    if def.status != "approved" {
        return Err(format!("adapter {} is not approved", def.adapter));
    }
    if let Some(bad) = a.params.keys().find(|k| FORBIDDEN_PARAM_KEYS.contains(&k.to_lowercase().as_str())) {
        return Err(format!("parameter '{bad}' is forbidden: no arbitrary SQL, commands or live endpoints"));
    }
    if let Some(v) = a.params.values().find(|v| {
        let l = v.to_lowercase();
        l.contains("://") || l.contains("update ") || l.contains("delete ") || l.contains("insert ") || l.contains("drop ")
    }) {
        return Err(format!("parameter value '{v}' looks like a live endpoint or SQL statement"));
    }
    if let Some(s) = def.side_effects.iter().find(|s| !ALLOWED_SIDE_EFFECTS.contains(&s.as_str())) {
        return Err(format!("side effect '{s}' is not allowed (only lab/mocked effects)"));
    }
    if def.direct_mutation && !cat.allow_direct_mutation {
        return Err("direct mutation is forbidden by policy".into());
    }
    if def.kind == ActionKind::ManualCorrection {
        return Err(MANUAL_ONLY.into());
    }
    if let (Some(want), Some(cur)) = (a.precondition_hash.as_deref(), current_precondition)
        && want != cur
    {
        return Err("stale precondition: evidence changed since the plan was created".into());
    }
    if a.idempotency_key.is_empty() {
        return Err("missing idempotency key".into());
    }
    Ok(def)
}

fn adapter_id_ok(s: &str) -> bool {
    let Some((name, ver)) = s.split_once('@') else { return false };
    !name.is_empty()
        && name.chars().all(|c| c.is_ascii_lowercase() || c.is_ascii_digit() || matches!(c, '.' | '-' | '_'))
        && !ver.is_empty()
        && ver.chars().all(|c| c.is_ascii_digit())
}

/// Structural validation of an approved action catalog (run when a rule set is created, so a
/// malformed catalog never reaches plan time).
pub fn validate_catalog(cat: &Catalog) -> Vec<String> {
    let mut errors = Vec::new();
    if cat.version == 0 {
        errors.push("catalog version must be ≥ 1".to_string());
    }
    let hard = Constraints::default();
    if let Some(c) = &cat.constraints {
        for (name, v, max) in [
            ("max_candidates", c.max_candidates as u64, hard.max_candidates as u64),
            ("max_actions", c.max_actions as u64, hard.max_actions as u64),
            ("max_entities", c.max_entities as u64, hard.max_entities as u64),
            ("max_wall_seconds", c.max_wall_seconds, hard.max_wall_seconds),
            ("max_labs", c.max_labs as u64, hard.max_labs as u64),
        ] {
            if v == 0 || v > max {
                errors.push(format!("constraints.{name} = {v} must be between 1 and the bound {max}"));
            }
        }
    }
    let mut seen = BTreeSet::new();
    let kinds: BTreeSet<ActionKind> = cat.actions.iter().map(|d| d.kind).collect();
    for (i, d) in cat.actions.iter().enumerate() {
        let at = format!("action {i} ({})", d.adapter);
        if !adapter_id_ok(&d.adapter) {
            errors.push(format!("{at}: adapter id must look like name@version (lowercase name, numeric version)"));
        }
        if !seen.insert((d.kind, d.adapter.clone())) {
            errors.push(format!("{at}: duplicate kind/adapter"));
        }
        if !STATUSES.contains(&d.status.as_str()) {
            errors.push(format!("{at}: status '{}' must be one of {STATUSES:?}", d.status));
        }
        if !IDEMPOTENCY.contains(&d.idempotency.as_str()) {
            errors.push(format!("{at}: idempotency '{}' must be one of {IDEMPOTENCY:?}", d.idempotency));
        }
        for s in d.side_effects.iter().filter(|s| !ALLOWED_SIDE_EFFECTS.contains(&s.as_str())) {
            errors.push(format!("{at}: side effect '{s}' is not allowed (only {ALLOWED_SIDE_EFFECTS:?})"));
        }
        if d.max_entities == 0 || d.max_entities > hard.max_entities {
            errors.push(format!("{at}: max_entities {} must be between 1 and {}", d.max_entities, hard.max_entities));
        }
        if d.resource.max_seconds == 0 || d.resource.max_seconds > hard.max_wall_seconds {
            errors.push(format!("{at}: resource.max_seconds {} must be between 1 and {}", d.resource.max_seconds, hard.max_wall_seconds));
        }
        if d.target_source.trim().is_empty() {
            errors.push(format!("{at}: target_source required"));
        }
        if let Some((src, field)) = d.effect.writes()
            && (src.is_empty() || field.is_empty())
        {
            errors.push(format!("{at}: effect must name a source and a field"));
        }
        if let Some((src, _)) = d.effect.writes()
            && src != d.target_source
        {
            errors.push(format!("{at}: effect writes {src}, but target_source is {}", d.target_source));
        }
        if let Some(p) = &d.lab_profile
            && !adapter_id_ok(p)
        {
            errors.push(format!("{at}: lab_profile '{p}' must look like name@version"));
        }
        if let Some(a) = &d.authority
            && a == &d.target_source
        {
            errors.push(format!("{at}: an action cannot change its own authority source {a}"));
        }
        for dep in &d.depends_on {
            if *dep == d.kind {
                errors.push(format!("{at}: depends on its own kind"));
            } else if !kinds.contains(dep) {
                errors.push(format!("{at}: depends on {} which no catalog action provides", dep.name()));
            }
        }
        if let Some(r) = &d.rollback
            && !cat.actions.iter().any(|x| x.kind == r.kind && x.adapter == r.adapter)
        {
            errors.push(format!("{at}: rollback {}/{} is not in the catalog", r.kind.name(), r.adapter));
        }
        for p in &d.preconditions {
            if let Precondition::MismatchClass { any_of } = p
                && (any_of.is_empty() || any_of.iter().any(|c| !matches!(c.as_str(), "actual_lt_expected" | "actual_gt_expected" | "one_side_missing" | "differs")))
            {
                errors.push(format!("{at}: mismatch_class precondition must list known classes"));
            }
        }
    }
    // Kind-level dependency cycles make every candidate unsatisfiable.
    let edges: BTreeMap<ActionKind, BTreeSet<ActionKind>> = kinds
        .iter()
        .map(|k| (*k, cat.actions.iter().filter(|d| d.kind == *k).flat_map(|d| d.depends_on.iter().copied()).collect()))
        .collect();
    fn visit(k: ActionKind, edges: &BTreeMap<ActionKind, BTreeSet<ActionKind>>, stack: &mut Vec<ActionKind>, done: &mut BTreeSet<ActionKind>) -> Option<Vec<ActionKind>> {
        if let Some(pos) = stack.iter().position(|x| *x == k) {
            return Some(stack[pos..].to_vec());
        }
        if done.contains(&k) {
            return None;
        }
        stack.push(k);
        for d in edges.get(&k).into_iter().flatten() {
            if let Some(c) = visit(*d, edges, stack, done) {
                return Some(c);
            }
        }
        stack.pop();
        done.insert(k);
        None
    }
    let mut done = BTreeSet::new();
    for k in &kinds {
        if let Some(cycle) = visit(*k, &edges, &mut Vec::new(), &mut done) {
            errors.push(format!("dependency cycle between kinds {:?}", cycle.iter().map(|k| k.name()).collect::<Vec<_>>()));
            break;
        }
    }
    errors
}
