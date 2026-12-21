use base64::Engine;
use base64::engine::general_purpose::STANDARD as B64;
use ed25519_dalek::{Signature, Signer, SigningKey, Verifier, VerifyingKey};
use serde::{Deserialize, Serialize};
use sf_canonical::canonical_json;
use sha2::{Digest, Sha256};
use std::collections::BTreeMap;
use std::io::{Cursor, Read, Write};
use thiserror::Error;

use crate::table::{jsonl_to_parquet, parquet_path, parquet_to_jsonl};

#[derive(Debug, Error, PartialEq, Eq)]
pub enum BundleError {
    #[error("restricted evidence '{0}' is not exportable")]
    Restricted(String),
    #[error("secret-like content detected in '{0}'; export denied")]
    SecretDetected(String),
    #[error("unsafe path '{0}'")]
    UnsafePath(String),
    #[error("limit exceeded: {0}")]
    Limit(String),
    #[error("integrity failure: {0}")]
    Integrity(String),
    #[error("signature invalid")]
    BadSignature,
    #[error("untrusted signing key")]
    UntrustedKey,
    #[error("format: {0}")]
    Format(String),
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct ManifestFile {
    pub path: String,
    pub sha256: String,
    pub bytes: u64,
    pub classification: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct SignatureBlock {
    pub alg: String,
    pub public_key: String,
    pub value: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct Manifest {
    pub bundle_version: String,
    pub case_id: String,
    pub created_at: String,
    pub scope: serde_json::Value,
    #[serde(default)]
    pub source_completeness: serde_json::Value,
    #[serde(default)]
    pub versions: serde_json::Value,
    pub files: Vec<ManifestFile>,
    pub inputs_digest: String,
    #[serde(default)]
    pub replay: serde_json::Value,
    pub policy: serde_json::Value,
    pub signature: Option<SignatureBlock>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct BundleFile {
    pub path: String,
    /// UTF-8 content (bundles carry JSON/JSONL/Markdown only).
    pub content: String,
    pub classification: String,
}

#[derive(Debug, Clone, Copy, Serialize, Deserialize)]
pub struct BundleLimits {
    pub max_entries: usize,
    pub max_total_bytes: u64,
    pub max_file_bytes: u64,
    pub max_ratio: u64,
}

impl Default for BundleLimits {
    fn default() -> Self {
        BundleLimits { max_entries: 10_000, max_total_bytes: 512 * 1024 * 1024, max_file_bytes: 128 * 1024 * 1024, max_ratio: 200 }
    }
}

const SECRET_MARKERS: &[&str] = &["-----BEGIN", "PRIVATE KEY", "AKIA", "xoxb-", "ghp_", "sk-live", "sk-ant-", "password=", "passwd=", "secret=", "Authorization: Bearer", "SF_CANARY_SECRET"];

fn safe_path(p: &str) -> bool {
    !p.is_empty()
        && p.len() < 512
        && !p.starts_with('/')
        && !p.contains('\\')
        && !p.contains(':')
        && !p.split('/').any(|s| s.is_empty() || s == "." || s == "..")
        && p.bytes().all(|b| b.is_ascii_alphanumeric() || b"._-/".contains(&b))
}

pub fn generate_keypair() -> (String, String) {
    use rand_core::RngCore;
    let mut seed = [0u8; 32];
    rand_core::OsRng.fill_bytes(&mut seed);
    let sk = SigningKey::from_bytes(&seed);
    (B64.encode(sk.to_bytes()), B64.encode(sk.verifying_key().to_bytes()))
}

fn sign_manifest(m: &mut Manifest, secret_b64: &str) -> Result<(), BundleError> {
    let raw = B64.decode(secret_b64).map_err(|_| BundleError::Format("bad signing key".into()))?;
    let arr: [u8; 32] = raw.try_into().map_err(|_| BundleError::Format("bad signing key length".into()))?;
    let sk = SigningKey::from_bytes(&arr);
    m.signature = None;
    let sig = sk.sign(canonical_json(m).as_bytes());
    m.signature = Some(SignatureBlock { alg: "ed25519".into(), public_key: B64.encode(sk.verifying_key().to_bytes()), value: B64.encode(sig.to_bytes()) });
    Ok(())
}

/// Build a signed bundle zip. Restricted files and secret-like content are refused.
pub fn create_bundle(manifest: Manifest, files: &[BundleFile], signing_key_b64: &str) -> Result<Vec<u8>, BundleError> {
    create_bundle_with_tables(manifest, files, &[], signing_key_b64)
}

/// Build a signed bundle zip and add a Parquet copy (`<stem>.parquet`, same classification)
/// of each JSONL member named in `tables`. Every member, Parquet included, is listed in the
/// signed manifest by SHA-256.
pub fn create_bundle_with_tables(mut manifest: Manifest, files: &[BundleFile], tables: &[String], signing_key_b64: &str) -> Result<Vec<u8>, BundleError> {
    let mut entries = Vec::new();
    let mut members: Vec<(String, Vec<u8>)> = Vec::new();
    for f in files {
        if !safe_path(&f.path) || f.path == "manifest.json" || f.path.ends_with(".parquet") {
            return Err(BundleError::UnsafePath(f.path.clone()));
        }
        if !matches!(f.classification.as_str(), "synthetic" | "sanitized" | "public") {
            return Err(BundleError::Restricted(f.path.clone()));
        }
        if SECRET_MARKERS.iter().any(|m| f.content.contains(m)) {
            return Err(BundleError::SecretDetected(f.path.clone()));
        }
        entries.push(ManifestFile { path: f.path.clone(), sha256: hex::encode(Sha256::digest(f.content.as_bytes())), bytes: f.content.len() as u64, classification: f.classification.clone() });
        members.push((f.path.clone(), f.content.as_bytes().to_vec()));
    }
    for t in tables {
        let src = files.iter().find(|f| &f.path == t).ok_or_else(|| BundleError::Format(format!("table {t} is not a bundle member")))?;
        let path = parquet_path(t).ok_or_else(|| BundleError::Format(format!("table {t} is not a .jsonl member")))?;
        if members.iter().any(|(p, _)| *p == path) {
            return Err(BundleError::Format(format!("duplicate table {path}")));
        }
        let pq = jsonl_to_parquet(t, &src.content)?;
        entries.push(ManifestFile { path: path.clone(), sha256: hex::encode(Sha256::digest(&pq)), bytes: pq.len() as u64, classification: src.classification.clone() });
        members.push((path, pq));
    }
    entries.sort_by(|a, b| a.path.cmp(&b.path));
    manifest.files = entries;
    manifest.bundle_version = "1".into();
    sign_manifest(&mut manifest, signing_key_b64)?;
    let mut buf = Cursor::new(Vec::new());
    {
        let mut zw = zip::ZipWriter::new(&mut buf);
        let opts = zip::write::SimpleFileOptions::default().compression_method(zip::CompressionMethod::Deflated).unix_permissions(0o644);
        zw.start_file("manifest.json", opts).map_err(|e| BundleError::Format(e.to_string()))?;
        zw.write_all(serde_json::to_string_pretty(&manifest).unwrap().as_bytes()).map_err(|e| BundleError::Format(e.to_string()))?;
        members.sort_by(|a, b| a.0.cmp(&b.0));
        for (path, content) in &members {
            zw.start_file(path.as_str(), opts).map_err(|e| BundleError::Format(e.to_string()))?;
            zw.write_all(content).map_err(|e| BundleError::Format(e.to_string()))?;
        }
        zw.finish().map_err(|e| BundleError::Format(e.to_string()))?;
    }
    Ok(buf.into_inner())
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct VerifiedBundle {
    pub manifest: Manifest,
    /// Text members by path (Parquet members are in `tables`).
    pub files: BTreeMap<String, String>,
    pub signer: String,
    /// Parquet members read back, by path.
    #[serde(default)]
    pub tables: BTreeMap<String, TableReadback>,
}

/// A Parquet member read back as JSONL.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct TableReadback {
    /// The JSONL member this table copies (`events.parquet` → `events.jsonl`).
    pub table: String,
    pub rows: usize,
    /// The rows as JSONL, exactly as the `record` column holds them.
    pub jsonl: String,
    /// SHA-256 of `jsonl`.
    pub sha256: String,
    /// `sha256` equals the manifest digest of the JSONL member.
    pub digest_match: bool,
}

/// Validate a bundle: bounded extraction, safe paths, no symlinks, hashes and signature.
pub fn verify_bundle(bytes: &[u8], trusted_keys: &[String], limits: BundleLimits) -> Result<VerifiedBundle, BundleError> {
    let mut za = zip::ZipArchive::new(Cursor::new(bytes)).map_err(|e| BundleError::Format(e.to_string()))?;
    if za.len() > limits.max_entries {
        return Err(BundleError::Limit(format!("{} entries", za.len())));
    }
    let mut total = 0u64;
    let mut contents: BTreeMap<String, Vec<u8>> = BTreeMap::new();
    for i in 0..za.len() {
        let mut f = za.by_index(i).map_err(|e| BundleError::Format(e.to_string()))?;
        let name = f.name().map_err(|e| BundleError::Format(e.to_string()))?.to_string();
        if !safe_path(&name) {
            return Err(BundleError::UnsafePath(name));
        }
        if f.is_dir() || f.is_symlink() || f.unix_mode().is_some_and(|m| m & 0o170000 == 0o120000) {
            return Err(BundleError::UnsafePath(format!("{name} (not a regular file)")));
        }
        let declared = f.size();
        if declared > limits.max_file_bytes || f.compressed_size() > 0 && declared / f.compressed_size().max(1) > limits.max_ratio {
            return Err(BundleError::Limit(format!("{name}: size {declared} / ratio")));
        }
        let mut s = Vec::new();
        (&mut f).take(limits.max_file_bytes + 1).read_to_end(&mut s).map_err(|e| BundleError::Format(e.to_string()))?;
        if !name.ends_with(".parquet") && std::str::from_utf8(&s).is_err() {
            return Err(BundleError::Format(format!("{name} is not UTF-8")));
        }
        total += s.len() as u64;
        if s.len() as u64 > limits.max_file_bytes || total > limits.max_total_bytes {
            return Err(BundleError::Limit("total uncompressed size".into()));
        }
        if contents.insert(name.clone(), s).is_some() {
            return Err(BundleError::Format(format!("duplicate entry {name}")));
        }
    }
    let manifest: Manifest = serde_json::from_slice(contents.get("manifest.json").ok_or(BundleError::Format("manifest.json missing".into()))?).map_err(|e| BundleError::Format(e.to_string()))?;
    let sig = manifest.signature.clone().ok_or(BundleError::BadSignature)?;
    if sig.alg != "ed25519" {
        return Err(BundleError::BadSignature);
    }
    if !trusted_keys.is_empty() && !trusted_keys.contains(&sig.public_key) {
        return Err(BundleError::UntrustedKey);
    }
    let pk_raw: [u8; 32] = B64.decode(&sig.public_key).ok().and_then(|v| v.try_into().ok()).ok_or(BundleError::BadSignature)?;
    let sig_raw: [u8; 64] = B64.decode(&sig.value).ok().and_then(|v| v.try_into().ok()).ok_or(BundleError::BadSignature)?;
    let vk = VerifyingKey::from_bytes(&pk_raw).map_err(|_| BundleError::BadSignature)?;
    let mut unsigned = manifest.clone();
    unsigned.signature = None;
    vk.verify(canonical_json(&unsigned).as_bytes(), &Signature::from_bytes(&sig_raw)).map_err(|_| BundleError::BadSignature)?;
    let mut files = BTreeMap::new();
    let mut parquet = BTreeMap::new();
    for mf in &manifest.files {
        let c = contents.get(&mf.path).ok_or_else(|| BundleError::Integrity(format!("{} listed but missing", mf.path)))?;
        if hex::encode(Sha256::digest(c)) != mf.sha256 {
            return Err(BundleError::Integrity(format!("{} hash mismatch", mf.path)));
        }
        if mf.path.ends_with(".parquet") {
            parquet.insert(mf.path.clone(), c.clone());
        } else {
            files.insert(mf.path.clone(), String::from_utf8(c.clone()).map_err(|_| BundleError::Format(format!("{} is not UTF-8", mf.path)))?);
        }
    }
    if let Some(extra) = contents.keys().find(|k| *k != "manifest.json" && !files.contains_key(*k) && !parquet.contains_key(*k)) {
        return Err(BundleError::Integrity(format!("{extra} not listed in manifest")));
    }
    let mut tables = BTreeMap::new();
    for (path, bytes) in parquet {
        let table = format!("{}.jsonl", path.trim_end_matches(".parquet"));
        let (jsonl, rows) = parquet_to_jsonl(&bytes)?;
        let sha256 = hex::encode(Sha256::digest(jsonl.as_bytes()));
        let digest_match = manifest.files.iter().any(|m| m.path == table && m.sha256 == sha256);
        tables.insert(path, TableReadback { table, rows, jsonl, sha256, digest_match });
    }
    Ok(VerifiedBundle { manifest, files, signer: sig.public_key, tables })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn manifest() -> Manifest {
        Manifest {
            bundle_version: "1".into(),
            case_id: "case-1".into(),
            created_at: "2026-12-20T00:00:00Z".into(),
            scope: serde_json::json!({"project": "demo"}),
            source_completeness: serde_json::json!({}),
            versions: serde_json::json!({}),
            files: vec![],
            inputs_digest: "sha256:x".into(),
            replay: serde_json::json!({"mode": "full"}),
            policy: serde_json::json!({"raw": "excluded"}),
            signature: None,
        }
    }

    fn file(p: &str, c: &str) -> BundleFile {
        BundleFile { path: p.into(), content: c.into(), classification: "synthetic".into() }
    }

    #[test]
    fn roundtrip_and_tamper() {
        let (sk, pk) = generate_keypair();
        let z = create_bundle(manifest(), &[file("findings.json", "[]"), file("events/erp.jsonl", "{}")], &sk).unwrap();
        let v = verify_bundle(&z, std::slice::from_ref(&pk), BundleLimits::default()).unwrap();
        assert_eq!(v.files.len(), 2);
        assert!(matches!(verify_bundle(&z, &["other".into()], BundleLimits::default()), Err(BundleError::UntrustedKey)));
        // Tamper: rebuild zip with modified content but same manifest.
        let mut za = zip::ZipArchive::new(Cursor::new(z.clone())).unwrap();
        let mut man = String::new();
        za.by_name("manifest.json").unwrap().read_to_string(&mut man).unwrap();
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut buf);
            let o = zip::write::SimpleFileOptions::default();
            zw.start_file("manifest.json", o).unwrap();
            zw.write_all(man.as_bytes()).unwrap();
            zw.start_file("findings.json", o).unwrap();
            zw.write_all(b"[1]").unwrap();
            zw.start_file("events/erp.jsonl", o).unwrap();
            zw.write_all(b"{}").unwrap();
            zw.finish().unwrap();
        }
        assert!(matches!(verify_bundle(&buf.into_inner(), &[], BundleLimits::default()), Err(BundleError::Integrity(_))));
        // Manifest edit breaks signature.
        let edited = man.replace("case-1", "case-2");
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut buf);
            let o = zip::write::SimpleFileOptions::default();
            zw.start_file("manifest.json", o).unwrap();
            zw.write_all(edited.as_bytes()).unwrap();
            zw.finish().unwrap();
        }
        assert_eq!(verify_bundle(&buf.into_inner(), &[], BundleLimits::default()).unwrap_err(), BundleError::BadSignature);
    }

