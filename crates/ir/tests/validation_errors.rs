//! RL-FR-07, RL-NFR-01, RL-NFR-17: structural validation of untrusted IR rejects every malformed
//! input class with an explicit error (never a silent pass), and the action grammar and the
//! approved transition catalog stay closed.

use rolloutlab_ir::fixtures::{s1_expand_contract, version};
use rolloutlab_ir::validate::*;
use rolloutlab_ir::*;

fn errs_of(ir: &Ir) -> Vec<String> {
    validate(ir)
}

fn has(errs: &[String], needle: &str) -> bool {
    errs.iter().any(|e| e.contains(needle))
}

#[track_caller]
fn assert_rejected(ir: &Ir, needle: &str) {
    let errs = errs_of(ir);
    assert!(has(&errs, needle), "expected {needle:?} in {errs:?}");
}

fn migration(id: &str, depends_on: Option<Vec<&str>>) -> Migration {
    Migration {
        id: id.into(),
        phase: Phase::Expand,
        adds: vec![format!("col:{id}")],
        removes: vec![],
        depends_on: depends_on.map(|d| d.into_iter().map(String::from).collect()),
        irreversible: None,
        transactional: true,
        provenance: vec![],
    }
}

fn flag(name: &str) -> Flag {
    Flag {
        name: name.into(),
        initial: false,
        target: true,
        requires: vec![],
        requires_versions: vec![],
    }
}

fn channel(name: &str, kind: ChannelKind) -> Channel {
    Channel {
        name: name.into(),
        kind,
        initial: vec![],
    }
}

#[test]
fn fixture_is_valid_baseline() {
    assert!(errs_of(&s1_expand_contract()).is_empty());
}

#[test]
fn wrong_ir_version_is_rejected() {
    let mut ir = s1_expand_contract();
    ir.ir_version = "rolloutlab.io/ir/v0".into();
    assert_rejected(&ir, "irVersion must be");
}

#[test]
fn identifiers_must_be_non_empty_and_bounded() {
    let mut ir = s1_expand_contract();
    ir.model.services[0].name = String::new();
    assert_rejected(&ir, "invalid service name");

    let mut ir = s1_expand_contract();
    ir.model.services[0].name = "a".repeat(129);
    assert_rejected(&ir, "invalid service name");

    // Exactly at the 128-character bound the name is accepted.
    let mut ir = s1_expand_contract();
    ir.model.services[0].name = "a".repeat(128);
    assert!(errs_of(&ir).is_empty(), "{:?}", errs_of(&ir));
}

#[test]
fn service_set_must_be_non_empty_bounded_and_unique() {
    let mut ir = s1_expand_contract();
    ir.model.services.clear();
    assert_rejected(&ir, "model.services must not be empty");

    let mut ir = s1_expand_contract();
    let base = ir.model.services[0].clone();
    ir.model.services = (0..=MAX_SERVICES)
        .map(|i| {
            let mut s = base.clone();
            s.name = format!("svc{i}");
            s
        })
        .collect();
    assert_rejected(&ir, "too many services");

    let mut ir = s1_expand_contract();
    let dup = ir.model.services[0].clone();
    ir.model.services.push(dup);
    assert_rejected(&ir, "duplicate service api");
}

#[test]
fn replica_bounds_are_enforced() {
    let mut ir = s1_expand_contract();
    ir.model.services[0].replicas = MAX_REPLICAS + 1;
    assert_rejected(&ir, "exceeds cap");

    let mut ir = s1_expand_contract();
    ir.model.services[0].max_unavailable = 3;
    assert_rejected(&ir, "maxUnavailable > replicas");
}

#[test]
fn service_versions_must_have_specs_and_valid_labels() {
    let mut ir = s1_expand_contract();
    ir.model.services[0].old_version = "v9".into();
    assert_rejected(&ir, "api: version v9 has no spec");

    let mut ir = s1_expand_contract();
    for i in 0..MAX_VERSIONS_PER_SERVICE {
        ir.model.services[0]
            .versions
            .insert(format!("x{i}"), VersionSpec::default());
    }
    assert_rejected(&ir, "too many versions");
}

