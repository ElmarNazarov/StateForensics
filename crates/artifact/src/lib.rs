//! Immutable CAS and Forensic Case Bundles (spec §8.6; SF-FR-31, T-29).

pub mod bundle;
pub mod cas;
pub mod table;

pub use bundle::{BundleError, BundleFile, BundleLimits, Manifest, TableReadback, VerifiedBundle, create_bundle, create_bundle_with_tables, generate_keypair, verify_bundle};
pub use cas::Cas;
pub use table::{jsonl_to_parquet, parquet_to_jsonl};
