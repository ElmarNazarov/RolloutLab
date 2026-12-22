//! RL-FR-07, RL-FR-08, RL-FR-10, RL-NFR-17: reducer preconditions, invariant evaluation and guard
//! derivation on the edges of the model (unknowns about declared entities, versions without a
//! specification, absent invariants, caches, scaled-to-zero services).

use rolloutlab_ir::fixtures::{s1_expand_contract, version};
use rolloutlab_ir::*;
use std::collections::BTreeMap;

fn a(s: &str) -> Action {
    s.parse().unwrap()
}

fn run(m: &Model, path: &[&str]) -> State {
    path.iter()
        .try_fold(State::initial(m), |st, x| st.apply(m, &a(x)))
        .unwrap()
}

fn precondition(r: Result<State, TransitionError>, needle: &str) {
    match r {
        Err(TransitionError::PreconditionFailed(s)) => {
            assert!(s.contains(needle), "{s:?} lacks {needle:?}");
            let shown = TransitionError::PreconditionFailed(s).to_string();
            assert!(shown.starts_with("precondition failed: "));
        }
        other => panic!("expected PreconditionFailed({needle}), got {other:?}"),
    }
}

fn unknown(subject: &str) -> Unknown {
    Unknown {
        subject: subject.into(),
        reason: "not established".into(),
    }
}

const FULL: [&str; 5] = [
    "migrate:expand_orders",
    "deploy:api",
    "deploy:api",
    "migrate:backfill_contact_email",
    "migrate:drop_email",
];

/// RL-FR-10: an unknown about a *declared* entity is live exactly in the states that touch it.
#[test]
fn unknowns_about_declared_entities_track_the_state() {
    let mut m = s1_expand_contract().model;
    m.channels.push(Channel {
        name: "q".into(),
        kind: ChannelKind::Queue,
        initial: vec![],
    });
    m.flags.push(Flag {
        name: "beta".into(),
        initial: false,
        target: true,
        requires: vec![],
        requires_versions: vec![],
    });
    for s in [
        "service:api@v1",
        "migration:expand_orders",
        "channel:q",
        "flag:beta",
        "custom:subject",
    ] {
        m.unknowns.push(unknown(s));
    }
    let s0 = State::initial(&m);
    let r = check(&m, &s0);
    // The old version runs and the unrecognised subject kind is conservatively live.
    assert_eq!(r.unknowns, vec!["custom:subject", "service:api@v1"]);
    assert!(!r.is_safe());

    let s1 = s0.apply(&m, &a("migrate:expand_orders")).unwrap();
    assert!(
        check(&m, &s1)
            .unknowns
            .contains(&"migration:expand_orders".to_string())
    );

    let mut done = run(&m, &FULL);
    done = done.apply(&m, &a("flag:beta")).unwrap();
    let r = check(&m, &done);
    assert!(!r.unknowns.contains(&"service:api@v1".to_string()), "{r:?}");
    assert!(r.unknowns.contains(&"flag:beta".to_string()), "{r:?}");
    assert!(!r.unknowns.contains(&"channel:q".to_string()), "{r:?}");

    let mut busy = done.clone();
    busy.channels.insert("q".into(), ["e1".to_string()].into());
    assert!(check(&m, &busy).unknowns.contains(&"channel:q".to_string()));
}

/// RL-FR-10: a replica running a version the model has no specification for is UNKNOWN, never
/// assumed compatible; the reducer keeps working on such a state without inventing writes.
#[test]
fn active_version_without_spec_is_unknown_and_reducer_tolerates_it() {
    let mut m = s1_expand_contract().model;
    m.channels.push(Channel {
        name: "q".into(),
        kind: ChannelKind::Queue,
        initial: vec!["e0".into()],
    });
    m.services[0]
        .versions
        .get_mut("v1")
        .unwrap()
        .reads
        .insert("q".into(), vec!["e0".into()]);
    let mut st = State::initial(&m);
    st.replicas.get_mut("api").unwrap().insert("v7".into(), 1);
    let r = check(&m, &st);
    assert!(r.unknowns.contains(&"service:api@v7".to_string()), "{r:?}");
    assert!(!r.is_safe());

    let st2 = st.apply(&m, &a("migrate:expand_orders")).unwrap();
    assert_eq!(st2.count("api", "v7"), 1);
    // Draining with the unspecified version active: v1 still consumes e0, v7 produces nothing.
    let drained = st2.apply(&m, &a("drain:q")).unwrap();
    assert!(drained.channels["q"].is_empty());
}

