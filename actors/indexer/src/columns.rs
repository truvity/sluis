//! The declaration of the audit index: the log kinds that have an index and the columns of a row beside the fixed ones.
//!
//! Since atoom 0.9.0 the index port is generic (`atoom.index.v1alpha2`, atoom's record 0025): a row has the fixed columns any log has
//! (tenant, hash, sequence, time, entry id and the entry), and the host declares the rest when it starts the driver. The declaration
//! is `declaration.json` beside this crate, one file that the sqlite driver's host starts the index with and that this crate and the
//! reader fill and read: the kinds `audit` and `issuance`, and the columns that were fixed in the index before (the writer's stamp,
//! the boundary, the action, the class, the activity, the status, the actor, the trace and the product). The record's id is the
//! fixed `entry_id`, and the record itself the fixed `entry`. A change of the declaration is a rebuild of the index.

use sluis_proto::atoom::index::v1alpha2::__buffa::oneof::value::Kind;
use sluis_proto::atoom::index::v1alpha2::{Match, Row, Value};

/// The declaration, in its JSON form (`atoom.index.v1alpha2.Declaration`).
pub const DECLARATION: &str = include_str!("../declaration.json");

/// `writer.recorded_at`, the writer's stamp in milliseconds (int).
pub const RECORDED_MS: &str = "recorded_ms";
/// `metadata.log_name`, the boundary (text).
pub const BOUNDARY: &str = "boundary";
/// `metadata.event_code`, the action (text; words and filter).
pub const ACTION: &str = "action";
/// `class_uid` (int).
pub const CLASS_UID: &str = "class_uid";
/// `activity_id` (int).
pub const ACTIVITY_ID: &str = "activity_id";
/// `status_id` (int; filter).
pub const STATUS_ID: &str = "status_id";
/// `status_code` (text; words and filter; absent when the record has none).
pub const STATUS_CODE: &str = "status_code";
/// `actor.user.uid` (text; filter).
pub const ACTOR_UID: &str = "actor_uid";
/// `actor.user.type_id` (int).
pub const ACTOR_TYPE_ID: &str = "actor_type_id";
/// `metadata.correlation_uid`, the trace (text; filter; absent when the record has none).
pub const TRACE_ID: &str = "trace_id";
/// `metadata.product.name` (text; words).
pub const PRODUCT: &str = "product";

/// A text value.
#[must_use]
pub fn text(t: &str) -> Value {
    Value {
        kind: Some(Kind::Text(t.into())),
        ..Value::default()
    }
}

/// An int value.
#[must_use]
pub fn int(n: i64) -> Value {
    Value {
        kind: Some(Kind::Int(n)),
        ..Value::default()
    }
}

/// The text of a column of a row, or "" when the row has none or it is not text.
#[must_use]
pub fn text_of<'a>(row: &'a Row, name: &str) -> &'a str {
    match row.columns.get(name).and_then(|v| v.kind.as_ref()) {
        Some(Kind::Text(t)) => t,
        _ => "",
    }
}

/// The int of a column of a row, or 0 when the row has none or it is not an int.
#[must_use]
pub fn int_of(row: &Row, name: &str) -> i64 {
    match row.columns.get(name).and_then(|v| v.kind.as_ref()) {
        Some(Kind::Int(n)) => *n,
        _ => 0,
    }
}

/// An exact filter on a declared filter column.
#[must_use]
pub fn matches(column: &str, value: Value) -> Match {
    Match {
        column: column.into(),
        value: ::buffa::MessageField::some(value),
        ..Match::default()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The declaration parses, and every column this crate and the reader name is in it, with the type and the reach they use.
    #[test]
    fn the_declaration_holds_the_columns_the_indexer_and_the_reader_use() {
        // atoom's own check of a declaration, the one the driver applies at its start.
        atoom_index::declaration::Schema::parse_json(DECLARATION).unwrap();
        let d: serde_json::Value = serde_json::from_str(DECLARATION).unwrap();
        assert_eq!(d["kinds"], serde_json::json!(["audit", "issuance"]));
        let cols = d["columns"].as_array().unwrap();
        let col = |n: &str| {
            cols.iter()
                .find(|c| c["name"] == n)
                .unwrap_or_else(|| panic!("{n} is not declared"))
        };
        for n in [BOUNDARY, ACTION, STATUS_CODE, ACTOR_UID, TRACE_ID, PRODUCT] {
            assert_eq!(col(n)["type"], "COLUMN_TYPE_TEXT", "{n}");
        }
        for n in [
            RECORDED_MS,
            CLASS_UID,
            ACTIVITY_ID,
            STATUS_ID,
            ACTOR_TYPE_ID,
        ] {
            assert_eq!(col(n)["type"], "COLUMN_TYPE_INT", "{n}");
        }
        // The reader's exact filters, and the words of `q` (the searchable fields before 0.9.0).
        for n in [ACTION, STATUS_CODE, STATUS_ID, ACTOR_UID, TRACE_ID] {
            assert_eq!(col(n)["filter"], true, "{n} is a filter");
        }
        let words: Vec<&str> = cols
            .iter()
            .filter(|c| c["words"] == true)
            .map(|c| c["name"].as_str().unwrap())
            .collect();
        assert_eq!(words, [ACTION, STATUS_CODE, PRODUCT]);
        assert_eq!(cols.len(), 11);
    }
}
