use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use std::fmt;

/// Typed canonical value. `Absent` (field not present in the source record) is distinct
/// from `Null` (present, explicitly empty) — spec §8.2 "preserve null/absent distinctions".
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(tag = "t", rename_all = "lowercase")]
pub enum Value {
    Absent,
    Null,
    Str {
        v: String,
    },
    /// Identifier: compared as an exact string; leading zeros are significant.
    Id {
        v: String,
    },
    /// Exact decimal with optional unit/currency (e.g. "EUR", "pcs").
    Dec {
        #[serde(with = "exact_dec")]
        v: Decimal,
        #[serde(default, skip_serializing_if = "Option::is_none")]
        unit: Option<String>,
    },
    Bool {
        v: bool,
    },
    Time {
        v: DateTime<Utc>,
    },
    /// Ordered list: element order is the contract's order and is significant.
    List {
        v: Vec<Value>,
    },
    /// Unordered set: elements are kept in canonical order without duplicates (see
    /// [`Value::set_of`]), so equal sets are equal values whatever the source order.
    Set {
        v: Vec<Value>,
    },
}

/// Decimals in JSON: written as a string, read exactly (SF-FR-08). A value past the 28-digit
/// precision or out of range is an error, never rounded.
mod exact_dec {
    use rust_decimal::Decimal;
    use serde::{Deserializer, Serializer, de};

    pub fn serialize<S: Serializer>(d: &Decimal, s: S) -> Result<S::Ok, S::Error> {
        rust_decimal::serde::str::serialize(d, s)
    }

    pub fn deserialize<'de, D: Deserializer<'de>>(d: D) -> Result<Decimal, D::Error> {
        struct Exact;
        impl de::Visitor<'_> for Exact {
            type Value = Decimal;
            fn expecting(&self, f: &mut std::fmt::Formatter) -> std::fmt::Result {
                f.write_str("an exact decimal string")
            }
            fn visit_str<E: de::Error>(self, s: &str) -> Result<Decimal, E> {
                crate::normalize::parse_decimal_exact(s).ok_or_else(|| E::custom(format!("decimal '{s}' does not fit the 28-digit precision exactly")))
            }
        }
        d.deserialize_str(Exact)
    }
}

impl Value {
    pub fn str(s: impl Into<String>) -> Self {
        Value::Str { v: s.into() }
    }
    pub fn id(s: impl Into<String>) -> Self {
        Value::Id { v: s.into() }
    }
    pub fn dec(d: Decimal, unit: Option<&str>) -> Self {
        Value::Dec { v: d, unit: unit.map(str::to_string) }
    }
    /// A set value in canonical form: elements sorted by [`Value::canonical_key`] and
    /// deduplicated (equal elements, e.g. `10.5` and `10.50` of one unit, are one element).
    pub fn set_of(mut items: Vec<Value>) -> Self {
        items.sort_by_cached_key(Value::canonical_key);
        items.dedup();
        Value::Set { v: items }
    }
    /// Deterministic sort key of a value: equal values have equal keys (decimals are keyed
    /// by their normalised digits and unit).
    pub fn canonical_key(&self) -> String {
        match self {
            Value::Dec { v, unit } => format!("dec\u{1f}{}\u{1f}{}", v.normalize(), unit.as_deref().unwrap_or("")),
            Value::List { v } => format!("list\u{1f}{}", v.iter().map(Value::canonical_key).collect::<Vec<_>>().join("\u{1e}")),
            Value::Set { v } => format!("set\u{1f}{}", v.iter().map(Value::canonical_key).collect::<Vec<_>>().join("\u{1e}")),
            other => serde_json::to_string(other).unwrap_or_default(),
        }
    }
    pub fn is_missing(&self) -> bool {
        matches!(self, Value::Absent | Value::Null)
    }
    pub fn as_decimal(&self) -> Option<(Decimal, Option<&str>)> {
        match self {
            Value::Dec { v, unit } => Some((*v, unit.as_deref())),
            _ => None,
        }
    }
    /// Text used for string comparisons (status values, identifiers).
    pub fn as_text(&self) -> Option<&str> {
        match self {
            Value::Str { v } | Value::Id { v } => Some(v),
            _ => None,
        }
    }
    pub fn type_name(&self) -> &'static str {
        match self {
            Value::Absent => "absent",
            Value::Null => "null",
            Value::Str { .. } => "str",
            Value::Id { .. } => "id",
            Value::Dec { .. } => "dec",
            Value::Bool { .. } => "bool",
            Value::Time { .. } => "time",
            Value::List { .. } => "list",
            Value::Set { .. } => "set",
        }
    }
}