    #[test]
    fn parquet_tables_round_trip_with_identical_digests() {
        let (sk, pk) = generate_keypair();
        let events = "{\"event_id\":\"e1\",\"source\":\"erp\"}\n{\"event_id\":\"e2\",\"source\":\"wms\"}\n";
        let z = create_bundle_with_tables(manifest(), &[file("events.jsonl", events), file("views.jsonl", "")], &["events.jsonl".into(), "views.jsonl".into()], &sk).unwrap();
        let v = verify_bundle(&z, std::slice::from_ref(&pk), BundleLimits::default()).unwrap();
        assert!(v.manifest.files.iter().any(|f| f.path == "events.parquet" && f.classification == "synthetic"));
        let t = &v.tables["events.parquet"];
        assert_eq!((t.table.as_str(), t.rows, t.jsonl.as_str()), ("events.jsonl", 2, events));
        assert!(t.digest_match && v.tables["views.parquet"].digest_match);
        assert!(!v.files.contains_key("events.parquet"));
        // A table must be a listed JSONL member; callers cannot inject their own Parquet.
        assert!(create_bundle_with_tables(manifest(), &[file("events.jsonl", events)], &["views.jsonl".into()], &sk).is_err());
        assert!(matches!(create_bundle(manifest(), &[file("x.parquet", "PAR1")], &sk), Err(BundleError::UnsafePath(_))));
        // Tampering with the Parquet member is caught by its manifest digest.
        let mut za = zip::ZipArchive::new(Cursor::new(z.clone())).unwrap();
        let mut ents: Vec<(String, Vec<u8>)> = (0..za.len())
            .map(|i| {
                let mut f = za.by_index(i).unwrap();
                let mut b = Vec::new();
                f.read_to_end(&mut b).unwrap();
                (f.name().unwrap().to_string(), b)
            })
            .collect();
        let pq = jsonl_to_parquet("events.jsonl", "{\"event_id\":\"e9\"}\n").unwrap();
        ents.iter_mut().find(|(n, _)| n == "events.parquet").unwrap().1 = pq;
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut buf);
            for (n, b) in &ents {
                zw.start_file(n.as_str(), zip::write::SimpleFileOptions::default()).unwrap();
                zw.write_all(b).unwrap();
            }
            zw.finish().unwrap();
        }
        assert!(matches!(verify_bundle(&buf.into_inner(), &[], BundleLimits::default()), Err(BundleError::Integrity(_))));
    }

    #[test]
    fn export_policy() {
        let (sk, _) = generate_keypair();
        let restricted = BundleFile { classification: "restricted".into(), ..file("raw.json", "{}") };
        assert!(matches!(create_bundle(manifest(), &[restricted], &sk), Err(BundleError::Restricted(_))));
        assert!(matches!(create_bundle(manifest(), &[file("cfg.txt", "password=hunter2")], &sk), Err(BundleError::SecretDetected(_))));
        assert!(matches!(create_bundle(manifest(), &[file("../x", "{}")], &sk), Err(BundleError::UnsafePath(_))));
    }

    #[test]
    fn rejects_traversal_and_bombs() {
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut buf);
            zw.start_file("../evil", zip::write::SimpleFileOptions::default()).unwrap();
            zw.write_all(b"x").unwrap();
            zw.finish().unwrap();
        }
        assert!(matches!(verify_bundle(&buf.into_inner(), &[], BundleLimits::default()), Err(BundleError::UnsafePath(_))));
        let mut buf = Cursor::new(Vec::new());
        {
            let mut zw = zip::ZipWriter::new(&mut buf);
            zw.start_file("big.json", zip::write::SimpleFileOptions::default().compression_method(zip::CompressionMethod::Deflated)).unwrap();
            zw.write_all(&vec![b'a'; 4 * 1024 * 1024]).unwrap();
            zw.finish().unwrap();
        }
        let lim = BundleLimits { max_ratio: 100, ..Default::default() };
        assert!(matches!(verify_bundle(&buf.into_inner(), &[], lim), Err(BundleError::Limit(_))));
    }

    mod props {
        use super::*;
        use proptest::prelude::*;

        fn entries_of(z: &[u8]) -> Vec<(String, String)> {
            let mut za = zip::ZipArchive::new(Cursor::new(z.to_vec())).unwrap();
            (0..za.len())
                .map(|i| {
                    let mut f = za.by_index(i).unwrap();
                    let name = f.name().unwrap().to_string();
                    let mut s = String::new();
                    f.read_to_string(&mut s).unwrap();
                    (name, s)
                })
                .collect()
        }

        fn rezip(entries: &[(String, String)]) -> Vec<u8> {
            let mut buf = Cursor::new(Vec::new());
            {
                let mut zw = zip::ZipWriter::new(&mut buf);
                let o = zip::write::SimpleFileOptions::default();
                for (n, c) in entries {
                    zw.start_file(n.as_str(), o).unwrap();
                    zw.write_all(c.as_bytes()).unwrap();
                }
                zw.finish().unwrap();
            }
            buf.into_inner()
        }

        proptest! {
            #![proptest_config(ProptestConfig::with_cases(32))]
            /// SF-NFR-19 / SF-NFR-05: for any set of exportable files the signed manifest does
            /// not depend on the order the files are given in, the bundle round-trips exactly,
            /// and changing any listed file or adding an unlisted one is always detected.
            #[test]
            fn bundle_round_trips_independent_of_order_and_detects_tampering(
                files in proptest::collection::btree_map("f/[a-z]{1,8}(/[a-z]{1,8})?\\.json", "[a-z0-9 ,{}]{0,48}", 1..6),
                pick in any::<proptest::sample::Index>(),
                extra in "[a-z0-9]{1,8}",
            ) {
                let (sk, pk) = generate_keypair();
                let keys = std::slice::from_ref(&pk);
                let list: Vec<BundleFile> = files.iter().map(|(p, c)| file(p, c)).collect();
                let mut rev = list.clone();
                rev.reverse();
                let z = create_bundle(manifest(), &list, &sk).unwrap();
                let a = verify_bundle(&z, keys, BundleLimits::default()).unwrap();
                let b = verify_bundle(&create_bundle(manifest(), &rev, &sk).unwrap(), keys, BundleLimits::default()).unwrap();
                prop_assert_eq!(&a.manifest, &b.manifest);
                prop_assert_eq!(&a.files, &files);
                let mut ents = entries_of(&z);
                prop_assert_eq!(ents[0].0.as_str(), "manifest.json");
                let i = 1 + pick.index(ents.len() - 1);
                ents[i].1.push_str(&extra);
                prop_assert!(matches!(verify_bundle(&rezip(&ents), keys, BundleLimits::default()), Err(BundleError::Integrity(_))));
                let mut ents = entries_of(&z);
                ents.push((format!("zz/{extra}.json"), "{}".into()));
                prop_assert!(matches!(verify_bundle(&rezip(&ents), keys, BundleLimits::default()), Err(BundleError::Integrity(_))));
            }
        }
    }
}
