//! Typed invariant DSL (SF-FR-15). Three-valued evaluation: a comparison that cannot be
//! decided (missing record, missing approved authority, unit without approved conversion)
//! yields `Unknown` with a reason instead of a guess.

use crate::project::SourceState;
use crate::rules::{Authority, RuleSpec};
use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use rust_decimal::RoundingStrategy;
use serde::{Deserialize, Serialize};
use sf_canonical::{UnitError, Value, convert_at, parse_instant};
use std::cell::RefCell;
use std::cmp::Ordering;
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(deny_unknown_fields)]
pub struct ChildRef {
    #[serde(rename = "entityType")]
    pub entity_type: String,
    pub field: String,
    pub source: String,
}

/// Expression node. Unknown keys are rejected: a node with a key no variant models matches
/// no variant and the rule fails to parse (nothing in a rule is silently ignored).
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(untagged, deny_unknown_fields)]
pub enum Expr {
    Op {
        op: String,
        #[serde(default)]
        args: Vec<Expr>,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        set: Option<Vec<Value>>,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        allowed: Option<Vec<(String, String)>>,
    },
    Children {
        children: ChildRef,
        agg: String,
    },
    Field {
        field: String,
        source: String,
    },
    Authority {
        authority: String,
    },
    Lit {
        lit: Value,
    },
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize, PartialOrd, Ord)]
#[serde(tag = "kind", rename_all = "snake_case")]
pub enum Unknown {
    MissingRecord {
        source: String,
    },
    MissingValue {
        source: String,
        field: String,
    },
    NoAuthority {
        field: String,
    },
    /// More than one approved authority applies to the field at the cutoff: the expected
    /// value is undefined (never an arbitrary pick). `sources`: `source@version`, sorted.
    AmbiguousAuthority {
        field: String,
        sources: Vec<String>,
    },
    UnitMismatch {
        left: String,
        right: String,
    },
    /// Several approved rates of the highest version are valid at the cutoff.
    AmbiguousRate {
        left: String,
        right: String,
    },
    TypeError {
        detail: String,
    },
    /// The latest value is not observable: changes ordered only by time overlap within their
    /// clock uncertainty and disagree on this field (§8.1).
    UnorderedChanges {
        source: String,
        field: String,
    },
}

impl Unknown {
    /// Human-readable reason for rule-level unknowns that need more than the debug form.
    pub fn describe(&self) -> String {
        match self {
            Unknown::AmbiguousAuthority { field, sources } => format!("ambiguous authority for {field}: {} applicable ({})", sources.len(), sources.join(", ")),
            Unknown::AmbiguousRate { left, right } => format!("ambiguous conversion {right} -> {left}: several approved rates of one version are valid at the cutoff"),
            other => format!("{other:?}"),
        }
    }
}

#[derive(Debug, Clone, PartialEq)]
pub enum Ev {
    Val(Value, Option<(String, String)>),
    Bool(bool),
    Unknown(Unknown),
}

/// A child entity of the evaluated entity (its `parent` is the evaluated logical id).
#[derive(Debug, Clone, Copy)]
pub struct ChildView<'a> {
    pub logical_id: &'a str,
    pub entity_type: &'a str,
    /// resolved | ambiguous | unmatched
    pub identity: &'a str,
    pub sources: &'a BTreeMap<String, SourceState>,
}

pub struct Ctx<'a> {
    pub logical_id: &'a str,
    pub entity_type: &'a str,
    pub sources: &'a BTreeMap<String, SourceState>,
    pub children: &'a [ChildView<'a>],
    pub rules: &'a RuleSpec,
    pub tolerance: Option<Decimal>,
    /// Comparison scale of `eq`/`ne` (round half to even before comparing).
    pub scale: Option<u32>,
    pub cutoff: DateTime<Utc>,
    /// (source, version) of authorities consulted.
    pub used_authority: RefCell<Option<(String, u32)>>,
    /// (entity type, source) pairs where the value read rests on records being absent
    /// (`present`/`absent` of a missing record, child aggregates). Such a value is only as
    /// good as the completeness and identity resolution of that source.
    pub absences: RefCell<BTreeSet<(String, String)>>,
    /// Aggregated children whose identity is not resolved.
    pub unresolved_children: RefCell<BTreeSet<String>>,
}

