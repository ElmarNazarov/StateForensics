//! Plan synthesis (SF-FR-26). Candidates come from the known mismatch and the approved
//! catalog: single actions with their dependency closure, multi-kind action sets and
//! alternative orders, each checked against authority, idempotency, dependencies,
//! preconditions, conflicts and the approved bounds. Ranking prefers minimal risk
//! (reversible, known idempotency, fewer touches). No claim of global optimality.

pub use crate::catalog::Constraints;
use crate::catalog::{ActionDef, ActionKind, Catalog, MANUAL_ONLY, ModelEffect, Precondition, ProposedAction, Rollback, validate_action};
use crate::verify::mismatch_class;
use serde::{Deserialize, Serialize};
use sf_canonical::{sha256_hex, sha256_ref};
use sf_diff::Finding;
use sf_diff::reconcile::EntityView;
use sf_graph::Hypothesis;
use std::collections::{BTreeMap, BTreeSet};

/// Upper bound of candidate sets/orders assessed per request (bounded synthesis).
pub const GENERATION_BUDGET: usize = 64;
/// Largest action set (in distinct catalog actions) whose orders are enumerated.
const MAX_ORDER_SET: usize = 4;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PlanRequest {
    pub case_digest: String,
    pub findings: Vec<Finding>,
    #[serde(default)]
    pub hypotheses: Vec<Hypothesis>,
    pub catalog: Catalog,
    #[serde(default)]
    pub precondition_hash: Option<String>,
    #[serde(default)]
    pub constraints: Constraints,
    /// Externally proposed plans (human or AI); validated like generated ones.
    #[serde(default)]
    pub proposals: Vec<Vec<ProposedAction>>,
    /// Frozen case state used to evaluate typed action preconditions.
    #[serde(default)]
    pub before: Vec<EntityView>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Candidate {
    pub id: String,
    pub actions: Vec<ProposedAction>,
    pub rationale: String,
    pub touched_entities: usize,
    pub reversible: bool,
    pub idempotency_known: bool,
    pub blocked: bool,
    pub reasons: Vec<String>,
    pub lab_profiles: Vec<String>,
    pub rank: Option<usize>,
    /// Sum of the declared per-action lab budgets (seconds).
    #[serde(default)]
    pub estimated_seconds: u64,
    /// Approved rollback / compensation options, reported only (never executed).
    #[serde(default)]
    pub rollback: Vec<Rollback>,
    /// Id of the canonical candidate this one reorders, for alternative orders.
    #[serde(default)]
    pub alternative_of: Option<String>,
    /// Only manual-correction proposals (for a human; never executable).
    #[serde(default)]
    pub manual: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PlanResult {
    pub candidates: Vec<Candidate>,
    pub rejected: Vec<Candidate>,
    pub selected: Option<String>,
    pub digest: String,
    pub note: String,
    /// Manual-correction proposals: listed for a reviewer, never executed (NEEDS_REVIEW).
    #[serde(default)]
    pub manual_proposals: Vec<Candidate>,
    /// Effective bounds applied.
    pub constraints: Constraints,
    /// Candidate sets/orders assessed, and whether the generation budget cut enumeration.
    pub generated: usize,
    pub truncated: bool,
}

fn idem_key(case: &str, kind: ActionKind, lid: &str, extra: &str) -> String {
    format!("idem-{}", &sha256_hex(format!("{case}|{kind:?}|{lid}|{extra}").as_bytes())[..24])
}

fn kind_pref(k: ActionKind) -> u8 {
    match k {
        ActionKind::ReplayEvent => 0,
        ActionKind::RerunBackfill => 1,
        ActionKind::RegenerateProjection | ActionKind::RecomputeView => 2,
        ActionKind::CompensatingEvent => 3,
        ActionKind::ManualCorrection => 4,
    }
}

fn mismatched_sources(f: &Finding) -> Vec<String> {
    f.evidence.iter().map(|e| e.source.clone()).filter(|s| Some(s) != f.authority.as_ref()).collect()
}

fn applies(def: &ActionDef, f: &Finding) -> bool {
    mismatched_sources(f).contains(&def.target_source) || f.authority.as_deref() == Some(def.target_source.as_str())
}

fn actions_for(def: &ActionDef, f: &Finding, hyps: &[Hypothesis], case: &str, pre: Option<&str>) -> Vec<ProposedAction> {
    let mut params = BTreeMap::new();
    let mut extra_refs: Vec<String> = Vec::new();
    if def.kind == ActionKind::ReplayEvent {
        // Replay the upstream events named by supporting evidence (explicit refs only).
        for h in hyps.iter().filter(|h| h.intervention_candidates.iter().any(|c| c == "replay_event")) {
            for r in h.supporting_refs.iter().filter(|r| r.starts_with("ev:")) {
                if !extra_refs.contains(r) {
                    extra_refs.push(r.clone());
                }
            }
        }
    }
    if let (Some(e), Some(a)) = (f.expected.as_ref().and_then(|v| v.as_decimal()), f.actual.as_ref().and_then(|v| v.as_decimal())) {
        params.insert("expected".into(), e.0.to_string());
        params.insert("delta".into(), (e.0 - a.0).to_string());
        params.insert("qty".into(), e.0.to_string());
    }
    if let Some(a) = &f.authority {
        params.insert("authority_source".into(), a.clone());
    }
    if extra_refs.is_empty() {
        extra_refs.push(String::new());
    }
    extra_refs
        .into_iter()
        .map(|r| {
            let mut p = params.clone();
            if !r.is_empty() {
                p.insert("event_ref".into(), r.clone());
            }
            p.insert("target_source".into(), def.target_source.clone());
            ProposedAction {
                kind: def.kind,
                adapter: def.adapter.clone(),
                logical_id: f.logical_id.clone(),
                params: p,
                idempotency_key: idem_key(case, def.kind, &f.logical_id, &r),
                precondition_hash: pre.map(str::to_string),
                depends_on: vec![],
            }
        })
        .collect()
}

/// Fill `depends_on` with the indices of earlier actions of the kinds the action's catalog
/// entry depends on (same entity first; any entity otherwise).
fn link_dependencies(actions: &mut [ProposedAction], cat: &Catalog) {
    for i in 0..actions.len() {
        let Some(def) = cat.actions.iter().find(|d| d.kind == actions[i].kind && d.adapter == actions[i].adapter) else { continue };
        let mut deps = Vec::new();
        for k in &def.depends_on {
            let same: Vec<usize> = (0..i).filter(|j| actions[*j].kind == *k && actions[*j].logical_id == actions[i].logical_id).collect();
            deps.extend(if same.is_empty() { (0..i).filter(|j| actions[*j].kind == *k).collect() } else { same });
        }
        deps.sort_unstable();
        deps.dedup();
        actions[i].depends_on = deps;
    }
}

fn precondition_holds(p: &Precondition, f: &Finding, view: Option<&EntityView>) -> Result<bool, String> {
    match p {
        Precondition::MismatchClass { any_of } => Ok(any_of.contains(&mismatch_class(f.expected.as_ref(), f.actual.as_ref()))),
        Precondition::AuthorityIs { source } => Ok(f.authority.as_deref() == Some(source.as_str())),
        Precondition::SourcePresent { source } => {
            let v = view.ok_or("no frozen case state to evaluate it")?;
            Ok(v.sources.get(source).is_some_and(|s| s.present))
        }
        Precondition::FieldPresent { source, field } => {
            let v = view.ok_or("no frozen case state to evaluate it")?;
            Ok(v.sources.get(source).and_then(|s| s.fields.get(field)).is_some_and(|x| !x.is_missing()))
        }
    }
}

/// Two effects on the same field give the same result in either order: identical effects, or
/// both converge the field to the same authority value.
fn commutes(a: &ModelEffect, b: &ModelEffect) -> bool {
    match (a, b) {
        (ModelEffect::ReconcileToAuthority { authority_source: s1, authority_field: f1, .. }, ModelEffect::ReconcileToAuthority { authority_source: s2, authority_field: f2, .. }) => {
            s1 == s2 && f1 == f2
        }
        _ => a == b,
    }
}

/// Assess a candidate against the catalog, the findings and the bounds.
fn assess(id: String, actions: Vec<ProposedAction>, rationale: String, req: &PlanRequest, cons: &Constraints) -> Candidate {
    let mut reasons = Vec::new();
    let mut manual_only = !actions.is_empty();
    let mut reversible = true;
    let mut idem = true;
    let mut profiles: Vec<String> = Vec::new();
    let mut seconds = 0u64;
    let mut rollback: Vec<Rollback> = Vec::new();
    let mut defs: Vec<Option<&ActionDef>> = Vec::with_capacity(actions.len());
    for (i, a) in actions.iter().enumerate() {
        let f = req.findings.iter().find(|f| f.logical_id == a.logical_id);
        match validate_action(a, &req.catalog, req.precondition_hash.as_deref()) {
            Ok(def) => {
                manual_only = false;
                defs.push(Some(def));
                reversible &= def.reversible;
                seconds += def.resource.max_seconds;
                if let Some(r) = &def.rollback
                    && !rollback.contains(r)
                {
                    rollback.push(r.clone());
                }
                if def.idempotency == "unknown" {
                    idem = false;
                    reasons.push(format!("action {i}: idempotency unknown → blocked (manual review), never retried automatically"));
                }
                let Some(f) = f else {
                    reasons.push(format!("action {i}: no finding for entity {}: an action must come from a known mismatch", a.logical_id));
                    continue;
                };
                if f.authority.as_deref() == Some(def.target_source.as_str()) {
                    reasons.push(format!("action {i}: would modify authoritative source {} to match a non-authoritative one", def.target_source));
                }
                if let Some(auth) = &def.authority
                    && f.authority.as_deref() != Some(auth.as_str())
                {
                    reasons.push(format!("action {i}: bad authority: the action relies on {auth}, but the finding's authority is {}", f.authority.as_deref().unwrap_or("none")));
                }
                if let ModelEffect::ReconcileToAuthority { authority_source, .. } = &def.effect
                    && f.authority.as_deref().is_some_and(|fa| fa != authority_source)
                {
                    reasons.push(format!("action {i}: bad authority: the effect copies from {authority_source}, but the finding's authority is {}", f.authority.as_deref().unwrap_or("none")));
                }
                let view = req.before.iter().find(|v| v.logical_id == a.logical_id);
                for p in &def.preconditions {
                    match precondition_holds(p, f, view) {
                        Ok(true) => {}
                        Ok(false) => reasons.push(format!("action {i}: precondition '{}' does not hold", p.describe())),
                        Err(e) => reasons.push(format!("action {i}: precondition '{}' cannot be evaluated ({e})", p.describe())),
                    }
                }
                if let Some(p) = &def.lab_profile
                    && !profiles.contains(p)
                {
                    profiles.push(p.clone());
                }
                for dep in &def.depends_on {
                    if actions[..i].iter().any(|x| x.kind == *dep) {
                        continue;
                    }
                    if actions[i + 1..].iter().any(|x| x.kind == *dep) {
                        reasons.push(format!("action {i}: dependency {} must run first (order violates depends_on)", dep.name()));
                    } else {
                        reasons.push(format!("action {i}: dependency {} is not part of the plan (no applicable approved action provides it)", dep.name()));
                    }
                }
            }
            Err(e) => {
                defs.push(None);
                if e != MANUAL_ONLY {
                    manual_only = false;
                }
                reasons.push(format!("action {i}: {e}"));
            }
        }
        if let Some(j) = a.depends_on.iter().find(|j| **j >= i) {
            reasons.push(format!("action {i}: depends_on index {j} is not an earlier action"));
        }
    }
    // Conflicts: reused idempotency keys and order-dependent writes to the same field.
    for i in 0..actions.len() {
        for j in i + 1..actions.len() {
            let (a, b) = (&actions[i], &actions[j]);
            if a.idempotency_key == b.idempotency_key {
                if a == b {
                    reasons.push(format!("actions {i} and {j}: duplicate action"));
                } else {
                    reasons.push(format!("actions {i} and {j}: idempotency key reused for different actions"));
                }
                continue;
            }
            let (Some(da), Some(db)) = (defs[i], defs[j]) else { continue };
            if a.logical_id != b.logical_id || da.adapter == db.adapter {
                continue;
            }
            let (Some(wa), Some(wb)) = (da.effect.writes(), db.effect.writes()) else { continue };
            let ordered = da.depends_on.contains(&db.kind) || db.depends_on.contains(&da.kind);
            let additive = matches!(da.effect, ModelEffect::AddParam { .. } | ModelEffect::SetParam { .. }) || matches!(db.effect, ModelEffect::AddParam { .. } | ModelEffect::SetParam { .. });
            if wa == wb && (additive || (!ordered && !commutes(&da.effect, &db.effect))) {
                reasons.push(format!("actions {i} and {j}: conflicting writes to {}.{} of {} ({} vs {}) without a declared order", wa.0, wa.1, a.logical_id, da.adapter, db.adapter));
            }
        }
    }
    let touched = actions.iter().map(|a| a.logical_id.as_str()).collect::<BTreeSet<_>>().len();
    let mut per_def: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
    for (a, d) in actions.iter().zip(&defs) {
        if let Some(d) = d {
            per_def.entry(d.adapter.as_str()).or_default().insert(a.logical_id.as_str());
        }
    }
    for (adapter, lids) in &per_def {
        if let Some(d) = req.catalog.actions.iter().find(|d| d.adapter == *adapter)
            && lids.len() > d.max_entities
        {
            reasons.push(format!("{adapter} touches {} entities, above its approved limit {}", lids.len(), d.max_entities));
        }
    }
    if actions.len() > cons.max_actions {
        reasons.push(format!("{} actions exceed limit {}", actions.len(), cons.max_actions));
    }
    if touched > cons.max_entities {
        reasons.push(format!("{touched} entities exceed limit {}", cons.max_entities));
    }
    if seconds > cons.max_wall_seconds {
        reasons.push(format!("estimated lab time {seconds}s exceeds the wall-clock bound {}s", cons.max_wall_seconds));
    }
    if profiles.len() > cons.max_labs {
        reasons.push(format!("needs {} lab profiles, above the bound {}", profiles.len(), cons.max_labs));
    }
    if actions.is_empty() {
        reasons.push("no applicable approved action".into());
    }
    let manual = manual_only && reasons.iter().all(|r| r.ends_with(MANUAL_ONLY));
    Candidate {
        id,
        actions,
        rationale,
        touched_entities: touched,
        reversible,
        idempotency_known: idem,
        blocked: !reasons.is_empty(),
        reasons,
        lab_profiles: profiles,
        rank: None,
        estimated_seconds: seconds,
        rollback,
        alternative_of: None,
        manual,
    }
}

/// Topological order of catalog actions by kind dependencies; ties by preference.
fn topo<'a>(set: &[&'a ActionDef]) -> Vec<&'a ActionDef> {
    let mut left: Vec<&ActionDef> = set.to_vec();
    left.sort_by_key(|d| (kind_pref(d.kind), d.adapter.clone()));
    let mut out: Vec<&ActionDef> = Vec::new();
    while !left.is_empty() {
        let pos = left.iter().position(|d| d.depends_on.iter().all(|k| !left.iter().any(|x| x.kind == *k))).unwrap_or(0);
        out.push(left.remove(pos));
    }
    out
}

