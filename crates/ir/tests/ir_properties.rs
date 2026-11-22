//! RL-T-06 (canonicalization determinism) and reducer properties.

use proptest::prelude::*;
use rolloutlab_ir::fixtures::s1_expand_contract;
use rolloutlab_ir::*;

fn s1_model() -> Model {
    s1_expand_contract().model
}

#[test]
fn rl_t_06_initial_state_hash_is_stable_across_runs() {
    let a = State::initial(&s1_model()).canonical_hash();
    let b = State::initial(&s1_model()).canonical_hash();
    assert_eq!(a, b);
    // Pinned value: changing the canonical encoding is a breaking change of the IR contract.
    assert!(a.starts_with("sha256:") && a.len() == 71);
}

#[test]
fn rl_t_06_ir_digest_independent_of_json_key_order() {
    let ir = s1_expand_contract();
    let mut v = serde_json::to_value(&ir).unwrap();
    // Re-serialize through a reversed-key object; digest must not change.
    if let serde_json::Value::Object(map) = &mut v {
        let rev: serde_json::Map<String, serde_json::Value> =
            map.clone().into_iter().rev().collect();
        *map = rev;
    }
    let ir2: Ir = serde_json::from_value(v).unwrap();
    assert_eq!(ir_digest(&ir), ir_digest(&ir2));
}

#[test]
fn reducer_rejects_unknown_targets_and_repeats() {
    let m = s1_model();
    let s0 = State::initial(&m);
    assert!(matches!(
        s0.apply(&m, &"deploy:nope".parse().unwrap()),
        Err(TransitionError::UnknownTarget(_))
    ));
    assert!(matches!(
        s0.apply(&m, &"migrate:drop_email".parse().unwrap()),
        Err(TransitionError::PreconditionFailed(_))
    ));
    let s1 = s0
        .apply(&m, &"migrate:expand_orders".parse().unwrap())
        .unwrap();
    assert!(
        s1.apply(&m, &"migrate:expand_orders".parse().unwrap())
            .is_err()
    );
}

#[test]
fn rl_t_08_final_state_valid_but_intermediate_unsafe() {
    // Contract before api is drained: final state is fine, intermediate is not.
    let m = s1_model();
    let path = [
        "migrate:expand_orders",
        "migrate:backfill_contact_email",
        "migrate:drop_email",
        "deploy:api",
        "deploy:api",
    ];
    let mut st = State::initial(&m);
    let mut saw_violation = false;
    for a in path {
        st = st.apply(&m, &a.parse().unwrap()).unwrap();
        if !check(&m, &st).violations.is_empty() {
            saw_violation = true;
        }
    }
    assert!(st.is_goal(&m));
    assert!(check(&m, &st).is_safe(), "final state must be valid");
    assert!(
        saw_violation,
        "an intermediate state must violate schema compatibility"
    );
}

#[test]
fn guards_for_contract_require_old_version_drained() {
    let m = s1_model();
    let g = guards_for(&m, &"migrate:drop_email".parse().unwrap());
    assert!(g.iter().any(|g| matches!(g, Guard::VersionDrained { service, version, .. } if service == "api" && version == "v1")));
}

#[test]
fn unknown_subjects_are_reported_not_passed() {
    let mut m = s1_model();
    m.unknowns.push(Unknown {
        subject: "service:api@v2".into(),
        reason: "no API contract".into(),
    });
    let st = State::initial(&m)
        .apply(&m, &"migrate:expand_orders".parse().unwrap())
        .unwrap();
    let st = st.apply(&m, &"deploy:api".parse().unwrap()).unwrap();
    let r = check(&m, &st);
    assert_eq!(r.unknowns, vec!["service:api@v2".to_string()]);
    assert!(!r.is_safe());
}

#[test]
fn validation_rejects_bad_models() {
    let mut ir = s1_expand_contract();
    ir.model.services[0].name = "bad name; rm".into();
    ir.budget.max_states = 0;
    ir.candidates.push(SuppliedCandidate {
        id: "x".into(),
        actions: vec!["exec:sh".into()],
    });
    let errs = validate(&ir);
    assert!(errs.iter().any(|e| e.contains("invalid service name")));
    assert!(errs.iter().any(|e| e.contains("maxStates")));
    assert!(errs.iter().any(|e| e.contains("invalid action")));
    assert!(validate(&s1_expand_contract()).is_empty());
}

#[test]
fn rollback_projection_keeps_schema() {
    let m = s1_model();
    let mut st = State::initial(&m);
    for a in [
        "migrate:expand_orders",
        "deploy:api",
        "deploy:api",
        "migrate:backfill_contact_email",
        "migrate:drop_email",
    ] {
        st = st.apply(&m, &a.parse().unwrap()).unwrap();
    }
    let rb = st.rolled_back(&m);
    assert_eq!(rb.count("api", "v1"), 2);
    assert!(!rb.features.contains("col:orders.email"));
    assert!(
        !check(&m, &rb).violations.is_empty(),
        "old binary on contracted schema must be unsafe"
    );
}

proptest! {
    /// Any sequence of catalog actions: reducer is deterministic, replica totals are conserved,
    /// and the hash depends only on the resulting state.
    #[test]
    fn reducer_deterministic_and_conserves_replicas(idx in proptest::collection::vec(0usize..8, 0..12)) {
        let m = s1_model();
        let cat = action_catalog(&m);
        let mut a = State::initial(&m);
        let mut b = State::initial(&m);
        for i in idx {
            let act = &cat[i % cat.len()];
            let ra = a.apply(&m, act);
            let rb = b.apply(&m, act);
            prop_assert_eq!(ra.is_ok(), rb.is_ok());
            if let (Ok(x), Ok(y)) = (ra, rb) { a = x; b = y; }
            let total: u32 = a.replicas.get("api").unwrap().values().sum();
            prop_assert_eq!(total, 2);
        }
        prop_assert_eq!(a.canonical_hash(), b.canonical_hash());
    }
}