impl Ctx<'_> {
    fn field(&self, source: &str, field: &str) -> Ev {
        match self.sources.get(source) {
            Some(st) if st.unordered.contains(field) => Ev::Unknown(Unknown::UnorderedChanges { source: source.into(), field: field.into() }),
            Some(st) if st.present => {
                let v = st.fields.get(field).cloned().unwrap_or(Value::Absent);
                Ev::Val(v, Some((source.into(), field.into())))
            }
            _ => Ev::Unknown(Unknown::MissingRecord { source: source.into() }),
        }
    }

    /// The value of the single applicable authority. None applicable → `NoAuthority`; more
    /// than one (overlapping validity and lifecycle) → `AmbiguousAuthority`: exactly one
    /// authority must apply for the expectation to be defined (SF-FR-14).
    fn authority(&self, field: &str) -> Ev {
        let apps = applicable_authorities(self.rules, self.entity_type, field, self.sources, self.cutoff);
        match apps.as_slice() {
            [] => Ev::Unknown(Unknown::NoAuthority { field: field.into() }),
            [a] if self.sources[&a.source].unordered.contains(field) => Ev::Unknown(Unknown::UnorderedChanges { source: a.source.clone(), field: field.into() }),
            [a] => {
                let st = &self.sources[&a.source];
                *self.used_authority.borrow_mut() = Some((a.source.clone(), a.version));
                Ev::Val(st.fields.get(field).cloned().unwrap_or(Value::Absent), Some((a.source.clone(), field.into())))
            }
            many => {
                let mut sources: Vec<String> = many.iter().map(|a| format!("{}@{}", a.source, a.version)).collect();
                sources.sort();
                Ev::Unknown(Unknown::AmbiguousAuthority { field: field.into(), sources })
            }
        }
    }
}

/// Approved authorities for `field` of `entity_type` that are valid at `cutoff`, whose source
/// has a present record and whose lifecycle condition (if any) holds, in rule order. More
/// than one means the authority is ambiguous (the evaluator reports `AmbiguousAuthority`).
pub fn applicable_authorities<'r>(rules: &'r RuleSpec, entity_type: &str, field: &str, sources: &BTreeMap<String, SourceState>, cutoff: DateTime<Utc>) -> Vec<&'r Authority> {
    rules
        .authorities
        .iter()
        .filter(|a| a.entity_type == entity_type && a.field == field && a.status == "approved")
        .filter(|a| authority_valid_at(a, cutoff))
        .filter(|a| {
            let Some(st) = sources.get(&a.source).filter(|s| s.present) else { return false };
            match &a.lifecycle {
                Some(lc) => st.fields.get(&lc.field).and_then(|v| v.as_text().map(str::to_string)).is_some_and(|s| lc.in_.contains(&s)),
                None => true,
            }
        })
        .collect()
}

/// The authority's validity window contains `cutoff`. Instants, not strings; an unparsable
/// bound never makes an authority valid.
pub fn authority_valid_at(a: &Authority, cutoff: DateTime<Utc>) -> bool {
    let from = a.valid_from.as_deref().map(parse_instant);
    let to = a.valid_to.as_deref().map(parse_instant);
    if matches!(from, Some(None)) || matches!(to, Some(None)) {
        return false;
    }
    !(from.flatten().is_some_and(|f| f > cutoff) || to.flatten().is_some_and(|t| t <= cutoff))
}

/// Authority field names referenced by an expression (recursively).
pub fn authority_fields(e: &Expr, out: &mut Vec<String>) {
    match e {
        Expr::Authority { authority } => out.push(authority.clone()),
        Expr::Op { args, .. } => args.iter().for_each(|a| authority_fields(a, out)),
        _ => {}
    }
}

fn missing_reason(v: &Value, origin: &Option<(String, String)>) -> Unknown {
    let (source, field) = origin.clone().unwrap_or_else(|| ("literal".into(), v.type_name().into()));
    Unknown::MissingValue { source, field }
}

