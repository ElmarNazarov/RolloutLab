//! RL-FR-08, RL-FR-09, RL-FR-26, RL-NFR-17: planner and supplied-candidate verdicts on edge
//! cases. Never-pass verdicts (NOT_GOAL, MODEL_UNKNOWN, CONSTRAINT_VIOLATION, INCONCLUSIVE,
//! NO_MODEL_PLAN) must come out exactly where the model cannot support a pass.

use rolloutlab_ir::fixtures::{s1_expand_contract, version};
use rolloutlab_ir::*;
use rolloutlab_planner::result::*;
use rolloutlab_planner::{Options, plan};
use std::collections::BTreeMap;

fn strs(xs: &[&str]) -> Vec<String> {
    xs.iter().map(|s| s.to_string()).collect()
}

fn acts(p: &[Action]) -> Vec<String> {
    p.iter().map(|a| a.to_string()).collect()
}

const S1_PLAN: [&str; 5] = [
    "migrate:expand_orders",
    "deploy:api",
    "deploy:api",
    "migrate:backfill_contact_email",
    "migrate:drop_email",
];

fn supplied(ir: &mut Ir, id: &str, actions: &[&str]) {
    ir.candidates.push(SuppliedCandidate {
        id: id.into(),
        actions: strs(actions),
    });
}

fn service(name: &str, replicas: u32) -> Service {
    let mut versions = BTreeMap::new();
    versions.insert("v1".to_string(), version(&[]));
    versions.insert("v2".to_string(), version(&[]));
    Service {
        name: name.into(),
        kind: ServiceKind::Http,
        old_version: "v1".into(),
        new_version: "v2".into(),
        replicas,
        max_unavailable: 0,
        max_surge: 1,
        versions,
    }
}

fn bare_ir(services: Vec<Service>, migrations: Vec<Migration>) -> Ir {
    let mut ir = s1_expand_contract();
    ir.model.services = services;
    ir.model.migrations = migrations;
    ir.model.initial_features.clear();
    ir
}

fn migration(id: &str, adds: &[&str], removes: &[&str], depends_on: Option<&[&str]>) -> Migration {
    Migration {
        id: id.into(),
        phase: Phase::Other,
        adds: strs(adds),
        removes: strs(removes),
        depends_on: depends_on.map(strs),
        irreversible: None,
        transactional: true,
        provenance: vec![],
    }
}

/// A supplied sequence that stops short of the target revision is NOT_GOAL, never a pass, and a
/// complete one through a state with a live unknown is MODEL_UNKNOWN, never a pass.
#[test]
fn supplied_incomplete_or_unknown_sequences_never_pass() {
    let mut ir = s1_expand_contract();
    supplied(&mut ir, "short", &["migrate:expand_orders", "deploy:api"]);
    supplied(&mut ir, "full", &S1_PLAN);
    let r = plan(&ir, &Options::default());
    assert_eq!(r.supplied[0].verdict, SuppliedVerdict::NotGoal);
    assert_eq!(r.supplied[0].failing_step, None);
    assert_eq!(r.supplied[1].verdict, SuppliedVerdict::ModelPass);

    ir.model.unknowns.push(Unknown {
        subject: "migration:backfill_contact_email".into(),
        reason: "backfill idempotency not established".into(),
    });
    let r = plan(&ir, &Options::default());
    assert_eq!(r.supplied[0].verdict, SuppliedVerdict::NotGoal);
    assert_eq!(r.supplied[1].verdict, SuppliedVerdict::ModelUnknown);
    // Every goal path applies the backfill, so the planner itself cannot claim a clean plan.
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(!r.candidates.is_empty());
    assert!(
        r.candidates
            .iter()
            .all(|c| c.coverage == CandidateCoverage::ModelUnknown)
    );
    assert!(
        r.coverage_gaps
            .iter()
            .any(|g| g.kind == "unknownFact" && g.detail.contains("idempotency"))
    );
}

