//! Acceptance tests RL-T-07, RL-T-08, RL-T-09, RL-T-23 and solver/reducer equivalence.

use rolloutlab_ir::fixtures::{s1_expand_contract, version};
use rolloutlab_ir::*;
use rolloutlab_planner::result::*;
use rolloutlab_planner::{Options, plan};
use rolloutlab_solver_protocol::{assignment, encode_invariants};
use std::collections::{BTreeMap, BTreeSet};

fn acts(p: &[Action]) -> Vec<String> {
    p.iter().map(|a| a.to_string()).collect()
}

#[test]
fn s1_produces_expand_deploy_backfill_contract() {
    let r = plan(&s1_expand_contract(), &Options::default());
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    let best = &r.candidates[0];
    assert_eq!(
        acts(&best.actions),
        vec![
            "migrate:expand_orders",
            "deploy:api",
            "deploy:api",
            "migrate:backfill_contact_email",
            "migrate:drop_email"
        ]
    );
    assert_eq!(best.first_irreversible_index, Some(4));
    assert_eq!(best.coverage, CandidateCoverage::ModelChecked);
    // Contract step carries the drain guard.
    assert!(
        best.steps[4]
            .guards
            .iter()
            .any(|g| matches!(g, Guard::VersionDrained { version, .. } if version == "v1"))
    );
    // Rolling v1 back after the backfill would write rows lacking contact_email (data completeness),
    // and after the contract v1 cannot run at all: the model recovery boundary is the last deploy.
    assert_eq!(best.model_recovery_boundary, Some(2));
    assert!(!best.steps[3].model_rollback_safe && !best.steps[4].model_rollback_safe);
    assert!(r.proof_scope.exhaustive_within_bounds);
    assert!(
        !r.counterexamples.is_empty(),
        "unsafe orders must be reported as counterexamples"
    );
}

#[test]
fn rl_t_08_supplied_naive_order_is_model_unsafe() {
    let mut ir = s1_expand_contract();
    ir.candidates.push(SuppliedCandidate {
        id: "pr-author".into(),
        actions: [
            "migrate:expand_orders",
            "migrate:backfill_contact_email",
            "migrate:drop_email",
            "deploy:api",
            "deploy:api",
        ]
        .iter()
        .map(|s| s.to_string())
        .collect(),
    });
    let r = plan(&ir, &Options::default());
    let s = &r.supplied[0];
    assert_eq!(s.verdict, SuppliedVerdict::ModelUnsafe);
    let cx = s.counterexample.as_ref().unwrap();
    assert_eq!(cx.violation.subject, "api@v1");
    assert!(cx.actions.len() <= 3);
}

#[test]
fn single_destructive_migration_has_no_plan_and_requires_code_change() {
    let mut ir = s1_expand_contract();
    // One migration renames the column (adds new, drops old): no mixed-version window.
    ir.model.migrations = vec![Migration {
        id: "rename_email".into(),
        phase: Phase::Other,
        adds: vec!["col:orders.contact_email".into()],
        removes: vec!["col:orders.email".into()],
        depends_on: None,
        irreversible: None,
        transactional: true,
        provenance: vec![],
    }];
    ir.model.services[0]
        .versions
        .get_mut("v1")
        .unwrap()
        .invalidates
        .clear();
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::NoModelPlan);
    assert!(r.candidates.is_empty(), "no plan may be manufactured");
    assert!(
        r.code_change_required
            .iter()
            .any(|c| c.proposal.contains("Split it") && c.requires_approval)
    );
}

#[test]
fn rl_t_09_budget_truncation_is_inconclusive_not_pass() {
    let mut ir = s1_expand_contract();
    ir.budget.max_states = 3;
    let r = plan(&ir, &Options::default());
    assert!(r.stats.truncated);
    assert_ne!(r.verdict, ModelVerdict::ModelCandidates);
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(r.coverage_gaps.iter().any(|g| g.kind == "stateBudget"));
    assert!(!r.proof_scope.exhaustive_within_bounds);
}

#[test]
fn rl_t_09_depth_limit_is_reported() {
    let mut ir = s1_expand_contract();
    ir.budget.max_transitions = 2;
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(r.pruning_log.iter().any(|p| p.kind == "depthLimit"));
}

