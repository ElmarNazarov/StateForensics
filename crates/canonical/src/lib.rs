//! Canonical contracts (spec §7, §8.2): typed values with exact decimals, explicit
//! null/absent distinction, deterministic digests and the immutable CanonicalEvent.

pub mod digest;
pub mod envelope;
pub mod normalize;
pub mod units;
pub mod value;

pub use digest::{CanonicalHasher, CanonicalSeqHasher, canonical_json, sha256_hex, sha256_ref, tokenize_key};
pub use envelope::{CanonicalEvent, Classification, KEY_SEP, Op, Quarantine, RawRecord, RecordSchema};
pub use normalize::{DstPolicy, FieldSpec, FieldType, NormError, NormalizePolicy, normalize_field, normalize_record, parse_decimal_exact, parse_instant, parse_timestamp};
pub use units::{Conversion, UnitError, convert, convert_at};
pub use value::Value;