#[test]
fn collection_caps_are_enforced() {
    let mut ir = s1_expand_contract();
    ir.model.migrations = (0..=MAX_MIGRATIONS)
        .map(|i| migration(&format!("m{i}"), None))
        .collect();
    assert_rejected(&ir, "too many migrations");

    let mut ir = s1_expand_contract();
    ir.model.channels = (0..=MAX_CHANNELS)
        .map(|i| channel(&format!("q{i}"), ChannelKind::Queue))
        .collect();
    assert_rejected(&ir, "too many channels");

    let mut ir = s1_expand_contract();
    ir.model.invariants = (0..=MAX_INVARIANTS)
        .map(|i| InvariantRef {
            id: format!("inv-{i}"),
            kind: InvariantKind::SchemaCompat,
        })
        .collect();
    assert_rejected(&ir, "too many invariants");
}

#[test]
fn channels_must_be_unique_and_declared_before_use() {
    let mut ir = s1_expand_contract();
    ir.model.channels = vec![
        channel("events", ChannelKind::Queue),
        channel("events", ChannelKind::Cache),
    ];
    assert_rejected(&ir, "duplicate channel names");

    let mut ir = s1_expand_contract();
    ir.model.services[0]
        .versions
        .get_mut("v2")
        .unwrap()
        .writes
        .insert("ghost".into(), "e2".into());
    assert_rejected(&ir, "api@v2 references undeclared channel ghost");

    let mut ir = s1_expand_contract();
    ir.model.services[0]
        .versions
        .get_mut("v1")
        .unwrap()
        .reads
        .insert("ghost".into(), vec!["e1".into()]);
    assert_rejected(&ir, "api@v1 references undeclared channel ghost");
}

#[test]
fn migrations_need_valid_unique_ids_and_known_dependencies() {
    let mut ir = s1_expand_contract();
    ir.model.migrations[0].id = "expand orders".into();
    assert_rejected(&ir, "invalid migration id");

    let mut ir = s1_expand_contract();
    let dup = ir.model.migrations[0].clone();
    ir.model.migrations.push(dup);
    assert_rejected(&ir, "duplicate migration expand_orders");

    let mut ir = s1_expand_contract();
    ir.model.migrations[1].depends_on = Some(vec!["ghost".into()]);
    assert_rejected(&ir, "depends on unknown ghost");

    let mut ir = s1_expand_contract();
    ir.model.migrations[0].depends_on = Some(vec!["expand_orders".into()]);
    let errs = errs_of(&ir);
    assert!(has(&errs, "expand_orders depends on itself"), "{errs:?}");
    assert!(
        has(&errs, "cycle"),
        "a self-dependency is also a cycle: {errs:?}"
    );
}

/// RL-FR-07: an explicit dependency on a migration declared *later* is a forward edge, not a
/// cycle; the DFS must skip nodes already finished by an earlier start.
#[test]
fn forward_explicit_dependency_is_not_a_cycle() {
    let mut ir = s1_expand_contract();
    ir.model.migrations = vec![
        migration("m0", Some(vec!["m2"])),
        migration("m1", Some(vec![])),
        migration("m2", Some(vec![])),
    ];
    assert!(errs_of(&ir).is_empty(), "{:?}", errs_of(&ir));
}

#[test]
fn flags_must_be_unique_and_require_declared_versions() {
    let mut ir = s1_expand_contract();
    ir.model.flags = vec![flag("beta"), flag("beta")];
    assert_rejected(&ir, "duplicate flag beta");

    // Known service, undeclared version.
    let mut ir = s1_expand_contract();
    let mut f = flag("beta");
    f.requires_versions.push(VersionRef {
        service: "api".into(),
        version: "v9".into(),
    });
    ir.model.flags.push(f);
    assert_rejected(&ir, "flag beta requires unknown api@v9");

    // Undeclared service.
    let mut ir = s1_expand_contract();
    let mut f = flag("beta");
    f.requires_versions.push(VersionRef {
        service: "ghost".into(),
        version: "v2".into(),
    });
    ir.model.flags.push(f);
    assert_rejected(&ir, "flag beta requires unknown ghost@v2");

    // Declared service and version: accepted.
    let mut ir = s1_expand_contract();
    let mut f = flag("beta");
    f.requires_versions.push(VersionRef {
        service: "api".into(),
        version: "v2".into(),
    });
    ir.model.flags.push(f);
    assert!(errs_of(&ir).is_empty(), "{:?}", errs_of(&ir));
}