#[test]
fn unknown_fact_yields_inconclusive_with_gap() {
    let mut ir = s1_expand_contract();
    ir.model.unknowns.push(Unknown {
        subject: "service:api@v2".into(),
        reason: "no OpenAPI contract for v2".into(),
    });
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(
        r.candidates
            .iter()
            .all(|c| c.coverage == CandidateCoverage::ModelUnknown)
    );
    assert!(
        r.coverage_gaps
            .iter()
            .any(|g| g.subject == "service:api@v2")
    );
}

#[test]
fn invalid_input_is_rejected_before_search() {
    let mut ir = s1_expand_contract();
    ir.ir_version = "bogus".into();
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::InvalidInput);
    assert_eq!(r.stats.states_explored, 0);
}

/// Two services, a queue with event schema evolution (S2) and a flag: richer tiny model.
fn s2_events() -> Ir {
    let mut ir = s1_expand_contract();
    let mut wv = BTreeMap::new();
    let mut w1 = version(&[]);
    w1.reads
        .insert("shipping".into(), vec!["shipping.v1".into()]);
    let mut w2 = version(&[]);
    w2.reads.insert(
        "shipping".into(),
        vec!["shipping.v1".into(), "shipping.v2".into()],
    );
    wv.insert("v1".into(), w1);
    wv.insert("v2".into(), w2);
    ir.model.services.push(Service {
        name: "worker".into(),
        kind: ServiceKind::Worker,
        old_version: "v1".into(),
        new_version: "v2".into(),
        replicas: 1,
        max_unavailable: 0,
        max_surge: 1,
        versions: wv,
    });
    let api = &mut ir.model.services[0];
    api.versions
        .get_mut("v1")
        .unwrap()
        .writes
        .insert("shipping".into(), "shipping.v1".into());
    api.versions
        .get_mut("v2")
        .unwrap()
        .writes
        .insert("shipping".into(), "shipping.v2".into());
    ir.model.channels.push(Channel {
        name: "shipping".into(),
        kind: ChannelKind::Queue,
        initial: vec!["shipping.v1".into()],
    });
    ir.model.flags.push(Flag {
        name: "read_contact_email".into(),
        initial: false,
        target: true,
        requires: vec!["backfilled:orders.contact_email".into()],
        requires_versions: vec![VersionRef {
            service: "api".into(),
            version: "v2".into(),
        }],
    });
    ir
}

#[test]
fn s2_consumer_must_upgrade_before_producer() {
    let r = plan(&s2_events(), &Options::default());
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    for c in &r.candidates {
        let a = acts(&c.actions);
        let worker = a.iter().position(|x| x == "deploy:worker").unwrap();
        let first_api = a.iter().position(|x| x == "deploy:api").unwrap();
        assert!(
            worker < first_api,
            "worker must accept v2 events before api produces them: {a:?}"
        );
        let flag = a
            .iter()
            .position(|x| x == "flag:read_contact_email")
            .unwrap();
        let backfill = a
            .iter()
            .position(|x| x == "migrate:backfill_contact_email")
            .unwrap();
        assert!(flag > backfill);
    }
    assert!(
        r.counterexamples
            .iter()
            .any(|c| c.violation.kind == InvariantKind::ChannelCompat)
    );
}

/// Brute force: every action sequence up to `max_len`, returning safe goal paths.
fn brute_force(ir: &Ir, max_len: usize) -> BTreeSet<Vec<String>> {
    let m = &ir.model;
    let cat = action_catalog(m);
    let mut out = BTreeSet::new();
    fn rec(
        m: &Model,
        cat: &[Action],
        st: &State,
        path: &mut Vec<String>,
        max: usize,
        out: &mut BTreeSet<Vec<String>>,
    ) {
        if st.is_goal(m) {
            out.insert(path.clone());
            return;
        }
        if path.len() >= max {
            return;
        }
        for a in cat {
            if let Ok(n) = st.apply(m, a) {
                if check(m, &n).is_safe() {
                    path.push(a.to_string());
                    rec(m, cat, &n, path, max, out);
                    path.pop();
                }
            }
        }
    }
    let s0 = State::initial(m);
    if check(m, &s0).is_safe() {
        rec(m, &cat, &s0, &mut vec![], max_len, &mut out);
    }
    out
}

