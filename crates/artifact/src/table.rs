//! Columnar copies of bundle tables (`events.jsonl`, `views.jsonl`) as Apache Parquet.
//!
//! Each JSONL line becomes one row. The `record` column holds the line exactly as written,
//! so reading the file back yields the same bytes and the same SHA-256 as the JSONL member;
//! a few top-level fields are also extracted into typed string columns for analysts. The
//! files are written uncompressed (the zip container compresses them).

use crate::bundle::BundleError;
use parquet::basic::Compression;
use parquet::data_type::{ByteArray, ByteArrayType, Int64Type};
use parquet::file::properties::WriterProperties;
use parquet::file::reader::{FileReader, SerializedFileReader};
use parquet::file::writer::SerializedFileWriter;
use parquet::record::Field;
use parquet::schema::parser::parse_message_type;
use std::sync::Arc;

/// Top-level fields extracted into their own columns, by table.
fn columns_for(path: &str) -> &'static [&'static str] {
    match path {
        "events.jsonl" => &["event_id", "source", "partition", "offset", "op", "entity_type", "logical_entity_id", "event_time", "observed_time", "digest"],
        "views.jsonl" => &["logical_id", "entity_type", "identity", "parent"],
        _ => &[],
    }
}

/// The Parquet member written for a JSONL table: `events.jsonl` → `events.parquet`.
pub fn parquet_path(jsonl_path: &str) -> Option<String> {
    jsonl_path.strip_suffix(".jsonl").map(|stem| format!("{stem}.parquet"))
}

fn perr(e: impl std::fmt::Display) -> BundleError {
    BundleError::Format(format!("parquet: {e}"))
}

/// Split canonical JSONL (every line a JSON value terminated by \n, no blank lines).
fn lines(jsonl: &str) -> Result<Vec<&str>, BundleError> {
    if jsonl.is_empty() {
        return Ok(vec![]);
    }
    let body = jsonl.strip_suffix('\n').ok_or_else(|| BundleError::Format("table is not newline-terminated JSONL".into()))?;
    body.split('\n')
        .map(|l| {
            serde_json::from_str::<serde_json::Value>(l).map_err(|e| BundleError::Format(format!("table line is not JSON: {e}")))?;
            Ok(l)
        })
        .collect()
}

/// Encode a JSONL table as Parquet. `path` selects the extracted columns.
pub fn jsonl_to_parquet(path: &str, jsonl: &str) -> Result<Vec<u8>, BundleError> {
    let rows = lines(jsonl)?;
    let cols = columns_for(path);
    let mut schema = String::from("message table { required int64 row; ");
    for c in cols {
        schema.push_str(&format!("optional binary {c} (UTF8); "));
    }
    schema.push_str("required binary record (UTF8); }");
    let schema = Arc::new(parse_message_type(&schema).map_err(perr)?);
    let props = Arc::new(WriterProperties::builder().set_compression(Compression::UNCOMPRESSED).set_created_by("stateforensics bundle".into()).build());
    let mut w = SerializedFileWriter::new(Vec::new(), schema, props).map_err(perr)?;
    let parsed: Vec<serde_json::Value> = rows.iter().map(|l| serde_json::from_str(l).unwrap_or(serde_json::Value::Null)).collect();
    let mut rg = w.next_row_group().map_err(perr)?;
    let mut idx = 0usize;
    while let Some(mut col) = rg.next_column().map_err(perr)? {
        if idx == 0 {
            let vals: Vec<i64> = (0..rows.len() as i64).collect();
            col.typed::<Int64Type>().write_batch(&vals, None, None).map_err(perr)?;
        } else if idx <= cols.len() {
            let name = cols[idx - 1];
            let mut vals = Vec::new();
            let mut defs = Vec::with_capacity(rows.len());
            for v in &parsed {
                match v.get(name) {
                    None | Some(serde_json::Value::Null) => defs.push(0),
                    Some(serde_json::Value::String(s)) => {
                        defs.push(1);
                        vals.push(ByteArray::from(s.as_str()));
                    }
                    Some(other) => {
                        defs.push(1);
                        vals.push(ByteArray::from(other.to_string().as_str()));
                    }
                }
            }
            col.typed::<ByteArrayType>().write_batch(&vals, Some(&defs), None).map_err(perr)?;
        } else {
            let vals: Vec<ByteArray> = rows.iter().map(|l| ByteArray::from(*l)).collect();
            col.typed::<ByteArrayType>().write_batch(&vals, None, None).map_err(perr)?;
        }
        col.close().map_err(perr)?;
        idx += 1;
    }
    rg.close().map_err(perr)?;
    w.into_inner().map_err(perr)
}