#[test]
fn invariant_ids_must_be_unique() {
    let mut ir = s1_expand_contract();
    let dup = ir.model.invariants[0].clone();
    ir.model.invariants.push(dup);
    assert_rejected(&ir, "duplicate invariant ids");
}

type BudgetCase = (fn(&mut Budget), &'static str);

#[test]
fn every_budget_is_bounded_on_both_sides() {
    let cases: [BudgetCase; 7] = [
        (|b| b.max_states = MAX_STATES_CAP + 1, "budget.maxStates"),
        (|b| b.max_transitions = 0, "budget.maxTransitions"),
        (
            |b| b.max_transitions = MAX_TRANSITIONS_CAP + 1,
            "budget.maxTransitions",
        ),
        (|b| b.max_plans = 0, "budget.maxPlans"),
        (|b| b.max_plans = 201, "budget.maxPlans"),
        (
            |b| b.max_path_expansions = MAX_PATH_EXPANSIONS_CAP + 1,
            "budget.maxPathExpansions",
        ),
        (|b| b.max_states = 0, "budget.maxStates"),
    ];
    for (mutate, needle) in cases {
        let mut ir = s1_expand_contract();
        mutate(&mut ir.budget);
        assert_rejected(&ir, needle);
    }
    // The caps themselves are inclusive.
    let mut ir = s1_expand_contract();
    ir.budget.max_states = MAX_STATES_CAP;
    ir.budget.max_transitions = MAX_TRANSITIONS_CAP;
    ir.budget.max_plans = 200;
    ir.budget.max_path_expansions = MAX_PATH_EXPANSIONS_CAP;
    assert!(errs_of(&ir).is_empty(), "{:?}", errs_of(&ir));
}

#[test]
fn constraints_and_candidates_only_accept_catalog_grammar() {
    let mut ir = s1_expand_contract();
    ir.constraints
        .order_before
        .push(["deploy:api".into(), "exec:sh".into()]);
    assert_rejected(&ir, "constraints.orderBefore has invalid action");

    let mut ir = s1_expand_contract();
    ir.constraints.forbid.push("migrate:$(rm -rf /)".into());
    assert_rejected(&ir, "constraints.forbid has invalid action");

    let mut ir = s1_expand_contract();
    ir.budget.max_transitions = 2;
    ir.candidates.push(SuppliedCandidate {
        id: "long".into(),
        actions: vec![
            "migrate:expand_orders".into(),
            "deploy:api".into(),
            "deploy:api".into(),
        ],
    });
    assert_rejected(&ir, "candidate long exceeds maxTransitions");
}

#[test]
fn action_targets_are_bounded_identifiers() {
    let ok = format!("deploy:{}", "a".repeat(128));
    assert!(ok.parse::<Action>().is_ok());
    let long = format!("deploy:{}", "a".repeat(129));
    assert!(long.parse::<Action>().is_err());
    let e = "bogus:api".parse::<Action>().unwrap_err();
    assert!(e.to_string().contains("bogus:api"));
    let a: Action = "rollback:api".parse().unwrap();
    assert_eq!((a.kind(), a.target()), ("rollback", "api"));
}

#[test]
fn action_catalog_excludes_noop_transitions() {
    let mut m = s1_expand_contract().model;
    // An unchanged service and a scaled-to-zero service have nothing to deploy.
    let mut same = m.services[0].clone();
    same.name = "same".into();
    same.new_version = same.old_version.clone();
    let mut zero = m.services[0].clone();
    zero.name = "zero".into();
    zero.replicas = 0;
    m.services.push(same);
    m.services.push(zero);
    // A flag already at its target is not an action.
    let mut steady = flag("steady");
    steady.initial = true;
    m.flags.push(steady);
    m.flags.push(flag("beta"));
    m.channels.push(channel("q", ChannelKind::Queue));
    m.channels.push(channel("c", ChannelKind::Cache));
    m.services[0].versions.insert("v3".into(), version(&[]));
    let cat: Vec<String> = action_catalog(&m).iter().map(|a| a.to_string()).collect();
    assert_eq!(
        cat,
        vec![
            "deploy:api",
            "migrate:expand_orders",
            "migrate:backfill_contact_email",
            "migrate:drop_email",
            "flag:beta",
            "drain:q",
            "invalidate:c",
        ]
    );
}