#[test]
fn rl_t_07_exhaustive_small_graph_matches_bounded_planner() {
    for ir in [s1_expand_contract(), s2_events()] {
        let mut ir = ir;
        ir.budget.max_plans = 200;
        let expected = brute_force(&ir, ir.budget.max_transitions.min(12));
        let opts = Options {
            partial_order_reduction: false,
            ..Default::default()
        };
        let r = plan(&ir, &opts);
        assert!(r.proof_scope.exhaustive_within_bounds);
        let got: BTreeSet<Vec<String>> = r.candidates.iter().map(|c| acts(&c.actions)).collect();
        assert!(expected.len() <= 200, "fixture too large for comparison");
        assert_eq!(
            got, expected,
            "planner must not miss any safe path when bounds are exhaustive"
        );
        // With partial-order reduction every kept path is still one of the safe paths.
        let r2 = plan(&ir, &Options::default());
        for c in &r2.candidates {
            assert!(expected.contains(&acts(&c.actions)));
        }
        assert!(!r2.candidates.is_empty());
    }
}

#[test]
fn solver_encoding_agrees_with_reducer_on_enumerated_states() {
    for ir in [s1_expand_contract(), s2_events()] {
        let m = &ir.model;
        let f = encode_invariants(m);
        let cat = action_catalog(m);
        let mut frontier = vec![State::initial(m)];
        let mut seen = BTreeSet::new();
        while let Some(st) = frontier.pop() {
            if !seen.insert(st.clone()) {
                continue;
            }
            let red = check(m, &st)
                .violations
                .iter()
                .all(|v| v.kind == InvariantKind::Availability);
            assert_eq!(
                f.eval(&assignment(m, &st)),
                red,
                "state {}",
                st.canonical_hash()
            );
            for a in &cat {
                if let Ok(n) = st.apply(m, a) {
                    frontier.push(n);
                }
            }
        }
        assert!(seen.len() > 5);
    }
}

#[test]
fn rl_t_23_rejected_candidates_and_valid_alternate_selected() {
    let mut ir = s2_events();
    ir.candidates = vec![
        SuppliedCandidate {
            id: "A".into(),
            actions: ["deploy:api", "deploy:api"]
                .iter()
                .map(|s| s.to_string())
                .collect(),
        },
        SuppliedCandidate {
            id: "B".into(),
            actions: ["migrate:expand_orders", "deploy:api", "deploy:worker"]
                .iter()
                .map(|s| s.to_string())
                .collect(),
        },
    ];
    let r = plan(&ir, &Options::default());
    assert_eq!(r.supplied[0].verdict, SuppliedVerdict::ModelUnsafe);
    assert_eq!(r.supplied[1].verdict, SuppliedVerdict::ModelUnsafe);
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    assert!(r.candidates[0].rank == 1 && !r.proof_scope.statement.is_empty());
}

#[test]
fn deterministic_output_for_same_seed() {
    let a = serde_json::to_value(plan(&s2_events(), &Options::default())).unwrap();
    let b = serde_json::to_value(plan(&s2_events(), &Options::default())).unwrap();
    let strip = |mut v: serde_json::Value| {
        v["stats"]["elapsedMs"] = 0.into();
        for s in v["solver"].as_array_mut().unwrap() {
            s["elapsedMs"] = 0.into();
        }
        v
    };
    assert_eq!(strip(a), strip(b));
}

#[test]
fn order_constraints_and_forbid_are_respected() {
    let mut ir = s2_events();
    ir.constraints.forbid.push("drain:shipping".into());
    ir.constraints.order_before.push([
        "migrate:backfill_contact_email".into(),
        "flag:read_contact_email".into(),
    ]);
    let r = plan(&ir, &Options::default());
    for c in &r.candidates {
        assert!(!acts(&c.actions).contains(&"drain:shipping".to_string()));
    }
    assert!(r.pruning_log.iter().any(|p| p.kind == "forbiddenAction"));
}

fn seq(a: &[&str]) -> Vec<String> {
    a.iter().map(|s| s.to_string()).collect()
}

/// RL-FR-10, RL-FR-09: an unknown about a service the model does not contain
/// (e.g. present in only one revision) must make the verdict INCONCLUSIVE, never clean.
#[test]
fn unknown_about_unmodeled_service_is_inconclusive() {
    let mut ir = s1_expand_contract();
    ir.model.unknowns.push(Unknown {
        subject: "service:ghost".into(),
        reason: "service present in only one revision".into(),
    });
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(r.coverage_gaps.iter().any(|g| g.subject == "service:ghost"));
    assert!(
        r.candidates
            .iter()
            .all(|c| c.coverage != CandidateCoverage::ModelChecked)
    );
}

