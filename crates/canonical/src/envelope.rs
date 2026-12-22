use crate::digest::{sha256_ref, tokenize_key};
use crate::normalize::{FieldSpec, FieldType, NormError, NormalizePolicy, normalize_record, parse_timestamp, undeclared_columns};
use crate::value::Value;
use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "UPPERCASE")]
pub enum Op {
    Create,
    Update,
    Delete,
    Snapshot,
    Tombstone,
    Observe,
}

impl Op {
    /// Accepts canonical names and Debezium short codes (c/u/d/r).
    pub fn parse(s: &str) -> Option<Op> {
        Some(match s {
            "c" | "CREATE" | "create" | "insert" | "INSERT" => Op::Create,
            "u" | "UPDATE" | "update" => Op::Update,
            "d" | "DELETE" | "delete" => Op::Delete,
            "r" | "SNAPSHOT" | "snapshot" | "read" => Op::Snapshot,
            "TOMBSTONE" | "tombstone" => Op::Tombstone,
            "OBSERVE" | "observe" => Op::Observe,
            _ => return None,
        })
    }
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "lowercase")]
pub enum Classification {
    #[default]
    Synthetic,
    Sanitized,
    Restricted,
    Public,
}

/// Raw record handed over by a Go connector (strings only; typing happens here).
#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct RawRecord {
    pub source: String,
    #[serde(default)]
    pub partition: String,
    #[serde(default)]
    pub offset: Option<String>,
    #[serde(default)]
    pub event_id: Option<String>,
    #[serde(default)]
    pub op: Option<String>,
    pub entity_type: String,
    pub schema_version: String,
    pub fields: BTreeMap<String, Option<String>>,
    pub observed_time: String,
    #[serde(default)]
    pub event_time: Option<String>,
    #[serde(default)]
    pub causation_ref: Option<String>,
    #[serde(default)]
    pub correlation_ref: Option<String>,
    #[serde(default)]
    pub trace_ref: Option<String>,
    #[serde(default)]
    pub span_ref: Option<String>,
    #[serde(default)]
    pub parent_span_ref: Option<String>,
    #[serde(default)]
    pub transaction_ref: Option<String>,
    #[serde(default)]
    pub classification: Classification,
}

/// Immutable canonical event (schemas/event/canonical-event.v1.schema.json).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CanonicalEvent {
    pub event_id: String,
    pub source: String,
    pub partition: String,
    pub offset: Option<String>,
    pub transaction_ref: Option<String>,
    pub op: Op,
    pub entity_type: String,
    pub source_key_ref: String,
    /// Normalized source key values joined by U+001F (trusted boundary only, never exported raw).
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub source_key: Option<String>,
    pub logical_entity_id: Option<String>,
    pub schema_version: String,
    pub event_time: Option<String>,
    pub observed_time: String,
    #[serde(default)]
    pub clock_uncertainty_ms: u64,
    pub causation_ref: Option<String>,
    pub correlation_ref: Option<String>,
    pub trace_ref: Option<String>,
    pub span_ref: Option<String>,
    pub parent_span_ref: Option<String>,
    pub before_ref: Option<String>,
    pub after_ref: Option<String>,
    pub fields: BTreeMap<String, Value>,
    pub classification: Classification,
    pub digest: String,
}

/// Per-source record schema used for normalization.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RecordSchema {
    pub entity_type: String,
    pub key: Vec<String>,
    pub fields: BTreeMap<String, FieldSpec>,
    /// Schema versions approved for this source; anything else is quarantined (T-10).
    pub known_schema_versions: Vec<String>,
    #[serde(default)]
    pub policy: NormalizePolicy,
    #[serde(default)]
    pub clock_uncertainty_ms: u64,
}

#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct Quarantine {
    pub reason: String,
    pub field: Option<String>,
    pub detail: Option<NormError>,
    pub raw_digest: String,
    /// Identity of the quarantined record when its key fields normalise: an event carrying
    /// the key fields only (see [`CanonicalEvent::identity_of`]). Reconciliation uses it to
    /// mark that entity's state in the source as unknown.
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub identity: Option<Box<CanonicalEvent>>,
}

pub const KEY_SEP: char = '\u{1f}';

/// Source key text of one key field. A numerically typed key column whose source text is
/// exactly the number's display keeps the established spelling (the value's display, with its
/// declared unit), so ledgers ingested before keep the same source keys, content digests and
/// crosswalk external ids. Any other spelling ('007', '+7', '7.0' at scale 2) keeps the
/// source's trimmed text: the decimal display would merge distinct rows ('007' and '7') into
/// one record without a collision.
fn key_text(k: &str, v: &Value, raw: &RawRecord, schema: &RecordSchema) -> String {
    let numeric = schema.fields.get(k).filter(|f| matches!(f.ty, FieldType::Integer | FieldType::Decimal));
    let text = numeric.and_then(|f| raw.fields.get(f.source.as_deref().unwrap_or(k))).and_then(|o| o.as_deref()).map(str::trim);
    match (text, v) {
        (Some(t), Value::Dec { v: d, .. }) if t != d.to_string() => t.to_string(),
        _ => v.to_string(),
    }
}