/// Bring two decimals to a common unit using approved conversions valid at the cutoff only:
/// the right operand into the left operand's unit, else (no approved rate that way) the left
/// operand into the right operand's unit. A rate is only ever applied in its approved
/// direction, never inverted (no derived rates, SF-FR-13).
fn align(a: (Decimal, Option<&str>), b: (Decimal, Option<&str>), ctx: &Ctx) -> Result<(Decimal, Decimal, Option<String>), Unknown> {
    align_dir(a, b, ctx).map(|(x, y, unit, _)| (x, y, unit))
}

/// [`align`], also telling whether the left operand was converted (the comparison is then
/// in the right operand's unit).
fn align_dir(a: (Decimal, Option<&str>), b: (Decimal, Option<&str>), ctx: &Ctx) -> Result<(Decimal, Decimal, Option<String>, bool), Unknown> {
    match (a.1, b.1) {
        (None, None) => Ok((a.0, b.0, None, false)),
        (Some(ua), Some(ub)) if ua == ub => Ok((a.0, b.0, Some(ua.into()), false)),
        (Some(ua), Some(ub)) => {
            let ambiguous = || Unknown::AmbiguousRate { left: ua.into(), right: ub.into() };
            match convert_at(b.0, ub, ua, &ctx.rules.conversions, Some(ctx.cutoff)) {
                Ok(bv) => Ok((a.0, bv, Some(ua.to_string()), false)),
                Err(UnitError::AmbiguousConversion { .. }) => Err(ambiguous()),
                Err(UnitError::NoApprovedConversion { .. }) => match convert_at(a.0, ua, ub, &ctx.rules.conversions, Some(ctx.cutoff)) {
                    Ok(av) => Ok((av, b.0, Some(ub.to_string()), true)),
                    Err(UnitError::AmbiguousConversion { .. }) => Err(ambiguous()),
                    Err(_) => Err(Unknown::UnitMismatch { left: ua.into(), right: ub.into() }),
                },
                Err(_) => Err(Unknown::UnitMismatch { left: ua.into(), right: ub.into() }),
            }
        }
        (ua, ub) => Err(Unknown::UnitMismatch { left: ua.unwrap_or("-").into(), right: ub.unwrap_or("-").into() }),
    }
}

/// A tolerance or comparison scale is stated in the left (observed) operand's unit. After
/// the left operand was converted that unit is gone: the comparison is undefined.
fn tolerance_unit_lost(reversed: bool, tolerance: Option<Decimal>, scale: Option<u32>, a: Option<&str>, b: Option<&str>) -> Result<(), Unknown> {
    if reversed && (tolerance.is_some_and(|t| !t.is_zero()) || scale.is_some()) {
        return Err(Unknown::UnitMismatch { left: a.unwrap_or("-").into(), right: b.unwrap_or("-").into() });
    }
    Ok(())
}

fn is_collection(v: &Value) -> bool {
    matches!(v, Value::List { .. } | Value::Set { .. })
}

fn compare(a: &Value, b: &Value, ctx: &Ctx) -> Result<Ordering, Unknown> {
    if is_collection(a) || is_collection(b) {
        return Err(Unknown::TypeError { detail: format!("{} and {} are not ordered (lists and sets support eq, ne, in and contains)", a.type_name(), b.type_name()) });
    }
    match (a, b) {
        (Value::Dec { .. }, Value::Dec { .. }) => {
            let (x, y, _) = align(a.as_decimal().unwrap(), b.as_decimal().unwrap(), ctx)?;
            Ok(x.cmp(&y))
        }
        (Value::Time { v: x }, Value::Time { v: y }) => Ok(x.cmp(y)),
        (Value::Bool { v: x }, Value::Bool { v: y }) => Ok(x.cmp(y)),
        _ => match (a.as_text(), b.as_text()) {
            (Some(x), Some(y)) => Ok(x.cmp(y)),
            _ => Err(Unknown::TypeError { detail: format!("cannot compare {} with {}", a.type_name(), b.type_name()) }),
        },
    }
}