/// Read a bundle table back: the `record` column in row order, as JSONL.
pub fn parquet_to_jsonl(bytes: &[u8]) -> Result<(String, usize), BundleError> {
    let reader = SerializedFileReader::new(bytes::Bytes::copy_from_slice(bytes)).map_err(perr)?;
    let mut out: Vec<(i64, String)> = Vec::new();
    for row in reader.get_row_iter(None).map_err(perr)? {
        let row = row.map_err(perr)?;
        let (mut n, mut rec) = (None, None);
        for (name, field) in row.get_column_iter() {
            match (name.as_str(), field) {
                ("row", Field::Long(v)) => n = Some(*v),
                ("record", Field::Str(s)) => rec = Some(s.clone()),
                _ => {}
            }
        }
        match (n, rec) {
            (Some(n), Some(r)) => out.push((n, r)),
            _ => return Err(BundleError::Format("parquet table row lacks row/record".into())),
        }
    }
    if out.iter().enumerate().any(|(i, (n, _))| *n != i as i64) {
        return Err(BundleError::Format("parquet table rows are not in order".into()));
    }
    let count = out.len();
    let mut s = String::new();
    for (_, r) in out {
        s.push_str(&r);
        s.push('\n');
    }
    lines(&s)?;
    Ok((s, count))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn parquet_round_trips_jsonl_exactly() {
        let jsonl =
            "{\"event_id\":\"e1\",\"source\":\"erp\",\"offset\":\"7\",\"fields\":{\"q\":{\"t\":\"int\",\"v\":2}}}\n{\"event_id\":\"e2\",\"source\":\"wms\",\"offset\":null,\"note\":\"ünïcode ✓\"}\n";
        let pq = jsonl_to_parquet("events.jsonl", jsonl).unwrap();
        assert_eq!(&pq[..4], b"PAR1");
        let (back, n) = parquet_to_jsonl(&pq).unwrap();
        assert_eq!(n, 2);
        assert_eq!(back, jsonl);
        let (empty, n) = parquet_to_jsonl(&jsonl_to_parquet("views.jsonl", "").unwrap()).unwrap();
        assert_eq!((empty.as_str(), n), ("", 0));
    }

    #[test]
    fn rejects_non_canonical_jsonl_and_garbage() {
        assert!(jsonl_to_parquet("events.jsonl", "{}").is_err());
        assert!(jsonl_to_parquet("events.jsonl", "{}\n\n").is_err());
        assert!(jsonl_to_parquet("events.jsonl", "not json\n").is_err());
        assert!(parquet_to_jsonl(b"PAR1garbagePAR1").is_err());
    }

    mod props {
        use super::*;
        use proptest::prelude::*;

        proptest! {
            #![proptest_config(ProptestConfig::with_cases(32))]
            /// Any JSONL table survives the Parquet round trip byte for byte.
            #[test]
            fn any_table_round_trips(rows in proptest::collection::vec(("[a-z0-9:_-]{0,12}", any::<i32>(), "\\PC{0,16}"), 0..20)) {
                let mut jsonl = String::new();
                for (id, n, s) in &rows {
                    jsonl.push_str(&serde_json::json!({"logical_id": id, "n": n, "s": s}).to_string());
                    jsonl.push('\n');
                }
                let (back, count) = parquet_to_jsonl(&jsonl_to_parquet("views.jsonl", &jsonl).unwrap()).unwrap();
                prop_assert_eq!(count, rows.len());
                prop_assert_eq!(back, jsonl);
            }
        }
    }
}