impl fmt::Display for Value {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Value::Absent => write!(f, "<absent>"),
            Value::Null => write!(f, "<null>"),
            Value::Str { v } | Value::Id { v } => write!(f, "{v}"),
            Value::Dec { v, unit: Some(u) } => write!(f, "{v} {u}"),
            Value::Dec { v, unit: None } => write!(f, "{v}"),
            Value::Bool { v } => write!(f, "{v}"),
            Value::Time { v } => write!(f, "{}", v.to_rfc3339()),
            Value::List { v } => write!(f, "[{}]", v.iter().map(|x| x.to_string()).collect::<Vec<_>>().join(", ")),
            Value::Set { v } => write!(f, "{{{}}}", v.iter().map(|x| x.to_string()).collect::<Vec<_>>().join(", ")),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::str::FromStr;

    #[test]
    fn decimal_round_trips_as_string_without_float() {
        let v = Value::dec(Decimal::from_str("0.10").unwrap(), Some("EUR"));
        let s = serde_json::to_string(&v).unwrap();
        assert_eq!(s, r#"{"t":"dec","v":"0.10","unit":"EUR"}"#);
        let back: Value = serde_json::from_str(&s).unwrap();
        assert_eq!(back, v);
    }

    /// SF-FR-08: a decimal read from JSON (a rule literal, an engine input) is exact: digits past
    /// the 28-digit precision are an error, never rounded.
    #[test]
    fn decimal_from_json_is_exact_or_refused() {
        let r = serde_json::from_str::<Value>(r#"{"t":"dec","v":"0.12345678901234567890123456789"}"#);
        assert!(r.is_err(), "{r:?}");
        let r = serde_json::from_str::<Value>(r#"{"t":"dec","v":"79228162514264337593543950336"}"#);
        assert!(r.is_err(), "{r:?}");
        let v: Value = serde_json::from_str(r#"{"t":"dec","v":"1.2500000000000000000000000000000","unit":"EUR"}"#).unwrap();
        assert_eq!(v, Value::dec(Decimal::from_str("1.25").unwrap(), Some("EUR")));
    }

    #[test]
    fn set_is_canonical_and_list_keeps_order() {
        let d = |s: &str| Value::dec(Decimal::from_str(s).unwrap(), None);
        let a = Value::set_of(vec![Value::str("b"), Value::str("a"), Value::str("b")]);
        let b = Value::set_of(vec![Value::str("a"), Value::str("b")]);
        assert_eq!(a, b);
        assert_eq!(Value::set_of(vec![d("10.50"), d("10.5"), d("2")]), Value::set_of(vec![d("2"), d("10.5")]));
        assert_ne!(Value::List { v: vec![Value::str("a"), Value::str("b")] }, Value::List { v: vec![Value::str("b"), Value::str("a")] });
        let s = serde_json::to_string(&b).unwrap();
        assert_eq!(s, r#"{"t":"set","v":[{"t":"str","v":"a"},{"t":"str","v":"b"}]}"#);
        assert_eq!(serde_json::from_str::<Value>(&s).unwrap(), b);
    }

    proptest::proptest! {
        /// SF-NFR-19: equality and the canonical key (the hash used for sets and digests)
        /// agree: decimals equal by value whatever their scale, and a set is the same value
        /// whatever the order and duplicates of its elements.
        #[test]
        fn equality_agrees_with_canonical_key(
            xs in proptest::collection::vec((-5000i64..5000, 0u32..4, 0u32..3), 1..12),
            seed in 0usize..1000,
        ) {
            let d = |(m, sc, pad): (i64, u32, u32)| {
                let mut v = Decimal::new(m, sc);
                v.rescale(sc + pad);
                Value::dec(v, Some("EUR"))
            };
            let vals: Vec<Value> = xs.iter().copied().map(d).collect();
            for a in &vals {
                for b in &vals {
                    proptest::prop_assert_eq!(a == b, a.canonical_key() == b.canonical_key());
                }
            }
            let mut shuffled: Vec<Value> = vals.iter().chain(vals.iter().take(seed % vals.len() + 1)).cloned().collect();
            let n = shuffled.len();
            shuffled.rotate_left(seed % n);
            shuffled.reverse();
            let a = Value::set_of(vals.clone());
            let b = Value::set_of(shuffled);
            proptest::prop_assert_eq!(a.canonical_key(), b.canonical_key());
            proptest::prop_assert_eq!(&a, &b);
            proptest::prop_assert_eq!(&Value::set_of(match &a { Value::Set { v } => v.clone(), _ => unreachable!() }), &a);
        }
    }

    #[test]
    fn absent_and_null_are_distinct() {
        assert_ne!(Value::Absent, Value::Null);
        assert!(Value::Absent.is_missing() && Value::Null.is_missing());
    }
}