impl CanonicalEvent {
    pub fn from_raw(raw: &RawRecord, schema: &RecordSchema, salt: &[u8]) -> Result<CanonicalEvent, Quarantine> {
        let raw_digest = sha256_ref(raw);
        let q = |reason: &str, field: Option<String>, detail: Option<NormError>| Quarantine { reason: reason.into(), field, detail, raw_digest: raw_digest.clone(), identity: None };
        if !schema.known_schema_versions.iter().any(|v| v == &raw.schema_version) {
            return Err(q("unknown_schema_version", None, None));
        }
        if raw.entity_type != schema.entity_type {
            return Err(q("entity_type_mismatch", None, None));
        }
        if let Some(col) = undeclared_columns(&raw.fields, &schema.fields).into_iter().next() {
            return Err(q("undeclared_field", Some(col), None));
        }
        let fields = normalize_record(&raw.fields, &schema.fields, &schema.policy).map_err(|(f, e)| q("invalid_value", Some(f), Some(e)))?;
        let mut key_parts = Vec::with_capacity(schema.key.len());
        for k in &schema.key {
            match fields.get(k) {
                Some(v) if !v.is_missing() => key_parts.push(key_text(k, v, raw, schema)),
                _ => return Err(q("missing_key", Some(k.clone()), None)),
            }
        }
        let source_key = key_parts.join(&KEY_SEP.to_string());
        let op = match &raw.op {
            None => Op::Observe,
            Some(s) => Op::parse(s).ok_or_else(|| q("unknown_op", Some("op".into()), None))?,
        };
        let observed = parse_timestamp(&raw.observed_time, &schema.policy).map_err(|e| q("invalid_observed_time", Some("observed_time".into()), Some(e)))?;
        let event_time = match &raw.event_time {
            None => None,
            Some(t) => Some(parse_timestamp(t, &schema.policy).map_err(|e| q("invalid_event_time", Some("event_time".into()), Some(e)))?.to_rfc3339_opts(chrono::SecondsFormat::Millis, true)),
        };
        let event_id = match (&raw.event_id, &raw.offset) {
            (Some(id), _) if !id.is_empty() => id.clone(),
            (_, Some(off)) => format!("{}/{}/{}", raw.source, raw.partition, off),
            _ => return Err(q("missing_event_identity", None, None)),
        };
        let after_ref = Some(sha256_ref(&fields));
        let mut ev = CanonicalEvent {
            event_id,
            source: raw.source.clone(),
            partition: raw.partition.clone(),
            offset: raw.offset.clone(),
            transaction_ref: raw.transaction_ref.clone(),
            op,
            entity_type: raw.entity_type.clone(),
            source_key_ref: tokenize_key(salt, &raw.source, &source_key),
            source_key: Some(source_key),
            logical_entity_id: None,
            schema_version: raw.schema_version.clone(),
            event_time,
            observed_time: observed.to_rfc3339_opts(chrono::SecondsFormat::Millis, true),
            clock_uncertainty_ms: schema.clock_uncertainty_ms,
            causation_ref: raw.causation_ref.clone(),
            correlation_ref: raw.correlation_ref.clone(),
            trace_ref: raw.trace_ref.clone(),
            span_ref: raw.span_ref.clone(),
            parent_span_ref: raw.parent_span_ref.clone(),
            before_ref: None,
            after_ref,
            fields,
            classification: raw.classification,
            digest: String::new(),
        };
        ev.digest = ev.compute_digest();
        Ok(ev)
    }

    /// Identity of a record that cannot be accepted (quarantined): the event of the record's
    /// key fields only, normalised and salted exactly like an accepted event of the source,
    /// so it attaches to the same logical entity. None when the key fields do not normalise
    /// (or the record's schema version or entity type is not the schema's): then the record
    /// identifies no entity and only the source-level gap applies. Undeclared and invalid
    /// non-key fields are left out; an unknown operation or an unparsable event time is
    /// dropped (the observed time places the record); a record without event id or offset is
    /// named by its raw digest.
    pub fn identity_of(raw: &RawRecord, schema: &RecordSchema, salt: &[u8]) -> Option<CanonicalEvent> {
        let fields: BTreeMap<String, FieldSpec> = schema.key.iter().map(|k| schema.fields.get(k).map(|f| (k.clone(), f.clone()))).collect::<Option<_>>()?;
        let columns: Vec<&str> = fields.iter().map(|(k, f)| f.source.as_deref().unwrap_or(k)).collect();
        let mut r = raw.clone();
        r.fields.retain(|c, _| columns.contains(&c.as_str()));
        r.op = r.op.filter(|o| Op::parse(o).is_some());
        if r.event_time.as_deref().is_some_and(|t| parse_timestamp(t, &schema.policy).is_err()) {
            r.event_time = None;
        }
        if r.event_id.as_deref().is_none_or(str::is_empty) && r.offset.is_none() {
            r.event_id = Some(format!("quarantined:{}", sha256_ref(raw)));
        }
        let s = RecordSchema { fields, ..schema.clone() };
        CanonicalEvent::from_raw(&r, &s, salt).ok()
    }