fn eq_tol(a: &Value, b: &Value, ctx: &Ctx) -> Result<bool, Unknown> {
    if let (Some(x), Some(y)) = (a.as_decimal(), b.as_decimal()) {
        let (ua, ub) = (x.1, y.1);
        let (mut x, mut y, _, reversed) = align_dir(x, y, ctx)?;
        tolerance_unit_lost(reversed, ctx.tolerance, ctx.scale, ua, ub)?;
        if let Some(dp) = ctx.scale {
            x = x.round_dp_with_strategy(dp, RoundingStrategy::MidpointNearestEven);
            y = y.round_dp_with_strategy(dp, RoundingStrategy::MidpointNearestEven);
        }
        let tol = ctx.tolerance.unwrap_or_default();
        return Ok(x.checked_sub(y).ok_or_else(|| overflow("eq"))?.abs() <= tol);
    }
    // Lists compare element-wise in contract order; sets compare by their canonical element
    // keys, so equal sets compare equal whatever the order or duplicates (also for a set
    // literal written out of order). A list never equals a set: the contract declares one or
    // the other.
    match (a, b) {
        (Value::List { v: x }, Value::List { v: y }) => return Ok(x == y),
        (Value::Set { v: x }, Value::Set { v: y }) => {
            let keys = |v: &[Value]| v.iter().map(Value::canonical_key).collect::<BTreeSet<_>>();
            return Ok(keys(x) == keys(y));
        }
        (Value::List { .. }, Value::Set { .. }) | (Value::Set { .. }, Value::List { .. }) => {
            return Err(Unknown::TypeError { detail: "cannot compare a list with a set".into() });
        }
        _ => {}
    }
    compare(a, b, ctx).map(|o| o == Ordering::Equal)
}

pub fn eval(e: &Expr, ctx: &Ctx) -> Ev {
    match e {
        Expr::Lit { lit } => Ev::Val(lit.clone(), None),
        Expr::Field { field, source } => ctx.field(source, field),
        Expr::Authority { authority } => ctx.authority(authority),
        Expr::Children { children, agg } => eval_children(children, agg, ctx),
        Expr::Op { op, args, set, allowed } => eval_op(op, args, set.as_deref(), allowed.as_deref(), ctx),
    }
}

fn eval_children(c: &ChildRef, agg: &str, ctx: &Ctx) -> Ev {
    let mut sum: Option<(Decimal, Option<String>)> = None;
    let mut count = 0u64;
    // The aggregate assumes the child set observed in `c.source` is the whole child set.
    ctx.absences.borrow_mut().insert((c.entity_type.clone(), c.source.clone()));
    for ch in ctx.children.iter().filter(|ch| ch.entity_type == c.entity_type) {
        if ch.identity != "resolved" {
            ctx.unresolved_children.borrow_mut().insert(ch.logical_id.to_string());
        }
        let Some(st) = ch.sources.get(&c.source).filter(|s| s.present) else { continue };
        let cid = ch.logical_id;
        count += 1;
        if agg == "count" {
            continue;
        }
        let v = st.fields.get(&c.field).cloned().unwrap_or(Value::Absent);
        let Some((d, u)) = v.as_decimal() else {
            return Ev::Unknown(Unknown::MissingValue { source: c.source.clone(), field: format!("{}.{}", cid, c.field) });
        };
        sum = Some(match sum {
            None => (d, u.map(str::to_string)),
            Some((acc, au)) => match align((acc, au.as_deref()), (d, u), ctx) {
                Ok((x, y, unit)) => match agg {
                    "min" => (x.min(y), unit),
                    "max" => (x.max(y), unit),
                    _ => match x.checked_add(y) {
                        Some(s) => (s, unit),
                        None => return Ev::Unknown(overflow("sum")),
                    },
                },
                Err(u) => return Ev::Unknown(u),
            },
        });
    }
    match agg {
        "count" => Ev::Val(Value::dec(Decimal::from(count), None), None),
        _ => match sum {
            Some((d, u)) => Ev::Val(Value::Dec { v: d, unit: u }, None),
            None if agg == "sum" => Ev::Val(Value::dec(Decimal::ZERO, None), None),
            None => Ev::Unknown(Unknown::MissingRecord { source: c.source.clone() }),
        },
    }
}