/// RL-FR-24: supplied candidates obey constraints.forbid and orderBefore like generated ones.
#[test]
fn supplied_sequences_violating_declared_constraints_are_rejected() {
    let mut ir = s1_expand_contract();
    ir.constraints.forbid.push("migrate:drop_email".into());
    ir.constraints
        .order_before
        .push(["deploy:api".into(), "migrate:backfill_contact_email".into()]);
    supplied(&mut ir, "forbidden", &S1_PLAN);
    supplied(
        &mut ir,
        "out-of-order",
        &["migrate:expand_orders", "migrate:backfill_contact_email"],
    );
    supplied(
        &mut ir,
        "invalid",
        &[
            "migrate:expand_orders",
            "deploy:api",
            "deploy:api",
            "deploy:api",
        ],
    );
    let r = plan(&ir, &Options::default());
    let s = &r.supplied;
    assert_eq!(s[0].verdict, SuppliedVerdict::ConstraintViolation);
    assert_eq!(s[0].failing_step, Some(4));
    assert_eq!(s[1].verdict, SuppliedVerdict::ConstraintViolation);
    assert_eq!(s[1].failing_step, Some(1));
    assert_eq!(s[2].verdict, SuppliedVerdict::InvalidSequence);
    assert_eq!(s[2].failing_step, Some(3));
    assert!(
        s[2].detail.contains("no v1 replicas left"),
        "{}",
        s[2].detail
    );
}

/// RL-FR-26: under requireRollbackBeforeBarrier the first irreversible step itself and every step
/// after the barrier are allowed; a compliant supplied sequence is MODEL_PASS (model only).
#[test]
fn supplied_sequence_crossing_the_barrier_under_policy_passes() {
    let mut ir = s1_expand_contract();
    // Without the data-completeness hazard the S1 order is rollback-safe up to the contract.
    ir.model.services[0]
        .versions
        .get_mut("v1")
        .unwrap()
        .invalidates
        .clear();
    ir.model.flags.push(Flag {
        name: "contact_ui".into(),
        initial: false,
        target: true,
        requires: vec!["col:orders.contact_email".into()],
        requires_versions: vec![],
    });
    ir.constraints.require_rollback_before_barrier = true;
    let mut seq = S1_PLAN.to_vec();
    seq.push("flag:contact_ui");
    supplied(&mut ir, "compliant", &seq);
    let r = plan(&ir, &Options::default());
    let s = &r.supplied[0];
    assert_eq!(s.verdict, SuppliedVerdict::ModelPass, "{}", s.detail);
    assert!(s.detail.contains("not tested"));
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
}

/// RL-FR-09: a forbidden but required migration leaves no goal path. Exploration is exhaustive
/// (a dead end exactly at maxTransitions is not a depth cut), so the verdict is NO_MODEL_PLAN;
/// the same model with a live unknown fact is INCONCLUSIVE instead.
#[test]
fn unreachable_goal_is_no_model_plan_unless_unknowns_remain() {
    let mut ir = s1_expand_contract();
    ir.constraints.forbid.push("migrate:drop_email".into());
    ir.budget.max_transitions = 4;
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::NoModelPlan);
    assert!(r.candidates.is_empty());
    assert!(r.proof_scope.exhaustive_within_bounds);
    assert!(r.coverage_gaps.iter().all(|g| g.kind != "depthLimit"));
    assert!(
        r.pruning_log
            .iter()
            .any(|p| p.kind == "forbiddenAction" && p.count == 1)
    );

    ir.model.unknowns.push(Unknown {
        subject: "service:ghost".into(),
        reason: "not modeled".into(),
    });
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::Inconclusive);
    assert!(r.candidates.is_empty());
}

