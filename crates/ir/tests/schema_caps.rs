//! RL-FR-07 / RL-NFR-01: the published IR JSON Schema (schemas/ir/ir.v1.schema.json) pins the
//! untrusted-input caps enforced by `validate`. This is the Rust-side drift guard; the Go side has
//! internal/compiler/schema_test.go::TestIRSchemaCapsMatchRustConstants. Changing a cap in
//! crates/ir/src/validate.rs requires changing the schema too.

use rolloutlab_ir::validate::{
    MAX_CANDIDATES, MAX_CHANNELS, MAX_FLAGS, MAX_INVARIANTS, MAX_MIGRATIONS, MAX_REPLICAS,
    MAX_SERVICES, MAX_UNKNOWNS, MAX_VERSIONS_PER_SERVICE,
};
use serde_json::Value;

fn schema() -> Value {
    let path =
        std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../../schemas/ir/ir.v1.schema.json");
    let raw =
        std::fs::read_to_string(&path).unwrap_or_else(|e| panic!("read {}: {e}", path.display()));
    serde_json::from_str(&raw).expect("schema is JSON")
}

fn at(v: &Value, ptr: &str) -> u64 {
    v.pointer(ptr)
        .and_then(Value::as_u64)
        .unwrap_or_else(|| panic!("schema has no integer at {ptr}"))
}

#[test]
fn ir_schema_caps_match_validate_constants() {
    let s = schema();
    let m = "/properties/model/properties";
    let cases: [(String, u64); 9] = [
        (format!("{m}/services/maxItems"), MAX_SERVICES as u64),
        (format!("{m}/migrations/maxItems"), MAX_MIGRATIONS as u64),
        (format!("{m}/flags/maxItems"), MAX_FLAGS as u64),
        (format!("{m}/channels/maxItems"), MAX_CHANNELS as u64),
        (format!("{m}/unknowns/maxItems"), MAX_UNKNOWNS as u64),
        (format!("{m}/invariants/maxItems"), MAX_INVARIANTS as u64),
        (
            "/properties/candidates/maxItems".to_string(),
            MAX_CANDIDATES as u64,
        ),
        (
            format!("{m}/services/items/properties/versions/maxProperties"),
            MAX_VERSIONS_PER_SERVICE as u64,
        ),
        (
            format!("{m}/services/items/properties/replicas/maximum"),
            u64::from(MAX_REPLICAS),
        ),
    ];
    for (ptr, want) in cases {
        assert_eq!(at(&s, &ptr), want, "schema cap drift at {ptr}");
    }
}

#[test]
fn ir_schema_ident_pattern_matches_ident_rule() {
    // validate::ident_ok: non-empty, <= 128 bytes, ASCII alphanumeric or one of "-_.".
    let s = schema();
    assert_eq!(
        s.pointer("/$defs/ident/pattern").and_then(Value::as_str),
        Some("^[A-Za-z0-9._-]{1,128}$"),
        "schema ident pattern drifted from validate::ident_ok"
    );
}