fn permutations<T: Clone>(items: &[T]) -> Vec<Vec<T>> {
    if items.len() <= 1 {
        return vec![items.to_vec()];
    }
    let mut out = Vec::new();
    for i in 0..items.len() {
        let mut rest = items.to_vec();
        let head = rest.remove(i);
        for mut p in permutations(&rest) {
            p.insert(0, head.clone());
            out.push(p);
        }
    }
    out
}

struct Gen<'r> {
    req: &'r PlanRequest,
    cons: Constraints,
    all: Vec<Candidate>,
    ids: BTreeSet<String>,
    generated: usize,
    truncated: bool,
}

impl<'r> Gen<'r> {
    fn actions(&self, defs: &[&ActionDef]) -> Vec<ProposedAction> {
        let mut actions = Vec::new();
        for def in defs {
            for f in self.req.findings.iter().filter(|f| applies(def, f)) {
                let hy: Vec<Hypothesis> = self.req.hypotheses.iter().filter(|h| h.id.contains(&f.finding_id)).cloned().collect();
                actions.extend(actions_for(def, f, &hy, &self.req.case_digest, self.req.precondition_hash.as_deref()));
            }
        }
        link_dependencies(&mut actions, &self.req.catalog);
        actions
    }

    fn rationale(&self, defs: &[&ActionDef]) -> String {
        let supported = |d: &ActionDef| self.req.hypotheses.iter().any(|h| h.intervention_candidates.iter().any(|c| c == d.kind.name()));
        let parts: Vec<String> = defs.iter().map(|d| format!("{} via {}", d.kind.name(), d.adapter)).collect();
        let why = if defs.iter().any(|d| supported(d)) { " (suggested by supporting hypothesis)" } else { " (catalog alternative)" };
        format!("{}{why}", parts.join(" → "))
    }