fn as_bool(ev: Ev) -> Result<bool, Unknown> {
    match ev {
        Ev::Bool(b) => Ok(b),
        Ev::Unknown(u) => Err(u),
        Ev::Val(Value::Bool { v }, _) => Ok(v),
        Ev::Val(v, _) => Err(Unknown::TypeError { detail: format!("expected bool, got {}", v.type_name()) }),
    }
}

fn as_val(ev: Ev) -> Result<(Value, Option<(String, String)>), Unknown> {
    match ev {
        Ev::Val(v, o) => Ok((v, o)),
        Ev::Bool(b) => Ok((Value::Bool { v: b }, None)),
        Ev::Unknown(u) => Err(u),
    }
}

fn present_val(ev: Ev) -> Result<Value, Unknown> {
    let (v, o) = as_val(ev)?;
    if v.is_missing() {
        return Err(missing_reason(&v, &o));
    }
    Ok(v)
}

/// Rule-level unknowns (no applicable authority, unit or type problems) mean the comparison
/// itself is undefined; they take precedence over a missing observed record.
fn rule_level(u: &Unknown) -> bool {
    matches!(u, Unknown::NoAuthority { .. } | Unknown::AmbiguousAuthority { .. } | Unknown::UnitMismatch { .. } | Unknown::AmbiguousRate { .. } | Unknown::TypeError { .. })
}

/// Evaluate both operands of a binary comparison before reporting any unknown.
fn operands(args: &[Expr], ctx: &Ctx) -> Result<(Value, Value), Unknown> {
    let a = present_val(eval(arg(args, 0)?, ctx));
    let b = present_val(eval(arg(args, 1)?, ctx));
    match (a, b) {
        (Ok(a), Ok(b)) => Ok((a, b)),
        (Err(x), Err(y)) => Err(if rule_level(&y) && !rule_level(&x) { y } else { x }),
        (Err(x), Ok(_)) | (Ok(_), Err(x)) => Err(x),
    }
}

