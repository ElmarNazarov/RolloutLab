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
