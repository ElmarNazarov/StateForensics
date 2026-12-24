use crate::value::Value;
use chrono::{DateTime, LocalResult, NaiveDate, NaiveDateTime, TimeZone, Utc};
use chrono_tz::Tz;
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;
use thiserror::Error;

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum FieldType {
    String,
    Id,
    Decimal,
    Integer,
    Bool,
    Timestamp,
    Date,
    /// Ordered list of scalar `items` (a JSON array in the source); order is significant.
    List,
    /// Unordered set of scalar `items` (a JSON array in the source); canonical order,
    /// duplicates removed, so source order never makes a difference.
    Set,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct FieldSpec {
    #[serde(rename = "type")]
    pub ty: FieldType,
    #[serde(default)]
    pub unit: Option<String>,
    /// Maximum fractional digits accepted; more digits is an error (never silent rounding).
    #[serde(default)]
    pub scale: Option<u32>,
    /// Raw column/attribute name when it differs from the canonical field name.
    #[serde(default)]
    pub source: Option<String>,
    #[serde(default, rename = "nullTokens")]
    pub null_tokens: Vec<String>,
    /// Element type of a `list` or `set` field (a scalar type; its unit, scale and null
    /// tokens apply to each element).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub items: Option<Box<FieldSpec>>,
}

impl FieldSpec {
    pub fn of(ty: FieldType) -> Self {
        FieldSpec { ty, unit: None, scale: None, source: None, null_tokens: vec![], items: None }
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "lowercase")]
pub enum DstPolicy {
    /// Ambiguous local times (DST fold) are rejected. Default.
    #[default]
    Reject,
    Earliest,
    Latest,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct NormalizePolicy {
    /// IANA zone used to interpret timestamps without offset.
    #[serde(default = "utc")]
    pub zone: String,
    #[serde(default)]
    pub dst: DstPolicy,
    /// Trim surrounding whitespace of string/id values (explicit, approved normalisation).
    #[serde(default)]
    pub trim: bool,
}

fn utc() -> String {
    "UTC".into()
}

impl Default for NormalizePolicy {
    fn default() -> Self {
        Self { zone: utc(), dst: DstPolicy::Reject, trim: false }
    }
}

#[derive(Debug, Clone, Error, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "code", rename_all = "SCREAMING_SNAKE_CASE")]
pub enum NormError {
    #[error("invalid decimal '{raw}'")]
    InvalidDecimal { raw: String },
    #[error("decimal '{raw}' exceeds scale {scale}")]
    ScaleExceeded { raw: String, scale: u32 },
    #[error("invalid integer '{raw}'")]
    InvalidInteger { raw: String },
    #[error("invalid boolean '{raw}'")]
    InvalidBool { raw: String },
    #[error("invalid timestamp '{raw}'")]
    InvalidTimestamp { raw: String },
    #[error("ambiguous local time '{raw}' in {zone} (DST)")]
    AmbiguousLocalTime { raw: String, zone: String },
    #[error("non-existent local time '{raw}' in {zone} (DST gap)")]
    NonexistentLocalTime { raw: String, zone: String },
    #[error("unknown time zone '{zone}'")]
    UnknownZone { zone: String },
    #[error("invalid date '{raw}'")]
    InvalidDate { raw: String },
    #[error("invalid list or set '{raw}': {reason}")]
    InvalidList { raw: String, reason: String },
}

/// Exact decimal parsing (SF-FR-08): never rounds. A value with more significant digits than
/// the 28-digit precision, or outside the representable range, is refused (None); trailing
/// zeros of the fraction past the precision lose nothing and are dropped.
pub fn parse_decimal_exact(s: &str) -> Option<Decimal> {
    if let Ok(d) = Decimal::from_str_exact(s) {
        return Some(d);
    }
    let (int, frac) = s.split_once('.')?;
    match frac.trim_end_matches('0') {
        "" => Decimal::from_str_exact(int).ok(),
        f if f.len() < frac.len() => Decimal::from_str_exact(&format!("{int}.{f}")).ok(),
        _ => None,
    }
}

fn is_plain_decimal(s: &str) -> bool {
    let body = s.strip_prefix(['-', '+']).unwrap_or(s);
    let mut parts = body.splitn(2, '.');
    let int = parts.next().unwrap_or("");
    let frac = parts.next();
    !int.is_empty() && int.bytes().all(|b| b.is_ascii_digit()) && frac.is_none_or(|f| !f.is_empty() && f.bytes().all(|b| b.is_ascii_digit()))
}

/// Normalize one raw field. `None` means the field was absent in the source record.
pub fn normalize_field(raw: Option<&str>, spec: &FieldSpec, policy: &NormalizePolicy) -> Result<Value, NormError> {
    let Some(raw0) = raw else { return Ok(Value::Absent) };
    let s = if policy.trim || !matches!(spec.ty, FieldType::String | FieldType::Id) { raw0.trim() } else { raw0 };
    if spec.null_tokens.iter().any(|t| t == s) {
        return Ok(Value::Null);
    }
    if s.is_empty() && !matches!(spec.ty, FieldType::String) {
        return Ok(Value::Null);
    }
    match spec.ty {
        FieldType::String => Ok(Value::str(s)),
        FieldType::Id => Ok(Value::id(s)),
        FieldType::Decimal => {
            if !is_plain_decimal(s) {
                return Err(NormError::InvalidDecimal { raw: s.into() });
            }
            let d = parse_decimal_exact(s).ok_or_else(|| NormError::InvalidDecimal { raw: s.into() })?;
            if let Some(scale) = spec.scale
                && d.scale() > scale
            {
                // Only reject when significant digits would be lost.
                let n = d.normalize();
                if n.scale() > scale {
                    return Err(NormError::ScaleExceeded { raw: s.into(), scale });
                }
            }
            Ok(Value::dec(d, spec.unit.as_deref()))
        }
        FieldType::Integer => {
            let body = s.strip_prefix(['-', '+']).unwrap_or(s);
            if body.is_empty() || !body.bytes().all(|b| b.is_ascii_digit()) {
                return Err(NormError::InvalidInteger { raw: s.into() });
            }
            let d = parse_decimal_exact(s).ok_or_else(|| NormError::InvalidInteger { raw: s.into() })?;
            Ok(Value::dec(d, spec.unit.as_deref()))
        }
        FieldType::Bool => match s {
            "true" | "TRUE" | "True" => Ok(Value::Bool { v: true }),
            "false" | "FALSE" | "False" => Ok(Value::Bool { v: false }),
            _ => Err(NormError::InvalidBool { raw: s.into() }),
        },
        FieldType::Timestamp => parse_timestamp(s, policy).map(|v| Value::Time { v }),
        FieldType::Date => NaiveDate::parse_from_str(s, "%Y-%m-%d").map(|d| Value::str(d.format("%Y-%m-%d").to_string())).map_err(|_| NormError::InvalidDate { raw: s.into() }),
        FieldType::List | FieldType::Set => {
            let items = normalize_items(s, spec, policy)?;
            Ok(if spec.ty == FieldType::Set { Value::set_of(items) } else { Value::List { v: items } })
        }
    }
}

/// Elements of a list or set: the raw value is a JSON array of scalars (strings, numbers
/// with their exact text, booleans, null). Each element is normalised with the `items` spec.
fn normalize_items(s: &str, spec: &FieldSpec, policy: &NormalizePolicy) -> Result<Vec<Value>, NormError> {
    let bad = |reason: &str| NormError::InvalidList { raw: s.into(), reason: reason.into() };
    let item = spec.items.as_deref().ok_or_else(|| bad("list/set field declares no items type"))?;
    if matches!(item.ty, FieldType::List | FieldType::Set) {
        return Err(bad("nested lists and sets are not supported"));
    }
    let raw: Vec<&serde_json::value::RawValue> = serde_json::from_str(s).map_err(|_| bad("not a JSON array"))?;
    raw.into_iter()
        .map(|r| {
            let t = r.get().trim();
            let text = match t.as_bytes().first() {
                Some(b'"') => Some(serde_json::from_str::<String>(t).map_err(|_| bad("invalid string element"))?),
                Some(b'[' | b'{') => return Err(bad("elements must be scalars")),
                _ if t == "null" => None,
                _ => Some(t.to_string()),
            };
            match text {
                None => Ok(Value::Null),
                Some(x) => normalize_field(Some(&x), item, policy),
            }
        })
        .collect()
}

/// Parse a validity bound or evaluation instant: RFC 3339 with any offset, or a date-only
/// `YYYY-MM-DD` meaning midnight UTC. Bounds are compared as instants, never as strings.
pub fn parse_instant(s: &str) -> Option<DateTime<Utc>> {
    if let Ok(dt) = DateTime::parse_from_rfc3339(s) {
        return Some(dt.with_timezone(&Utc));
    }
    NaiveDate::parse_from_str(s, "%Y-%m-%d").ok().and_then(|d| d.and_hms_opt(0, 0, 0)).map(|n| n.and_utc())
}

/// RFC 3339 with offset → UTC. Naive local time is interpreted in the policy zone;
/// DST folds follow the explicit policy and DST gaps are always rejected.
pub fn parse_timestamp(s: &str, policy: &NormalizePolicy) -> Result<DateTime<Utc>, NormError> {
    if let Ok(dt) = DateTime::parse_from_rfc3339(s) {
        return Ok(dt.with_timezone(&Utc));
    }
    let naive =
        NaiveDateTime::parse_from_str(s, "%Y-%m-%dT%H:%M:%S%.f").or_else(|_| NaiveDateTime::parse_from_str(s, "%Y-%m-%d %H:%M:%S%.f")).map_err(|_| NormError::InvalidTimestamp { raw: s.into() })?;
    let tz: Tz = policy.zone.parse().map_err(|_| NormError::UnknownZone { zone: policy.zone.clone() })?;
    match tz.from_local_datetime(&naive) {
        LocalResult::Single(dt) => Ok(dt.with_timezone(&Utc)),
        LocalResult::Ambiguous(a, b) => match policy.dst {
            DstPolicy::Reject => Err(NormError::AmbiguousLocalTime { raw: s.into(), zone: policy.zone.clone() }),
            DstPolicy::Earliest => Ok(a.min(b).with_timezone(&Utc)),
            DstPolicy::Latest => Ok(a.max(b).with_timezone(&Utc)),
        },
        LocalResult::None => Err(NormError::NonexistentLocalTime { raw: s.into(), zone: policy.zone.clone() }),
    }
}

/// Normalize a whole record according to a field schema. Fields present in the raw record
/// but not declared in the schema are reported (caller quarantines: no silent reinterpretation).
pub fn normalize_record(raw: &BTreeMap<String, Option<String>>, schema: &BTreeMap<String, FieldSpec>, policy: &NormalizePolicy) -> Result<BTreeMap<String, Value>, (String, NormError)> {
    let mut out = BTreeMap::new();
    for (name, spec) in schema {
        let col = spec.source.as_deref().unwrap_or(name);
        let rawv = raw.get(col).map(|o| o.as_deref());
        let v = match rawv {
            None => Value::Absent,
            Some(None) => Value::Null,
            Some(Some(s)) => normalize_field(Some(s), spec, policy).map_err(|e| (name.clone(), e))?,
        };
        out.insert(name.clone(), v);
    }
    Ok(out)
}

/// Raw columns not declared in the schema (by raw column name).
pub fn undeclared_columns(raw: &BTreeMap<String, Option<String>>, schema: &BTreeMap<String, FieldSpec>) -> Vec<String> {
    raw.keys().filter(|k| !schema.iter().any(|(n, s)| s.source.as_deref().unwrap_or(n) == k.as_str())).cloned().collect()
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;
    use std::str::FromStr;

    fn spec(ty: FieldType) -> FieldSpec {
        FieldSpec { ty, unit: None, scale: None, source: None, null_tokens: vec![], items: None }
    }

    #[test]
    fn ids_keep_leading_zeros() {
        let v = normalize_field(Some("000123"), &spec(FieldType::Id), &NormalizePolicy::default()).unwrap();
        assert_eq!(v, Value::id("000123"));
    }

    #[test]
    fn decimal_rejects_float_notation_and_locale() {
        let p = NormalizePolicy::default();
        for bad in ["1e3", "1,5", "1 000", "0x10", "", ".5", "5."] {
            let r = normalize_field(Some(bad), &spec(FieldType::Decimal), &p);
            assert!(bad.is_empty() && r == Ok(Value::Null) || r.is_err(), "{bad} -> {r:?}");
        }
        assert_eq!(normalize_field(Some("10.50"), &spec(FieldType::Decimal), &p).unwrap(), Value::dec(Decimal::from_str("10.50").unwrap(), None));
    }

    /// SF-FR-08 / SF-FR-13 / SF-T-08: exact decimal parsing. A value with more significant
    /// digits than the 28-digit precision is refused, never rounded; two such values that differ
    /// only past the precision must not normalise to the same number.
    #[test]
    fn decimal_past_precision_is_refused_not_rounded() {
        let p = NormalizePolicy::default();
        for raw in ["123456789012.1234567890123456785", "123456789012.1234567890123456789", "0.12345678901234567890123456789"] {
            let r = normalize_field(Some(raw), &spec(FieldType::Decimal), &p);
            assert_eq!(r, Err(NormError::InvalidDecimal { raw: raw.into() }), "{raw}");
        }
        // Above the largest representable value: refused (no panic, no saturation).
        let r = normalize_field(Some("79228162514264337593543950336"), &spec(FieldType::Decimal), &p);
        assert!(matches!(r, Err(NormError::InvalidDecimal { .. })), "{r:?}");
        let r = normalize_field(Some("-79228162514264337593543950336"), &spec(FieldType::Integer), &p);
        assert!(matches!(r, Err(NormError::InvalidInteger { .. })), "{r:?}");
        // Trailing zeros past the precision lose nothing: accepted with the exact value.
        let v = normalize_field(Some("1.50000000000000000000000000000000"), &spec(FieldType::Decimal), &p).unwrap();
        assert_eq!(v.as_decimal().map(|d| d.0), Some(Decimal::from_str_exact("1.5").unwrap()));
        // Exactly 28 fractional digits still fit.
        let raw = "0.1234567890123456789012345678";
        let v = normalize_field(Some(raw), &spec(FieldType::Decimal), &p).unwrap();
        assert_eq!(v.as_decimal().map(|d| d.0.to_string()), Some(raw.to_string()));
        // With a declared scale, the scale is checked on the exact value.
        let mut s = spec(FieldType::Decimal);
        s.scale = Some(2);
        assert!(normalize_field(Some("1.0000000000000000000000000000000001"), &s, &p).is_err());
    }

    #[test]
    fn decimal_scale_never_rounds() {
        let mut s = spec(FieldType::Decimal);
        s.scale = Some(2);
        let p = NormalizePolicy::default();
        assert!(matches!(normalize_field(Some("1.005"), &s, &p), Err(NormError::ScaleExceeded { .. })));
        assert!(normalize_field(Some("1.500"), &s, &p).is_ok());
    }

    #[test]
    fn dst_ambiguity_rejected_by_default_and_gap_always() {
        let mut p = NormalizePolicy { zone: "Europe/Berlin".into(), ..Default::default() };
        // 2026-10-25 02:30 occurs twice in Berlin.
        assert!(matches!(parse_timestamp("2026-10-25 02:30:00", &p), Err(NormError::AmbiguousLocalTime { .. })));
        p.dst = DstPolicy::Earliest;
        assert_eq!(parse_timestamp("2026-10-25 02:30:00", &p).unwrap().to_rfc3339(), "2026-10-25T00:30:00+00:00");
        // 2026-03-29 02:30 does not exist in Berlin.
        assert!(matches!(parse_timestamp("2026-03-29 02:30:00", &p), Err(NormError::NonexistentLocalTime { .. })));
    }

    #[test]
    fn null_tokens_and_absent() {
        let mut s = spec(FieldType::Decimal);
        s.null_tokens = vec!["N/A".into()];
        let p = NormalizePolicy::default();
        assert_eq!(normalize_field(Some("N/A"), &s, &p).unwrap(), Value::Null);
        assert_eq!(normalize_field(None, &s, &p).unwrap(), Value::Absent);
        let schema: BTreeMap<_, _> = [("qty".to_string(), s)].into();
        let raw: BTreeMap<String, Option<String>> = [("other".to_string(), Some("1".into()))].into();
        assert_eq!(normalize_record(&raw, &schema, &p).unwrap()["qty"], Value::Absent);
        assert_eq!(undeclared_columns(&raw, &schema), vec!["other".to_string()]);
    }

    fn coll(ty: FieldType, item: FieldType) -> FieldSpec {
        FieldSpec { items: Some(Box::new(spec(item))), ..spec(ty) }
    }

    /// SF-FR-13 / §8.2: sets compare without order, lists keep the contract order; elements
    /// are normalised with the scalar rules (exact decimals, leading zeros kept).
    #[test]
    fn set_and_list_fields_follow_the_contract() {
        let p = NormalizePolicy::default();
        let set = coll(FieldType::Set, FieldType::Id);
        let a = normalize_field(Some(r#"["b","007","a","b"]"#), &set, &p).unwrap();
        let b = normalize_field(Some(r#"["a","007","b"]"#), &set, &p).unwrap();
        assert_eq!(a, b);
        assert_eq!(a, Value::Set { v: vec![Value::id("007"), Value::id("a"), Value::id("b")] });
        let list = coll(FieldType::List, FieldType::Id);
        assert_ne!(normalize_field(Some(r#"["a","b"]"#), &list, &p).unwrap(), normalize_field(Some(r#"["b","a"]"#), &list, &p).unwrap());
        let decs = coll(FieldType::Set, FieldType::Decimal);
        let v = normalize_field(Some("[10.50, 2, null]"), &decs, &p).unwrap();
        assert_eq!(v, Value::set_of(vec![Value::dec(Decimal::from_str("10.5").unwrap(), None), Value::dec(Decimal::from(2), None), Value::Null]));
        assert_eq!(normalize_field(Some("[]"), &list, &p).unwrap(), Value::List { v: vec![] });
        assert_eq!(normalize_field(Some(""), &list, &p).unwrap(), Value::Null);
        for bad in ["a,b", "[[1]]", "[{\"a\":1}]", "{\"a\":1}"] {
            assert!(matches!(normalize_field(Some(bad), &list, &p), Err(NormError::InvalidList { .. })), "{bad}");
        }
        // Elements follow the scalar rules: float notation is not a decimal.
        assert!(matches!(normalize_field(Some("[1e3]"), &decs, &p), Err(NormError::InvalidDecimal { .. })));
        // A list without an element type is refused.
        assert!(matches!(normalize_field(Some("[1]"), &spec(FieldType::List), &p), Err(NormError::InvalidList { .. })));
    }

    proptest! {
        /// Set normalisation is independent of element order and duplication.
        #[test]
        fn set_normalisation_ignores_order_and_duplicates(items in proptest::collection::vec("[a-d0-9]{1,3}", 0..8), seed in 0usize..1000) {
            let p = NormalizePolicy::default();
            let set = coll(FieldType::Set, FieldType::Id);
            let mut shuffled = items.clone();
            if !shuffled.is_empty() {
                let n = shuffled.len();
                shuffled.rotate_left(seed % n);
                shuffled.push(shuffled[0].clone());
            }
            let js = |v: &Vec<String>| serde_json::to_string(v).unwrap();
            let a = normalize_field(Some(&js(&items)), &set, &p).unwrap();
            let b = normalize_field(Some(&js(&shuffled)), &set, &p).unwrap();
            prop_assert_eq!(&a, &b);
            // Idempotent: re-normalising the canonical elements gives the same value.
            if let Value::Set { v } = &a {
                let again: Vec<String> = v.iter().map(|x| x.as_text().unwrap().to_string()).collect();
                prop_assert_eq!(normalize_field(Some(&js(&again)), &set, &p).unwrap(), a.clone());
            }
            // A list keeps order: equal only when the sequences are equal.
            let list = coll(FieldType::List, FieldType::Id);
            let la = normalize_field(Some(&js(&items)), &list, &p).unwrap();
            let lb = normalize_field(Some(&js(&shuffled)), &list, &p).unwrap();
            prop_assert_eq!(la == lb, items == shuffled);
        }

        #[test]
        fn decimal_parse_is_exact(int in -1_000_000_000i64..1_000_000_000, frac in 0u32..10_000) {
            let raw = format!("{int}.{frac:04}");
            let v = normalize_field(Some(&raw), &spec(FieldType::Decimal), &NormalizePolicy::default()).unwrap();
            let (d, _) = v.as_decimal().unwrap();
            prop_assert_eq!(d.to_string(), raw);
        }

        #[test]
        fn normalization_is_deterministic(s in "[0-9]{1,12}") {
            let p = NormalizePolicy::default();
            let a = normalize_field(Some(&s), &spec(FieldType::Id), &p).unwrap();
            let b = normalize_field(Some(&s), &spec(FieldType::Id), &p).unwrap();
            prop_assert_eq!(a, b);
        }
    }
}
