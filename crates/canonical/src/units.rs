use crate::normalize::parse_instant;
use chrono::{DateTime, Utc};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use thiserror::Error;

/// Approved, versioned conversion (currency rate or unit factor). Conversion is never
/// implicit: without an approved entry valid at the evaluation instant the comparison is
/// UNKNOWN_RULE (spec §7, T-13).
///
/// Validity: `validFrom <= t < validTo` (instants: RFC 3339 or `YYYY-MM-DD` = midnight UTC).
/// `asOf` is the instant the rate was fixed; without `validFrom` it is where the validity
/// starts. Among the entries valid at `t` the highest version applies; two valid entries of
/// that version with different rates make the conversion ambiguous (no rate is chosen).
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Conversion {
    pub from: String,
    pub to: String,
    pub rate: String,
    pub version: u32,
    pub status: String,
    #[serde(default, rename = "asOf", skip_serializing_if = "Option::is_none")]
    pub as_of: Option<String>,
    #[serde(default, rename = "validFrom", skip_serializing_if = "Option::is_none")]
    pub valid_from: Option<String>,
    #[serde(default, rename = "validTo", skip_serializing_if = "Option::is_none")]
    pub valid_to: Option<String>,
}

impl Conversion {
    /// Start of validity: `validFrom`, else `asOf`.
    fn start(&self) -> Option<&str> {
        self.valid_from.as_deref().or(self.as_of.as_deref())
    }

    /// Whether the entry may be used at `at`. Without an evaluation instant only entries
    /// with no bound at all qualify. An unparsable bound never makes an entry valid.
    pub fn valid_at(&self, at: Option<DateTime<Utc>>) -> bool {
        let from = self.start().map(parse_instant);
        let to = self.valid_to.as_deref().map(parse_instant);
        if matches!(from, Some(None)) || matches!(to, Some(None)) {
            return false;
        }
        match at {
            None => from.is_none() && to.is_none(),
            Some(t) => from.flatten().is_none_or(|f| f <= t) && to.flatten().is_none_or(|e| t < e),
        }
    }
}

#[derive(Debug, Clone, Error, PartialEq, Eq)]
pub enum UnitError {
    #[error("no approved conversion {from} -> {to}")]
    NoApprovedConversion { from: String, to: String },
    #[error("invalid rate '{0}'")]
    InvalidRate(String),
    #[error("ambiguous conversion {from} -> {to}: several approved rates of version {version} are valid")]
    AmbiguousConversion { from: String, to: String, version: u32 },
}

/// Convert `value` from unit `from` to unit `to` using only approved conversions without a
/// validity window (no evaluation instant is known).
pub fn convert(value: Decimal, from: &str, to: &str, conversions: &[Conversion]) -> Result<Decimal, UnitError> {
    convert_at(value, from, to, conversions, None)
}