fn eval_op(op: &str, args: &[Expr], set: Option<&[Value]>, allowed: Option<&[(String, String)]>, ctx: &Ctx) -> Ev {
    let res: Result<Ev, Unknown> = (|| match op {
        "and" | "or" => {
            let mut unknown = None;
            for a in args {
                match as_bool(eval(a, ctx)) {
                    Ok(b) if op == "and" && !b => return Ok(Ev::Bool(false)),
                    Ok(b) if op == "or" && b => return Ok(Ev::Bool(true)),
                    Ok(_) => {}
                    Err(u) => {
                        unknown.get_or_insert(u);
                    }
                }
            }
            match unknown {
                Some(u) => Err(u),
                None => Ok(Ev::Bool(op == "and")),
            }
        }
        "not" => Ok(Ev::Bool(!as_bool(eval(arg(args, 0)?, ctx))?)),
        "present" | "absent" => {
            let p = match eval(arg(args, 0)?, ctx) {
                Ev::Val(v, _) => !v.is_missing(),
                Ev::Unknown(Unknown::MissingRecord { source }) => {
                    ctx.absences.borrow_mut().insert((ctx.entity_type.to_string(), source));
                    false
                }
                Ev::Unknown(u) => return Err(u),
                Ev::Bool(_) => true,
            };
            Ok(Ev::Bool(if op == "present" { p } else { !p }))
        }
        "eq" | "ne" | "lt" | "le" | "gt" | "ge" => {
            let (a, b) = operands(args, ctx)?;
            let r = match op {
                "eq" => eq_tol(&a, &b, ctx)?,
                "ne" => !eq_tol(&a, &b, ctx)?,
                _ => {
                    let o = compare(&a, &b, ctx)?;
                    match op {
                        "lt" => o == Ordering::Less,
                        "le" => o != Ordering::Greater,
                        "gt" => o == Ordering::Greater,
                        _ => o != Ordering::Less,
                    }
                }
            };
            Ok(Ev::Bool(r))
        }
        "within" => {
            let (a, b) = operands(args, ctx)?;
            let t = present_val(eval(arg(args, 2)?, ctx))?;
            let Some((tol, tol_unit)) = t.as_decimal() else {
                return Err(Unknown::TypeError { detail: "within expects a decimal tolerance".into() });
            };
            // Temporal window: two instants within `tol` seconds of each other.
            if let (Value::Time { v: x }, Value::Time { v: y }) = (&a, &b) {
                if tol_unit.is_some_and(|u| u != "s") {
                    return Err(Unknown::TypeError { detail: format!("within over timestamps takes a tolerance in seconds, got unit {}", tol_unit.unwrap_or_default()) });
                }
                let ms = Decimal::from((*x - *y).num_milliseconds()).abs();
                return Ok(Ev::Bool(ms <= tol.checked_mul(Decimal::from(1000)).ok_or_else(|| overflow("within"))?));
            }
            let (Some(x), Some(y)) = (a.as_decimal(), b.as_decimal()) else {
                return Err(Unknown::TypeError { detail: "within expects two decimals or two timestamps".into() });
            };
            let (ua, ub) = (x.1, y.1);
            let (x, y, unit, reversed) = align_dir(x, y, ctx)?;
            // A unitless tolerance is in the left operand's unit; after the left operand was
            // converted it applies only when it names the comparison unit itself.
            if tol_unit.is_none_or(|u| Some(u) != unit.as_deref()) {
                tolerance_unit_lost(reversed, Some(tol), None, ua, ub)?;
            }
            Ok(Ev::Bool(x.checked_sub(y).ok_or_else(|| overflow("within"))?.abs() <= tol))
        }
        "in" => {
            let a = present_val(eval(arg(args, 0)?, ctx))?;
            let set = set.unwrap_or(&[]);
            let member = |a: &Value| set.iter().any(|s| s == a || (s.as_text().is_some() && s.as_text() == a.as_text()));
            // A list or set is `in` the literal set when every element is (subset).
            match &a {
                Value::List { v } | Value::Set { v } => Ok(Ev::Bool(v.iter().all(member))),
                _ => Ok(Ev::Bool(member(&a))),
            }
        }
        "contains" => {
            let (c, e) = operands(args, ctx)?;
            match &c {
                Value::List { v } | Value::Set { v } => Ok(Ev::Bool(v.iter().any(|x| x == &e))),
                other => Err(Unknown::TypeError { detail: format!("contains expects a list or set, got {}", other.type_name()) }),
            }
        }
        "add" | "sub" | "mul" => {
            let a = present_val(eval(arg(args, 0)?, ctx))?;
            let b = present_val(eval(arg(args, 1)?, ctx))?;
            let (Some(x), Some(y)) = (a.as_decimal(), b.as_decimal()) else {
                return Err(Unknown::TypeError { detail: format!("{op} expects decimals") });
            };
            if op == "mul" {
                let unit = x.1.or(y.1).map(str::to_string);
                if x.1.is_some() && y.1.is_some() {
                    return Err(Unknown::TypeError { detail: "mul of two unit-bearing values".into() });
                }
                return Ok(Ev::Val(Value::Dec { v: x.0.checked_mul(y.0).ok_or_else(|| overflow(op))?, unit }, None));
            }
            let (x, y, unit) = align(x, y, ctx)?;
            let v = if op == "add" { x.checked_add(y) } else { x.checked_sub(y) };
            Ok(Ev::Val(Value::Dec { v: v.ok_or_else(|| overflow(op))?, unit }, None))
        }
        "transition" => {
            let Some(Expr::Field { field, source }) = args.first() else {
                return Err(Unknown::TypeError { detail: "transition expects a field reference".into() });
            };
            let st = ctx.sources.get(source).ok_or(Unknown::MissingRecord { source: source.clone() })?;
            // Only a history ordered by offsets of one change feed shows every state. Snapshots
            // sampled over time, or events ordered by timestamps across partitions, can hide
            // intermediate states (or order them wrongly): a change seen there is undecidable.
            if st.order_basis != "offset" {
                let states: Vec<&str> = st.history.iter().filter_map(|h| h.get(field).and_then(|v| v.as_text())).collect();
                if states.windows(2).any(|w| w[0] != w[1]) {
                    return Err(Unknown::TypeError {
                        detail: format!(
                            "transition of {field} in {source} needs a history ordered by change-feed offsets; this history is ordered by '{}' (sampled snapshots or time order can hide intermediate states)",
                            if st.order_basis.is_empty() { "unknown" } else { st.order_basis.as_str() }
                        ),
                    });
                }
            }
            let allowed = allowed.unwrap_or(&[]);
            let mut prev: Option<String> = None;
            for h in &st.history {
                let Some(cur) = h.get(field).and_then(|v| v.as_text()).map(str::to_string) else { continue };
                if let Some(p) = &prev
                    && p != &cur
                    && !allowed.iter().any(|(f, t)| f == p && t == &cur)
                {
                    return Ok(Ev::Bool(false));
                }
                prev = Some(cur);
            }
            Ok(Ev::Bool(true))
        }
        other => Err(Unknown::TypeError { detail: format!("unknown operator '{other}'") }),
    })();
    res.unwrap_or_else(Ev::Unknown)
}