    /// Assess an ordered action set once; returns the candidate id (None when out of budget).
    fn emit(&mut self, defs: &[&ActionDef], alternative_of: Option<&str>) -> Option<String> {
        let actions = self.actions(defs);
        let id = format!("cand-{}", &sha256_ref(&actions)[7..19]);
        if self.ids.contains(&id) {
            return Some(id);
        }
        if self.generated >= GENERATION_BUDGET {
            self.truncated = true;
            return None;
        }
        self.generated += 1;
        let mut c = assess(id.clone(), actions, self.rationale(defs), self.req, &self.cons);
        c.alternative_of = alternative_of.map(str::to_string);
        self.ids.insert(id.clone());
        self.all.push(c);
        Some(id)
    }

    fn blocked(&self, id: &str) -> bool {
        self.all.iter().find(|c| c.id == id).is_none_or(|c| c.blocked)
    }

    /// Alternative orders of a multi-action set (bounded).
    fn orders(&mut self, defs: &[&ActionDef], canonical: &str) {
        if defs.len() < 2 || defs.len() > MAX_ORDER_SET {
            return;
        }
        for p in permutations(defs) {
            if p.iter().zip(defs).all(|(a, b)| a.adapter == b.adapter && a.kind == b.kind) {
                continue;
            }
            if self.emit(&p, Some(canonical)).is_none() {
                return;
            }
        }
    }
}