    /// Digest over all content except the digest itself and the raw source key.
    pub fn compute_digest(&self) -> String {
        let mut c = self.clone();
        c.digest = String::new();
        c.source_key = None;
        sha256_ref(&c)
    }

    /// Content digest used for duplicate detection: excludes delivery metadata
    /// (offset, observed time) so a redelivered identical event compares equal.
    pub fn content_digest(&self) -> String {
        sha256_ref(&(&self.event_id, &self.source, &self.op, &self.entity_type, &self.source_key_ref, &self.fields, &self.event_time))
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::normalize::FieldType;

    pub fn schema() -> RecordSchema {
        let f = |ty| FieldSpec { ty, unit: None, scale: None, source: None, null_tokens: vec![], items: None };
        RecordSchema {
            entity_type: "reservation".into(),
            key: vec!["order_id".into(), "sku".into()],
            fields: [("order_id".into(), f(FieldType::Id)), ("sku".into(), f(FieldType::Id)), ("qty".into(), f(FieldType::Integer))].into(),
            known_schema_versions: vec!["reservation-v1".into()],
            policy: NormalizePolicy::default(),
            clock_uncertainty_ms: 1000,
        }
    }

    fn raw() -> RawRecord {
        RawRecord {
            source: "warehouse".into(),
            partition: "p0".into(),
            offset: Some("1204".into()),
            event_id: Some("synthetic-E7".into()),
            op: Some("u".into()),
            entity_type: "reservation".into(),
            schema_version: "reservation-v1".into(),
            fields: [("order_id".into(), Some("010482".into())), ("sku".into(), Some("SKU-1".into())), ("qty".into(), Some("8".into()))].into(),
            observed_time: "2026-12-20T00:00:03Z".into(),
            event_time: Some("2026-12-20T00:00:01Z".into()),
            ..Default::default()
        }
    }

    #[test]
    fn normalizes_and_digests_deterministically() {
        let a = CanonicalEvent::from_raw(&raw(), &schema(), b"s").unwrap();
        let b = CanonicalEvent::from_raw(&raw(), &schema(), b"s").unwrap();
        assert_eq!(a.digest, b.digest);
        assert_eq!(a.op, Op::Update);
        assert_eq!(a.fields["order_id"], Value::id("010482"));
        assert_eq!(a.digest, a.compute_digest());
    }

    #[test]
    fn unknown_schema_version_is_quarantined() {
        let mut r = raw();
        r.schema_version = "reservation-v2".into();
        assert_eq!(CanonicalEvent::from_raw(&r, &schema(), b"s").unwrap_err().reason, "unknown_schema_version");
    }

    #[test]
    fn undeclared_field_is_quarantined() {
        let mut r = raw();
        r.fields.insert("discount".into(), Some("1".into()));
        assert_eq!(CanonicalEvent::from_raw(&r, &schema(), b"s").unwrap_err().reason, "undeclared_field");
    }

    #[test]
    fn redelivery_has_same_content_digest_but_distinct_delivery() {
        let a = CanonicalEvent::from_raw(&raw(), &schema(), b"s").unwrap();
        let mut r = raw();
        r.offset = Some("1300".into());
        r.observed_time = "2026-12-20T00:10:00Z".into();
        let b = CanonicalEvent::from_raw(&r, &schema(), b"s").unwrap();
        assert_eq!(a.content_digest(), b.content_digest());
        assert_ne!(a.digest, b.digest);
    }

    /// A numerically typed key column keeps a non-canonical source spelling in the
    /// source key (no leading-zero merge of distinct rows). A canonical spelling keeps
    /// the value display with its unit as the source key.
    #[test]
    fn numeric_key_keeps_source_text() {
        let mut sc = schema();
        sc.key = vec!["order_id".into()];
        sc.fields.insert("order_id".into(), FieldSpec { ty: FieldType::Integer, unit: Some("pcs".into()), scale: None, source: None, null_tokens: vec![], items: None });
        let key_of = |v: &str| {
            let mut r = raw();
            r.fields.insert("order_id".into(), Some(v.into()));
            CanonicalEvent::from_raw(&r, &sc, b"s").unwrap()
        };
        let (a, b) = (key_of("007"), key_of(" 7 "));
        assert_eq!(a.source_key.as_deref(), Some("007"));
        assert_eq!(b.source_key.as_deref(), Some("7 pcs"), "a canonical spelling keeps the value display with its unit");
        assert_ne!(a.source_key_ref, b.source_key_ref);
        assert_eq!(key_of("+7").source_key.as_deref(), Some("+7"));
        assert_eq!(key_of("10482").source_key.as_deref(), Some("10482 pcs"));
    }
}