/// RL-FR-08: partial-order reduction merges the two orders of independent deploys only when both
/// intermediate states are clean; an unknown-tainted intermediate keeps both orders.
#[test]
fn partial_order_reduction_never_merges_through_unknown_states() {
    let ir = bare_ir(vec![service("a", 1), service("b", 1)], vec![]);
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    assert_eq!(r.candidates.len(), 1, "independent deploys commute");
    assert!(
        r.pruning_log
            .iter()
            .any(|p| p.kind == "partialOrderReduction")
    );

    // Each unknown is live in exactly one of the two intermediates (and in the goal or the root).
    for subject in ["service:a@v2", "service:b@v2", "service:b@v1"] {
        let mut ir = ir.clone();
        ir.model.unknowns.push(Unknown {
            subject: subject.into(),
            reason: "contract not established".into(),
        });
        let r = plan(&ir, &Options::default());
        assert_eq!(r.verdict, ModelVerdict::Inconclusive, "{subject}");
        let mut orders: Vec<Vec<String>> = r.candidates.iter().map(|c| acts(&c.actions)).collect();
        orders.sort();
        assert_eq!(
            orders,
            vec![
                vec!["deploy:a".to_string(), "deploy:b".to_string()],
                vec!["deploy:b".to_string(), "deploy:a".to_string()],
            ],
            "{subject}"
        );
        assert!(
            r.candidates
                .iter()
                .all(|c| c.coverage == CandidateCoverage::ModelUnknown)
        );
    }
}

/// RL-FR-08: an order whose swapped variant is not enabled (explicit dependency on a migration
/// declared later) is never merged away.
#[test]
fn por_keeps_order_whose_swap_is_disabled() {
    let ir = bare_ir(
        vec![{
            let mut s = service("api", 1);
            s.new_version = "v1".into();
            s
        }],
        vec![
            migration("m0", &["col:a"], &[], Some(&["m1"])),
            migration("m1", &["col:b"], &[], Some(&[])),
        ],
    );
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    assert_eq!(r.candidates.len(), 1);
    assert_eq!(
        acts(&r.candidates[0].actions),
        vec!["migrate:m1", "migrate:m0"]
    );
    // An unchanged service gets no mixed-window query.
    assert!(r.solver.is_empty());
}

/// The model recovery boundary is the end of the *initial* rollback-safe prefix: a later step
/// that happens to be rollback-safe again does not reopen it.
#[test]
fn recovery_boundary_is_not_reopened_by_later_safe_steps() {
    let mut api = service("api", 1);
    api.versions.get_mut("v1").unwrap().forbids = vec!["col:tmp".into()];
    let ir = bare_ir(
        vec![api],
        vec![
            migration("add_tmp", &["col:tmp"], &[], Some(&[])),
            migration("drop_tmp", &[], &["col:tmp"], Some(&["add_tmp"])),
        ],
    );
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    let c = &r.candidates[0];
    assert_eq!(
        acts(&c.actions),
        vec!["deploy:api", "migrate:add_tmp", "migrate:drop_tmp"]
    );
    let safe: Vec<bool> = c.steps.iter().map(|s| s.model_rollback_safe).collect();
    assert_eq!(safe, vec![true, false, true]);
    assert_eq!(c.model_recovery_boundary, Some(0));
    assert_eq!(c.first_irreversible_index, Some(2));
    assert_eq!(c.score.rollback_exposure, 1);
}

/// RL-FR-09: a solver UNKNOWN (here: zero timeout) is reported as a coverage gap, never as a
/// proof that a mixed-version window exists or not.
#[test]
fn solver_unknown_is_a_coverage_gap() {
    let mut ir = s1_expand_contract();
    ir.budget.solver_timeout_ms = 0;
    let r = plan(&ir, &Options::default());
    assert_eq!(r.solver.len(), 1);
    assert_eq!(
        r.solver[0].answer,
        rolloutlab_solver_protocol::SatAnswer::Unknown
    );
    assert!(
        r.coverage_gaps.iter().any(|g| g.kind == "solverUnknown"
            && g.subject == "mixed-window:api"
            && g.detail == "timeout"),
        "{:?}",
        r.coverage_gaps
    );
}

/// RL-FR-26: the rollback policy on a model without any rollback hazard prunes nothing and
/// logs no policy entry.
#[test]
fn rollback_policy_without_hazards_prunes_nothing() {
    let mut ir = bare_ir(vec![service("api", 2)], vec![]);
    ir.constraints.require_rollback_before_barrier = true;
    let r = plan(&ir, &Options::default());
    assert_eq!(r.verdict, ModelVerdict::ModelCandidates);
    assert!(
        r.pruning_log
            .iter()
            .all(|p| !p.kind.starts_with("rollbackPolicy")),
        "{:?}",
        r.pruning_log
    );
}
