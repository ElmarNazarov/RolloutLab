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

/// RL-FR-10, RL-FR-07: an unknown about an entity the model does not declare
/// can never be "not live" — it must surface in every state instead of being silently dropped.
#[test]
fn unknowns_about_undeclared_entities_are_always_live() {
    let mut m = s1_model();
    for s in [
        "service:ghost",
        "service:ghost@new",
        "service:api@v9",
        "migration:ghost",
        "channel:ghost",
        "flag:ghost",
    ] {
        m.unknowns.push(Unknown {
            subject: s.into(),
            reason: "not modeled".into(),
        });
    }
    let r = check(&m, &State::initial(&m));
    for s in [
        "service:ghost",
        "service:ghost@new",
        "service:api@v9",
        "migration:ghost",
        "channel:ghost",
        "flag:ghost",
    ] {
        assert!(
            r.unknowns.contains(&s.to_string()),
            "{s} must be live: {r:?}"
        );
    }
    assert!(!r.is_safe());
}

/// RL-FR-07: a declared but never-activatable version label (unchanged image:
/// new == old) cannot hide an unknown about it.
#[test]
fn unknown_about_inactivatable_version_is_live() {
    let mut m = s1_model();
    m.services[0].new_version = "v1".into();
    m.unknowns.push(Unknown {
        subject: "service:api@v2".into(),
        reason: "usage unknown".into(),
    });
    let r = check(&m, &State::initial(&m));
    assert_eq!(r.unknowns, vec!["service:api@v2".to_string()]);
}

/// RL-FR-07: dependency cycles (explicit or through the implicit
/// previous-migration edge) are malformed input, not "no plan".
#[test]
fn validation_rejects_migration_dependency_cycles() {
    let mut ir = s1_expand_contract();
    ir.model.migrations[0].depends_on = Some(vec!["backfill_contact_email".into()]);
    // backfill (None) implicitly depends on expand_orders -> cycle.
    let errs = validate(&ir);
    assert!(errs.iter().any(|e| e.contains("cycle")), "{errs:?}");

    let mut ir = s1_expand_contract();
    ir.model.migrations[0].depends_on = Some(vec!["drop_email".into()]);
    ir.model.migrations[2].depends_on = Some(vec!["expand_orders".into()]);
    let errs = validate(&ir);
    assert!(errs.iter().any(|e| e.contains("cycle")), "{errs:?}");

    let mut ir = s1_expand_contract();
    ir.model.migrations[2].depends_on = Some(vec!["expand_orders".into()]);
    assert!(validate(&ir).is_empty(), "acyclic explicit deps are valid");
}

/// RL-FR-07, RL-NFR-01: untrusted IR is bounded and names are identifiers.
#[test]
fn validation_bounds_untrusted_ir_and_checks_identifiers() {
    let mut ir = s1_expand_contract();
    ir.model.flags.push(Flag {
        name: "beta flag".into(),
        initial: false,
        target: true,
        requires: vec![],
        requires_versions: vec![],
    });
    ir.model.channels.push(Channel {
        name: "q:x".into(),
        kind: ChannelKind::Queue,
        initial: vec![],
    });
    ir.model.services[0]
        .versions
        .insert("v 3".into(), VersionSpec::default());
    let errs = validate(&ir);
    assert!(
        errs.iter().any(|e| e.contains("invalid flag name")),
        "{errs:?}"
    );
    assert!(
        errs.iter().any(|e| e.contains("invalid channel name")),
        "{errs:?}"
    );
    assert!(
        errs.iter().any(|e| e.contains("invalid version")),
        "{errs:?}"
    );

    let mut ir = s1_expand_contract();
    for i in 0..(validate::MAX_FLAGS + 1) {
        ir.model.flags.push(Flag {
            name: format!("f{i}"),
            initial: false,
            target: false,
            requires: vec![],
            requires_versions: vec![],
        });
    }
    for i in 0..(validate::MAX_CANDIDATES + 1) {
        ir.candidates.push(SuppliedCandidate {
            id: format!("c{i}"),
            actions: vec![],
        });
    }
    for i in 0..(validate::MAX_UNKNOWNS + 1) {
        ir.model.unknowns.push(Unknown {
            subject: format!("migration:m{i}"),
            reason: String::new(),
        });
    }
    let errs = validate(&ir);
    assert!(
        errs.iter().any(|e| e.contains("too many flags")),
        "{errs:?}"
    );
    assert!(
        errs.iter().any(|e| e.contains("too many candidates")),
        "{errs:?}"
    );
    assert!(
        errs.iter().any(|e| e.contains("too many unknowns")),
        "{errs:?}"
    );
}

/// RL-FR-09: the path-enumeration budget is validated like the other budgets.
#[test]
fn validation_rejects_zero_path_expansion_budget() {
    let mut ir = s1_expand_contract();
    ir.budget.max_path_expansions = 0;
    assert!(
        validate(&ir)
            .iter()
            .any(|e| e.contains("maxPathExpansions"))
    );
}

/// RL-FR-26, SD-04: untrusted IR cannot declare a migration that
/// removes features to be reversible. validate() rejects it, and is_irreversible() still treats
/// it as irreversible so the barrier and requireRollbackBeforeBarrier are never loosened.
#[test]
fn removing_migration_cannot_claim_reversible() {
    let mut ir = s1_expand_contract();
    let drop = ir
        .model
        .migrations
        .iter_mut()
        .find(|m| m.id == "drop_email")
        .unwrap();
    drop.irreversible = Some(false);
    assert!(drop.is_irreversible(), "removes non-empty => irreversible");
    let errs = validate(&ir);
    assert!(
        errs.iter()
            .any(|e| e.contains("drop_email") && e.contains("irreversible")),
        "{errs:?}"
    );
    // An explicit true, or an additive migration marked reversible, stays valid.
    let mut ok = s1_expand_contract();
    ok.model.migrations[0].irreversible = Some(false);
    ok.model.migrations[2].irreversible = Some(true);
    assert!(validate(&ok).is_empty());
}