/// Only declared invariants are evaluated: with none declared, nothing is reported as a
/// violation, but unknown facts are still surfaced.
#[test]
fn only_declared_invariants_are_evaluated() {
    let mut m = s1_expand_contract().model;
    let contracted = run(
        &m,
        &["migrate:expand_orders", "migrate:backfill_contact_email"],
    );
    assert!(!check(&m, &contracted).violations.is_empty());
    m.invariants.clear();
    m.unknowns.push(unknown("migration:backfill_contact_email"));
    let r = check(&m, &contracted);
    assert!(r.violations.is_empty(), "{r:?}");
    assert_eq!(r.unknowns, vec!["migration:backfill_contact_email"]);
    assert!(!r.is_safe(), "a live unknown is never safe");
}

#[test]
fn stale_cache_shape_violates_channel_compat() {
    let mut m = s1_expand_contract().model;
    m.channels.push(Channel {
        name: "c".into(),
        kind: ChannelKind::Cache,
        initial: vec!["shape1".into()],
    });
    m.services[0]
        .versions
        .get_mut("v2")
        .unwrap()
        .reads
        .insert("c".into(), vec!["shape2".into()]);
    let st = run(&m, &["migrate:expand_orders", "deploy:api"]);
    let r = check(&m, &st);
    let v = r
        .violations
        .iter()
        .find(|v| v.kind == InvariantKind::ChannelCompat)
        .expect("stale cache entry must be reported");
    assert!(v.detail.contains("cache entry shape shape1"), "{v:?}");
    // Invalidating the cache (no active writer) clears the stale shape.
    let inv = st.apply(&m, &a("invalidate:c")).unwrap();
    assert!(inv.channels["c"].is_empty());
    assert!(
        check(&m, &inv)
            .violations
            .iter()
            .all(|v| v.kind != InvariantKind::ChannelCompat)
    );
    precondition(
        inv.apply(&m, &a("invalidate:c")),
        "nothing to drain/invalidate",
    );
}

#[test]
fn channel_actions_check_kind_and_consumers() {
    let mut m = s1_expand_contract().model;
    m.channels.push(Channel {
        name: "q".into(),
        kind: ChannelKind::Queue,
        initial: vec!["orphan".into()],
    });
    m.channels.push(Channel {
        name: "c".into(),
        kind: ChannelKind::Cache,
        initial: vec![],
    });
    let s0 = State::initial(&m);
    precondition(s0.apply(&m, &a("drain:c")), "is not a Queue");
    precondition(s0.apply(&m, &a("invalidate:q")), "is not a Cache");
    // No active reader consumes the pending class: the drain can never complete.
    precondition(
        s0.apply(&m, &a("drain:q")),
        "pending class orphan has no active consumer",
    );
    assert!(matches!(
        s0.apply(&m, &a("drain:ghost")),
        Err(TransitionError::UnknownTarget(t)) if t == "channel:ghost"
    ));
}

#[test]
fn rollback_and_flag_preconditions() {
    let mut m = s1_expand_contract().model;
    m.flags.push(Flag {
        name: "beta".into(),
        initial: false,
        target: true,
        requires: vec![],
        requires_versions: vec![],
    });
    let s0 = State::initial(&m);
    precondition(s0.apply(&m, &a("rollback:api")), "nothing to roll back");
    assert!(matches!(
        s0.apply(&m, &a("rollback:ghost")),
        Err(TransitionError::UnknownTarget(_))
    ));
    assert!(matches!(
        s0.apply(&m, &a("flag:ghost")),
        Err(TransitionError::UnknownTarget(_))
    ));
    let on = s0.apply(&m, &a("flag:beta")).unwrap();
    precondition(on.apply(&m, &a("flag:beta")), "already at target");
    let e = TransitionError::UnknownTarget("x".into());
    assert_eq!(e.to_string(), "unknown target: x");

    let st = run(&m, &["migrate:expand_orders", "deploy:api"]);
    let back = st.apply(&m, &a("rollback:api")).unwrap();
    assert_eq!(back.count("api", "v1"), 2);
    assert_eq!(back.count("api", "v2"), 0);
    precondition(
        run(&m, &["migrate:expand_orders", "deploy:api", "deploy:api"]).apply(&m, &a("deploy:api")),
        "no v1 replicas left",
    );
}

