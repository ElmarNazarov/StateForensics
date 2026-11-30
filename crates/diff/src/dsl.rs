//! Typed invariant DSL (SF-FR-15). Three-valued evaluation: a comparison that cannot be
//! decided (missing record, missing approved authority, unit without approved conversion)
//! yields `Unknown` with a reason instead of a guess.

use crate::project::SourceState;
use crate::rules::{Authority, RuleSpec};
use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use sf_canonical::{Value, convert, parse_instant};
use std::cell::RefCell;
use std::cmp::Ordering;
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ChildRef {
    #[serde(rename = "entityType")]
    pub entity_type: String,
    pub field: String,
    pub source: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
#[serde(untagged)]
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
    MissingRecord { source: String },
    MissingValue { source: String, field: String },
    NoAuthority { field: String },
    UnitMismatch { left: String, right: String },
    TypeError { detail: String },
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
            Some(st) if st.present => {
                let v = st.fields.get(field).cloned().unwrap_or(Value::Absent);
                Ev::Val(v, Some((source.into(), field.into())))
            }
            _ => Ev::Unknown(Unknown::MissingRecord { source: source.into() }),
        }
    }

    fn authority(&self, field: &str) -> Ev {
        if let Some(a) = applicable_authorities(self.rules, self.entity_type, field, self.sources, self.cutoff).into_iter().next() {
            let st = &self.sources[&a.source];
            *self.used_authority.borrow_mut() = Some((a.source.clone(), a.version));
            return Ev::Val(st.fields.get(field).cloned().unwrap_or(Value::Absent), Some((a.source.clone(), field.into())));
        }
        Ev::Unknown(Unknown::NoAuthority { field: field.into() })
    }
}

/// Approved authorities for `field` of `entity_type` that are valid at `cutoff`, whose source
/// has a present record and whose lifecycle condition (if any) holds, in rule order. The
/// evaluator uses the first; more than one source here means the authority is ambiguous.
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

/// Bring two decimals to a common unit using approved conversions only.
fn align(a: (Decimal, Option<&str>), b: (Decimal, Option<&str>), rules: &RuleSpec) -> Result<(Decimal, Decimal, Option<String>), Unknown> {
    match (a.1, b.1) {
        (None, None) => Ok((a.0, b.0, None)),
        (Some(ua), Some(ub)) if ua == ub => Ok((a.0, b.0, Some(ua.into()))),
        (Some(ua), Some(ub)) => convert(b.0, ub, ua, &rules.conversions).map(|bv| (a.0, bv, Some(ua.to_string()))).map_err(|_| Unknown::UnitMismatch { left: ua.into(), right: ub.into() }),
        (ua, ub) => Err(Unknown::UnitMismatch { left: ua.unwrap_or("-").into(), right: ub.unwrap_or("-").into() }),
    }
}

fn compare(a: &Value, b: &Value, ctx: &Ctx) -> Result<Ordering, Unknown> {
    match (a, b) {
        (Value::Dec { .. }, Value::Dec { .. }) => {
            let (x, y, _) = align(a.as_decimal().unwrap(), b.as_decimal().unwrap(), ctx.rules)?;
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
        let (x, y, _) = align(x, y, ctx.rules)?;
        let tol = ctx.tolerance.unwrap_or_default();
        return Ok((x - y).abs() <= tol);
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
            Some((acc, au)) => match align((acc, au.as_deref()), (d, u), ctx.rules) {
                Ok((x, y, unit)) => match agg {
                    "min" => (x.min(y), unit),
                    "max" => (x.max(y), unit),
                    _ => (x + y, unit),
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
    matches!(u, Unknown::NoAuthority { .. } | Unknown::UnitMismatch { .. } | Unknown::TypeError { .. })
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
            let (Some(x), Some(y), Some((tol, _))) = (a.as_decimal(), b.as_decimal(), t.as_decimal()) else {
                return Err(Unknown::TypeError { detail: "within expects decimals".into() });
            };
            let (x, y, _) = align(x, y, ctx.rules)?;
            Ok(Ev::Bool((x - y).abs() <= tol))
        }
        "in" => {
            let a = present_val(eval(arg(args, 0)?, ctx))?;
            let set = set.unwrap_or(&[]);
            Ok(Ev::Bool(set.iter().any(|s| s == &a || (s.as_text().is_some() && s.as_text() == a.as_text()))))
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
                return Ok(Ev::Val(Value::Dec { v: x.0 * y.0, unit }, None));
            }
            let (x, y, unit) = align(x, y, ctx.rules)?;
            Ok(Ev::Val(Value::Dec { v: if op == "add" { x + y } else { x - y }, unit }, None))
        }
        "transition" => {
            let Some(Expr::Field { field, source }) = args.first() else {
                return Err(Unknown::TypeError { detail: "transition expects a field reference".into() });
            };
            let st = ctx.sources.get(source).ok_or(Unknown::MissingRecord { source: source.clone() })?;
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
    const OPS: &[&str] = &["eq", "ne", "lt", "le", "gt", "ge", "and", "or", "not", "present", "absent", "in", "add", "sub", "mul", "within", "transition"];
    match e {
        Expr::Op { op, args, .. } => {
            if !OPS.contains(&op.as_str()) {
                return Err(format!("unknown operator '{op}'"));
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
