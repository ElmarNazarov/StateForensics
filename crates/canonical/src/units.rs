use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use std::str::FromStr;
use thiserror::Error;

/// Approved, versioned conversion (currency rate or unit factor). Conversion is never
/// implicit: without an approved entry the comparison is UNKNOWN_RULE (spec §7, T-13).
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Conversion {
    pub from: String,
    pub to: String,
    pub rate: String,
    pub version: u32,
    pub status: String,
    #[serde(default, rename = "asOf")]
    pub as_of: Option<String>,
}

#[derive(Debug, Clone, Error, PartialEq, Eq)]
pub enum UnitError {
    #[error("no approved conversion {from} -> {to}")]
    NoApprovedConversion { from: String, to: String },
    #[error("invalid rate '{0}'")]
    InvalidRate(String),
}

/// Convert `value` from unit `from` to unit `to` using only approved conversions.
pub fn convert(value: Decimal, from: &str, to: &str, conversions: &[Conversion]) -> Result<Decimal, UnitError> {
    if from == to {
        return Ok(value);
    }
    let found = conversions
        .iter()
        .filter(|c| c.status == "approved" && c.from == from && c.to == to)
        .max_by_key(|c| c.version);
    match found {
        Some(c) => {
            let rate = Decimal::from_str(&c.rate).map_err(|_| UnitError::InvalidRate(c.rate.clone()))?;
            Ok(value * rate)
        }
        None => Err(UnitError::NoApprovedConversion { from: from.into(), to: to.into() }),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn no_guessing_without_approved_rate() {
        let draft = Conversion { from: "USD".into(), to: "EUR".into(), rate: "0.9".into(), version: 1, status: "draft".into(), as_of: None };
        assert!(convert(Decimal::ONE, "USD", "EUR", &[draft]).is_err());
    }

    #[test]
    fn latest_approved_version_wins() {
        let c1 = Conversion { from: "box".into(), to: "pcs".into(), rate: "10".into(), version: 1, status: "approved".into(), as_of: None };
        let c2 = Conversion { rate: "12".into(), version: 2, ..c1.clone() };
        assert_eq!(convert(Decimal::from(2), "box", "pcs", &[c1, c2]).unwrap(), Decimal::from(24));
    }
}