/// The catalog actions a def needs before it (transitively), choosing the preferred
/// applicable action per required kind. Missing kinds stay missing (assess reports them).
fn closure<'a>(def: &'a ActionDef, applicable: &[&'a ActionDef]) -> Vec<&'a ActionDef> {
    let mut out: Vec<&ActionDef> = vec![def];
    let mut queue: Vec<ActionKind> = def.depends_on.clone();
    while let Some(k) = queue.pop() {
        if out.iter().any(|d| d.kind == k) {
            continue;
        }
        if let Some(d) = applicable.iter().filter(|d| d.kind == k && d.status == "approved").min_by_key(|d| d.adapter.clone()) {
            out.push(d);
            queue.extend(d.depends_on.iter().copied());
        }
    }
    topo(&out)
}

pub fn synthesize(req: &PlanRequest) -> PlanResult {
    let cons = req.constraints.effective(req.catalog.constraints.as_ref());
    let mut defs: Vec<&ActionDef> = req.catalog.actions.iter().collect();
    defs.sort_by_key(|d| (kind_pref(d.kind), d.adapter.clone()));
    let applicable: Vec<&ActionDef> = defs.into_iter().filter(|d| req.findings.iter().any(|f| applies(d, f))).collect();
    let mut g = Gen { req, cons: cons.clone(), all: Vec::new(), ids: BTreeSet::new(), generated: 0, truncated: false };

    // 1. Each applicable action with its dependency closure, in dependency order.
    let mut sets: Vec<(Vec<&ActionDef>, String)> = Vec::new();
    for def in &applicable {
        let set = closure(def, &applicable);
        if let Some(id) = g.emit(&set, None) {
            sets.push((set, id));
        }
    }
    // 2. Multi-kind action sets: unions of two or three valid closures.
    let valid: Vec<Vec<&ActionDef>> = sets.iter().filter(|(_, id)| !g.blocked(id)).map(|(s, _)| s.clone()).collect();
    let mut combos: Vec<Vec<&ActionDef>> = Vec::new();
    for i in 0..valid.len() {
        for j in i + 1..valid.len() {
            combos.push([valid[i].clone(), valid[j].clone()].concat());
            for k in j + 1..valid.len() {
                combos.push([valid[i].clone(), valid[j].clone(), valid[k].clone()].concat());
            }
        }
    }
    for combo in combos {
        let mut uniq: Vec<&ActionDef> = Vec::new();
        for d in combo {
            if !uniq.iter().any(|u| u.kind == d.kind && u.adapter == d.adapter) {
                uniq.push(d);
            }
        }
        let set = topo(&uniq);
        if let Some(id) = g.emit(&set, None) {
            sets.push((set, id));
        }
    }
    // 3. Alternative orders of every multi-action set.
    for (set, id) in sets.clone() {
        g.orders(&set, &id);
    }
    let (generated, truncated) = (g.generated, g.truncated);
    let mut all = g.all;
    for (i, p) in req.proposals.iter().enumerate() {
        all.push(assess(format!("proposal-{i}"), p.clone(), "externally proposed plan (validated against catalog)".into(), req, &cons));
    }
    let (manual, rest): (Vec<Candidate>, Vec<Candidate>) = all.into_iter().partition(|c| c.manual);
    let (mut ok, mut rejected): (Vec<Candidate>, Vec<Candidate>) = rest.into_iter().partition(|c| !c.blocked);
    ok.sort_by_key(|c| {
        (
            !c.reversible,
            !c.idempotency_known,
            c.lab_profiles.is_empty(),
            c.touched_entities,
            c.actions.len(),
            c.estimated_seconds,
            c.actions.first().map(|a| kind_pref(a.kind)).unwrap_or(9),
            c.id.clone(),
        )
    });
    if ok.len() > cons.max_candidates {
        for mut c in ok.split_off(cons.max_candidates) {
            c.blocked = true;
            c.reasons.push(format!("candidate bound {} reached", cons.max_candidates));
            rejected.push(c);
        }
    }
    for (i, c) in ok.iter_mut().enumerate() {
        c.rank = Some(i + 1);
    }
    rejected.sort_by(|a, b| a.id.cmp(&b.id));
    let selected = ok.first().map(|c| c.id.clone());
    let digest = sha256_ref(&(
        &ok.iter().map(|c| (&c.id, &c.actions)).collect::<Vec<_>>(),
        &rejected.iter().map(|c| (&c.id, &c.reasons)).collect::<Vec<_>>(),
        &manual.iter().map(|c| &c.id).collect::<Vec<_>>(),
    ));
    let mut note = "Ranked by minimal risk heuristics; not a claim of a globally minimal correction. Plans are executable only in a lab or model.".to_string();
    if truncated {
        note.push_str(&format!(" Enumeration stopped at the generation budget ({GENERATION_BUDGET} candidate sets/orders)."));
    }
    PlanResult { candidates: ok, rejected, selected, digest, note, manual_proposals: manual, constraints: cons, generated, truncated }
}