/// Decimal overflow: the result is undefined for this entity (never rounded or saturated).
fn overflow(op: &str) -> Unknown {
    Unknown::TypeError { detail: format!("decimal overflow in {op}") }
}

fn arg(args: &[Expr], i: usize) -> Result<&Expr, Unknown> {
    args.get(i).ok_or(Unknown::TypeError { detail: format!("missing argument {i}") })
}

/// Sources, authority fields and child references an expression reads.
#[derive(Debug, Default, Clone, PartialEq, Eq)]
pub struct Refs {
    pub sources: BTreeSet<String>,
    pub authorities: BTreeSet<String>,
    /// (child entity type, source)
    pub children: BTreeSet<(String, String)>,
}

pub fn collect_refs(e: &Expr, r: &mut Refs) {
    match e {
        Expr::Field { source, .. } => {
            r.sources.insert(source.clone());
        }
        Expr::Authority { authority } => {
            r.authorities.insert(authority.clone());
        }
        Expr::Children { children, .. } => {
            r.sources.insert(children.source.clone());
            r.children.insert((children.entity_type.clone(), children.source.clone()));
        }
        Expr::Op { args, .. } => args.iter().for_each(|a| collect_refs(a, r)),
        Expr::Lit { .. } => {}
    }
}

/// Static validation of an expression tree (used when a rule is submitted for review).
pub fn validate(e: &Expr) -> Result<(), String> {
    const OPS: &[&str] = &["eq", "ne", "lt", "le", "gt", "ge", "and", "or", "not", "present", "absent", "in", "contains", "add", "sub", "mul", "within", "transition"];
    match e {
        Expr::Op { op, args, set, allowed } => {
            if !OPS.contains(&op.as_str()) {
                return Err(format!("unknown operator '{op}'"));
            }
            // Missing operands would make every value a violation (an empty set or no allowed
            // transition), so the rule is refused instead of evaluated.
            if op == "in" && set.is_none() {
                return Err("operator 'in' needs a 'set' of values".into());
            }
            if op == "transition" {
                if allowed.is_none() {
                    return Err("operator 'transition' needs the 'allowed' transitions".into());
                }
                if !matches!(args.first(), Some(Expr::Field { .. })) {
                    return Err("operator 'transition' expects a field reference".into());
                }
            }
            let arity = match op.as_str() {
                "not" | "present" | "absent" | "in" | "transition" => Some(1),
                "within" => Some(3),
                "and" | "or" => None,
                _ => Some(2),
            };
            if let Some(n) = arity
                && args.len() != n
            {
                return Err(format!("operator '{op}' expects {n} argument(s), got {}", args.len()));
            }
            args.iter().try_for_each(validate)
        }
        Expr::Children { agg, .. } if !["sum", "count", "min", "max"].contains(&agg.as_str()) => Err(format!("unknown aggregate '{agg}'")),
        _ => Ok(()),
    }
}
