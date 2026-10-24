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
        #[serde(with = "rust_decimal::serde::str")]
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

    #[test]
    fn absent_and_null_are_distinct() {
        assert_ne!(Value::Absent, Value::Null);
        assert!(Value::Absent.is_missing() && Value::Null.is_missing());
    }
}
