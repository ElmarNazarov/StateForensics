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

/// Streams canonical JSON into SHA-256, so a digest over a large collection (every record
/// assignment or evaluated outcome of a run) needs no in-memory copy of the whole document
/// (SF-NFR-01). The caller writes the structure (`[`, `,`, `{`, keys) and each element through
/// [`canonical_json`]; the result equals [`sha256_ref`] of the same value when map keys are
/// written in ascending order, as a `BTreeMap<String, _>` iterates them.
pub struct CanonicalHasher(Sha256);

impl Default for CanonicalHasher {
    fn default() -> Self {
        Self::new()
    }
}

impl CanonicalHasher {
    pub fn new() -> Self {
        Self(Sha256::new())
    }

    /// Structural text written as is (`[`, `]`, `{`, `}`, `,`).
    pub fn raw(&mut self, s: &str) {
        self.0.update(s.as_bytes());
    }

    /// One value in canonical JSON.
    pub fn value<T: Serialize + ?Sized>(&mut self, v: &T) {
        self.0.update(canonical_json(&v).as_bytes());
    }

    /// An object key and its colon.
    pub fn key(&mut self, k: &str) {
        self.0.update(serde_json::to_string(k).expect("json").as_bytes());
        self.0.update(b":");
    }

    /// `sha256:<hex>`.
    pub fn finish(self) -> String {
        format!("sha256:{}", hex::encode(self.0.finalize()))
    }
}

/// Digest of a JSON array built element by element: equals [`sha256_ref`] of the `Vec` of
/// the pushed elements.
pub struct CanonicalSeqHasher {
    h: CanonicalHasher,
    empty: bool,
}

impl Default for CanonicalSeqHasher {
    fn default() -> Self {
        Self::new()
    }
}

impl CanonicalSeqHasher {
    pub fn new() -> Self {
        let mut h = CanonicalHasher::new();
        h.raw("[");
        Self { h, empty: true }
    }

    pub fn push<T: Serialize + ?Sized>(&mut self, v: &T) {
        if !self.empty {
            self.h.raw(",");
        }
        self.empty = false;
        self.h.value(v);
    }

    pub fn finish(mut self) -> String {
        self.h.raw("]");
        self.h.finish()
    }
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
    fn streamed_digests_equal_whole_document_digests() {
        #[derive(Serialize)]
        struct Rec {
            zeta: u32,
            alpha: Option<String>,
            tag: &'static str,
        }
        let mut m: BTreeMap<String, Rec> = BTreeMap::new();
        for (i, k) in ["b", "a", "é", "quote\"key", "ctl\u{1f}x", "Z", "10", "9"].iter().enumerate() {
            m.insert(k.to_string(), Rec { zeta: i as u32, alpha: (i % 2 == 0).then(|| format!("v{i}\n")), tag: "t" });
        }
        let tail = vec![("x".to_string(), 1u32, None::<String>), ("y".to_string(), 2, Some("s".into()))];
        let mut h = CanonicalHasher::new();
        h.raw("[{");
        for (i, (k, v)) in m.iter().enumerate() {
            if i > 0 {
                h.raw(",");
            }
            h.key(k);
            h.value(v);
        }
        h.raw("},");
        h.value(&tail);
        h.raw("]");
        assert_eq!(h.finish(), sha256_ref(&(&m, &tail)));
        let empty: BTreeMap<String, Rec> = BTreeMap::new();
        let mut h = CanonicalHasher::new();
        h.raw("[{},");
        h.value(&tail);
        h.raw("]");
        assert_eq!(h.finish(), sha256_ref(&(&empty, &tail)));

        let mut s = CanonicalSeqHasher::new();
        for t in &tail {
            s.push(t);
        }
        assert_eq!(s.finish(), sha256_ref(&tail));
        assert_eq!(CanonicalSeqHasher::new().finish(), sha256_ref(&Vec::<u8>::new()));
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
