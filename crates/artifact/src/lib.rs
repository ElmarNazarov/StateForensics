//! Immutable CAS and Forensic Case Bundles (spec §8.6; SF-FR-31, T-29).

pub mod bundle;
pub mod cas;

pub use bundle::{BundleError, BundleFile, BundleLimits, Manifest, VerifiedBundle, create_bundle, generate_keypair, verify_bundle};
pub use cas::Cas;