/// Convert `value` from `from` to `to` with the approved conversion valid at `at`. The
/// product is exact (decimal multiplication, no rounding).
pub fn convert_at(value: Decimal, from: &str, to: &str, conversions: &[Conversion], at: Option<DateTime<Utc>>) -> Result<Decimal, UnitError> {
    if from == to {
        return Ok(value);
    }
    let valid: Vec<&Conversion> = conversions.iter().filter(|c| c.status == "approved" && c.from == from && c.to == to && c.valid_at(at)).collect();
    let Some(top) = valid.iter().map(|c| c.version).max() else {
        return Err(UnitError::NoApprovedConversion { from: from.into(), to: to.into() });
    };
    let best: Vec<&&Conversion> = valid.iter().filter(|c| c.version == top).collect();
    let mut rate: Option<Decimal> = None;
    for c in best {
        let r = crate::normalize::parse_decimal_exact(&c.rate).ok_or_else(|| UnitError::InvalidRate(c.rate.clone()))?;
        match rate {
            Some(prev) if prev != r => return Err(UnitError::AmbiguousConversion { from: from.into(), to: to.into(), version: top }),
            _ => rate = Some(r),
        }
    }
    let rate = rate.expect("at least one entry");
    value.checked_mul(rate).ok_or_else(|| UnitError::InvalidRate(rate.to_string()))
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;
    use std::str::FromStr;

    fn conv(from: &str, to: &str, rate: &str, version: u32, status: &str) -> Conversion {
        Conversion { from: from.into(), to: to.into(), rate: rate.into(), version, status: status.into(), as_of: None, valid_from: None, valid_to: None }
    }

    fn at(s: &str) -> Option<DateTime<Utc>> {
        parse_instant(s)
    }

    #[test]
    fn no_guessing_without_approved_rate() {
        let draft = conv("USD", "EUR", "0.9", 1, "draft");
        assert!(convert(Decimal::ONE, "USD", "EUR", &[draft]).is_err());
    }

    /// A rate with more digits than the decimal precision is invalid, never rounded.
    #[test]
    fn rate_past_precision_is_invalid_not_rounded() {
        let c = conv("USD", "EUR", "0.12345678901234567890123456789", 1, "approved");
        assert_eq!(convert(Decimal::from(10), "USD", "EUR", &[c]), Err(UnitError::InvalidRate("0.12345678901234567890123456789".into())));
        // Overflow of the product is an error too.
        let big = conv("USD", "EUR", "79228162514264337593543950335", 1, "approved");
        assert!(convert(Decimal::from(2), "USD", "EUR", &[big]).is_err());
    }

    #[test]
    fn latest_approved_version_wins() {
        let c1 = conv("box", "pcs", "10", 1, "approved");
        let c2 = Conversion { rate: "12".into(), version: 2, ..c1.clone() };
        assert_eq!(convert(Decimal::from(2), "box", "pcs", &[c1, c2]).unwrap(), Decimal::from(24));
    }

    /// SF-T-13: the rate valid at the evaluation instant applies; outside every window there
    /// is no rate (never the latest one by default).
    #[test]
    fn rate_valid_at_evaluation_instant_applies() {
        let h1 = Conversion { valid_from: Some("2026-01-01".into()), valid_to: Some("2026-07-01".into()), ..conv("USD", "EUR", "0.90", 1, "approved") };
        let h2 = Conversion { valid_from: Some("2026-07-01".into()), ..conv("USD", "EUR", "0.80", 2, "approved") };
        let rates = [h1, h2];
        let hundred = Decimal::from(100);
        assert_eq!(convert_at(hundred, "USD", "EUR", &rates, at("2026-03-01T00:00:00Z")).unwrap(), Decimal::from(90));
        assert_eq!(convert_at(hundred, "USD", "EUR", &rates, at("2026-08-01T00:00:00Z")).unwrap(), Decimal::from(80));
        // Boundary: validTo is exclusive.
        assert_eq!(convert_at(hundred, "USD", "EUR", &rates, at("2026-07-01T00:00:00Z")).unwrap(), Decimal::from(80));
        assert!(matches!(convert_at(hundred, "USD", "EUR", &rates, at("2025-12-31T23:59:59Z")), Err(UnitError::NoApprovedConversion { .. })));
        // Without an instant, a bounded rate is never used.
        assert!(convert(hundred, "USD", "EUR", &rates).is_err());
        // asOf starts the validity when validFrom is absent.
        let fixed = Conversion { as_of: Some("2026-02-01".into()), ..conv("USD", "EUR", "0.95", 1, "approved") };
        assert!(convert_at(hundred, "USD", "EUR", std::slice::from_ref(&fixed), at("2026-01-15T00:00:00Z")).is_err());
        assert_eq!(convert_at(hundred, "USD", "EUR", &[fixed], at("2026-02-15T00:00:00Z")).unwrap(), Decimal::from(95));
        // An unparsable bound never makes a rate valid.
        let bad = Conversion { valid_to: Some("soon".into()), ..conv("USD", "EUR", "0.9", 1, "approved") };
        assert!(convert_at(hundred, "USD", "EUR", &[bad], at("2026-01-01T00:00:00Z")).is_err());
    }

    #[test]
    fn two_valid_rates_of_one_version_are_ambiguous() {
        let a = conv("USD", "EUR", "0.90", 3, "approved");
        let b = conv("USD", "EUR", "0.91", 3, "approved");
        assert!(matches!(convert_at(Decimal::ONE, "USD", "EUR", &[a.clone(), b], at("2026-01-01")), Err(UnitError::AmbiguousConversion { version: 3, .. })));
        // The same rate twice is not ambiguous.
        assert_eq!(convert_at(Decimal::ONE, "USD", "EUR", &[a.clone(), a], at("2026-01-01")).unwrap(), Decimal::from_str("0.90").unwrap());
    }

    proptest! {
        /// SF-NFR-19 (units): without an approved entry valid at the instant there is never a
        /// conversion, whatever drafts, revoked or expired entries exist.
        #[test]
        fn no_conversion_without_approved_valid_rate(status_idx in 0usize..3, expired in proptest::bool::ANY, cents in 1i64..1_000_000) {
            let status = ["draft", "revoked", "approved"][status_idx];
            let mut c = conv("USD", "EUR", "0.9", 1, status);
            if expired {
                c.valid_to = Some("2026-01-01".into());
            }
            let r = convert_at(Decimal::new(cents, 2), "USD", "EUR", &[c], at("2026-06-01T00:00:00Z"));
            prop_assert_eq!(r.is_ok(), status == "approved" && !expired);
        }

        /// The conversion is exact decimal multiplication: no float, no rounding; the
        /// identity conversion returns the value unchanged.
        #[test]
        fn conversion_is_exact(units in -1_000_000_000i64..1_000_000_000, scale in 0u32..6, rate_milli in 1u32..100_000) {
            let v = Decimal::new(units, scale);
            let rate = Decimal::new(rate_milli as i64, 3);
            let c = conv("A", "B", &rate.to_string(), 1, "approved");
            prop_assert_eq!(convert_at(v, "A", "B", &[c], at("2026-01-01")).unwrap(), v * rate);
            prop_assert_eq!(convert_at(v, "A", "A", &[], None).unwrap(), v);
        }
    }
}