/// A scaled-to-zero service never blocks the goal and stays empty through rollback.
#[test]
fn scaled_to_zero_service_is_trivially_at_goal() {
    let mut m = s1_expand_contract().model;
    let mut idle = m.services[0].clone();
    idle.name = "idle".into();
    idle.replicas = 0;
    m.services.push(idle);
    let s0 = State::initial(&m);
    assert!(s0.replicas["idle"].is_empty());
    let done = run(&m, &FULL);
    assert!(done.is_goal(&m));
    let rb = done.rolled_back(&m);
    assert!(rb.replicas["idle"].is_empty());
    assert_eq!(rb.count("api", "v1"), 2);
}

#[test]
fn flag_guards_skip_flags_without_a_switch() {
    let mut m = s1_expand_contract().model;
    // initial == target: never switched, so its requirements are never enforced.
    m.flags.push(Flag {
        name: "steady".into(),
        initial: true,
        target: true,
        requires: vec!["col:never".into()],
        requires_versions: vec![],
    });
    assert!(check(&m, &State::initial(&m)).is_safe());
}

#[test]
fn guards_for_unknown_or_unspecified_targets() {
    let mut m = s1_expand_contract().model;
    assert!(guards_for(&m, &a("migrate:ghost")).is_empty());
    assert!(guards_for(&m, &a("deploy:ghost")).is_empty());
    assert!(guards_for(&m, &a("flag:ghost")).is_empty());
    assert!(guards_for(&m, &a("rollback:api")).is_empty());

    // New version without a specification: only readiness can be required.
    m.services[0].new_version = "v3".into();
    assert_eq!(
        guards_for(&m, &a("deploy:api")),
        vec![Guard::VersionReady {
            service: "api".into(),
            version: "v3".into(),
            reason: "rolled replica must be ready before the next step".into(),
        }]
    );

    // A flag that names an undeclared service in requiresVersions yields no drain guard.
    m.flags.push(Flag {
        name: "beta".into(),
        initial: false,
        target: true,
        requires: vec!["col:x".into()],
        requires_versions: vec![VersionRef {
            service: "ghost".into(),
            version: "v2".into(),
        }],
    });
    assert_eq!(
        guards_for(&m, &a("flag:beta")),
        vec![Guard::FeaturePresent {
            feature: "col:x".into(),
            reason: "flag beta requires col:x".into(),
        }]
    );
}

#[test]
fn guards_for_migration_cover_forbids_and_invalidates() {
    let mut m = s1_expand_contract().model;
    let mut versions = BTreeMap::new();
    let mut w1 = version(&[]);
    w1.forbids = vec!["col:orders.contact_email".into()];
    versions.insert("w1".to_string(), w1);
    versions.insert("w2".to_string(), version(&[]));
    m.services.push(Service {
        name: "worker".into(),
        kind: ServiceKind::Worker,
        old_version: "w1".into(),
        new_version: "w2".into(),
        replicas: 1,
        max_unavailable: 0,
        max_surge: 1,
        versions,
    });
    let g = guards_for(&m, &a("migrate:expand_orders"));
    assert!(g.iter().any(
        |g| matches!(g, Guard::VersionDrained { service, version, reason }
        if service == "worker" && version == "w1" && reason.contains("cannot tolerate"))
    ));
    let g = guards_for(&m, &a("migrate:backfill_contact_email"));
    assert!(g.iter().any(
        |g| matches!(g, Guard::VersionDrained { service, version, reason }
        if service == "api" && version == "v1" && reason.contains("lacking"))
    ));
}
