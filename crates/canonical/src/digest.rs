use hmac::{Hmac, Mac};
use serde::Serialize;
use sha2::{Digest, Sha256};

/// Canonical JSON: object keys sorted (serde_json::Value uses a BTreeMap), no whitespace.
/// Decimals are serialized as strings by `Value`, so no float rounding enters a digest.
pub fn canonical_json<T: Serialize>(v: &T) -> String {
    let value = serde_json::to_value(v).expect("serializable");
    serde_json::to_string(&value).expect("json")
}

pub fn sha256_hex(bytes: &[u8]) -> String {
    hex::encode(Sha256::digest(bytes))
}

/// `sha256:<hex>` reference over canonical JSON.
pub fn sha256_ref<T: Serialize>(v: &T) -> String {
    format!("sha256:{}", sha256_hex(canonical_json(v).as_bytes()))
}

/// Deterministic, non-reversible token for a source key (keyed HMAC with a project salt).
/// Raw business keys never leave the trusted ingestion boundary in artifacts.
pub fn tokenize_key(project_salt: &[u8], source: &str, key: &str) -> String {
    let mut mac = Hmac::<Sha256>::new_from_slice(project_salt).expect("any key size");
    mac.update(source.as_bytes());
    mac.update(&[0]);
    mac.update(key.as_bytes());
    format!("tok-{}", &hex::encode(mac.finalize().into_bytes())[..32])
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::BTreeMap;

    #[test]
    fn canonical_json_is_key_order_independent() {
        let mut a = serde_json::Map::new();
        a.insert("b".into(), 1.into());
        a.insert("a".into(), 2.into());
        let mut b = BTreeMap::new();
        b.insert("a", 2);
        b.insert("b", 1);
        assert_eq!(canonical_json(&a), canonical_json(&b));
    }

    #[test]
    fn token_is_stable_and_salted() {
        let t1 = tokenize_key(b"salt", "erp", "10482");
        assert_eq!(t1, tokenize_key(b"salt", "erp", "10482"));
        assert_ne!(t1, tokenize_key(b"other", "erp", "10482"));
        assert_ne!(t1, tokenize_key(b"salt", "wms", "10482"));
        assert!(!t1.contains("10482"));
    }
}