/// RL-FR-09: running out of path-enumeration budget is a coverage gap
/// (INCONCLUSIVE), never a definitive NO_MODEL_PLAN.
#[test]
fn path_budget_exhaustion_is_inconclusive_not_no_plan() {
    let mut ir = s1_expand_contract();
    ir.budget.max_path_expansions = 1;
    let r = plan(&ir, &Options::default());
    assert_ne!(r.verdict, ModelVerdict::NoModelPlan);
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(r.code_change_required.is_empty());
    assert!(
        r.coverage_gaps
            .iter()
            .any(|g| g.kind == "pathExpansionBudget")
    );
}

/// Model where the catalog-first prefix (deploy, risky, ...) can never satisfy the
/// rollback-before-barrier policy but a compliant order (contract before risky) exists.
fn policy_crowd_out() -> Ir {
    let mut ir = s1_expand_contract();
    let mut v1 = version(&[]);
    v1.forbids = vec!["notnull:x".into()];
    let mut versions = BTreeMap::new();
    versions.insert("v1".to_string(), v1);
    versions.insert("v2".to_string(), version(&[]));
    ir.model.services[0].versions = versions;
    ir.model.services[0].replicas = 1;
    let mig = |id: &str, adds: Vec<String>, removes: Vec<String>| Migration {
        id: id.into(),
        phase: Phase::Other,
        adds,
        removes,
        depends_on: Some(vec![]),
        irreversible: None,
        transactional: true,
        provenance: vec![],
    };
    ir.model.migrations = vec![
        mig("risky", vec!["notnull:x".into()], vec![]),
        mig("contract", vec![], vec!["col:junk".into()]),
    ];
    ir.model.initial_features = vec!["col:junk".into()];
    for i in 0..5 {
        ir.model.flags.push(Flag {
            name: format!("f{i}"),
            initial: false,
            target: true,
            requires: vec![],
            requires_versions: vec![],
        });
    }
    ir.constraints.require_rollback_before_barrier = true;
    ir.budget.max_plans = 1;
    ir
}

/// RL-FR-26, RL-FR-09: the rollback policy is enforced during enumeration, so
/// policy-violating paths cannot crowd a compliant plan out of the candidate cap.
#[test]
fn rollback_policy_does_not_crowd_out_compliant_plan() {
    let ir = policy_crowd_out();
    let opts = Options {
        partial_order_reduction: false,
        ..Options::default()
    };
    let r = plan(&ir, &opts);
    assert_eq!(
        r.verdict,
        ModelVerdict::ModelCandidates,
        "{:?}",
        r.pruning_log
    );
    let a = acts(&r.candidates[0].actions);
    let contract = a.iter().position(|x| x == "migrate:contract").unwrap();
    let risky = a.iter().position(|x| x == "migrate:risky").unwrap();
    assert!(contract < risky, "{a:?}");
    for s in &r.candidates[0].steps {
        assert!(
            s.after_barrier
                || s.model_rollback_safe
                || Some(s.index) == r.candidates[0].first_irreversible_index
        );
    }
}

/// RL-FR-26, RL-FR-09: with production defaults (partial-order
/// reduction on) the compliant order must survive. POR may merge two orders only when both are
/// allowed by the rollback policy; otherwise POR drops one order and the policy the other.
#[test]
fn rollback_policy_does_not_crowd_out_compliant_plan_with_por() {
    let ir = policy_crowd_out();
    let opts = Options::default();
    assert!(opts.partial_order_reduction);
    let r = plan(&ir, &opts);
    assert_eq!(
        r.verdict,
        ModelVerdict::ModelCandidates,
        "{:?}",
        r.pruning_log
    );
    let a = acts(&r.candidates[0].actions);
    let contract = a.iter().position(|x| x == "migrate:contract").unwrap();
    let risky = a.iter().position(|x| x == "migrate:risky").unwrap();
    assert!(contract < risky, "{a:?}");
    for s in &r.candidates[0].steps {
        assert!(
            s.after_barrier
                || s.model_rollback_safe
                || Some(s.index) == r.candidates[0].first_irreversible_index
        );
    }
}

/// RL-FR-09, RL-NFR-05: an INCONCLUSIVE verdict caused by a reachable goal
/// with no surviving candidate carries a coverage gap that says so.
#[test]
fn inconclusive_without_candidates_explains_itself() {
    let mut ir = policy_crowd_out();
    // A single expansion cannot reach a goal, so the goal is reachable but no candidate survives.
    ir.budget.max_path_expansions = 1;
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(r.candidates.is_empty());
    assert!(
        r.coverage_gaps
            .iter()
            .any(|g| g.kind == "enumerationIncomplete" && g.subject == "candidates"),
        "{:?}",
        r.coverage_gaps
    );
}

/// RL-FR-08, RL-FR-25: a supplied candidate starting from an unsafe initial
/// state is MODEL_UNSAFE, never MODEL_PASS; the explorer agrees.
#[test]
fn supplied_candidate_is_checked_in_initial_state() {
    let mut ir = s1_expand_contract();
    ir.model.initial_features = vec![];
    ir.model.migrations[0].adds.push("col:orders.email".into());
    ir.candidates.push(SuppliedCandidate {
        id: "repairs-at-step-0".into(),
        actions: seq(&[
            "migrate:expand_orders",
            "deploy:api",
            "deploy:api",
            "migrate:backfill_contact_email",
            "migrate:drop_email",
        ]),
    });
    ir.candidates.push(SuppliedCandidate {
        id: "empty".into(),
        actions: vec![],
    });
    let r = plan(&ir, &Options::default());
    assert_ne!(r.verdict, ModelVerdict::ModelCandidates);
    for s in &r.supplied {
        assert_eq!(s.verdict, SuppliedVerdict::ModelUnsafe, "{s:?}");
        assert_eq!(s.failing_step, None);
        let cx = s.counterexample.as_ref().unwrap();
        assert!(cx.actions.is_empty());
        assert_eq!(cx.minimality, "initial-state");
        assert!(!s.detail.contains("every intermediate state"));
    }
    assert!(
        r.counterexamples
            .iter()
            .any(|c| c.actions.is_empty() && c.minimality == "initial-state")
    );
}

/// RL-FR-25, RL-FR-26: supplied candidates obey the same
/// requireRollbackBeforeBarrier policy as generated ones.
#[test]
fn supplied_candidate_respects_rollback_policy() {
    let mut ir = s1_expand_contract();
    ir.constraints.require_rollback_before_barrier = true;
    ir.candidates.push(SuppliedCandidate {
        id: "planned-order".into(),
        actions: seq(&[
            "migrate:expand_orders",
            "deploy:api",
            "deploy:api",
            "migrate:backfill_contact_email",
            "migrate:drop_email",
        ]),
    });
    let r = plan(&ir, &Options::default());
    let s = &r.supplied[0];
    assert_eq!(s.verdict, SuppliedVerdict::ConstraintViolation, "{s:?}");
    assert_eq!(s.failing_step, Some(3));

    // Without the policy the same order passes.
    let mut ir2 = ir.clone();
    ir2.constraints.require_rollback_before_barrier = false;
    assert_eq!(
        plan(&ir2, &Options::default()).supplied[0].verdict,
        SuppliedVerdict::ModelPass
    );
}

/// RL-FR-24: reduced counterexamples respect orderBefore constraints.
#[test]
fn counterexample_reduction_respects_order_constraints() {
    let mut ir = s1_expand_contract();
    ir.model.services[0]
        .versions
        .get_mut("v2")
        .unwrap()
        .requires
        .push("col:never_added".into());
    ir.model.flags.push(Flag {
        name: "f".into(),
        initial: false,
        target: true,
        requires: vec![],
        requires_versions: vec![],
    });
    ir.constraints
        .order_before
        .push(["flag:f".into(), "deploy:api".into()]);
    let r = plan(&ir, &Options::default());
    let cx = r
        .counterexamples
        .iter()
        .find(|c| c.violation.subject == "api@v2")
        .expect("api@v2 counterexample");
    let a = acts(&cx.actions);
    let d = a.iter().position(|x| x == "deploy:api").unwrap();
    assert!(
        a[..d].contains(&"flag:f".to_string()),
        "reduced trace breaks orderBefore: {a:?}"
    );
}

/// RL-FR-07: a dependency cycle is INVALID_INPUT.
#[test]
fn dependency_cycle_is_invalid_input() {
    let mut ir = s1_expand_contract();
    ir.model.migrations[0].depends_on = Some(vec!["drop_email".into()]);
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::InvalidInput);
}
