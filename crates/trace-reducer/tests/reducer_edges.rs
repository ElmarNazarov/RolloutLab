//! RL-FR-24, RL-NFR-17: ddmin budget accounting in the final 1-minimality pass, and replay
//! rejection of traces whose initial state the explorer would never expand.

use rolloutlab_ir::fixtures::s1_expand_contract;
use rolloutlab_ir::{Action, Constraints};
use rolloutlab_trace_reducer::{Signature, ddmin, reduce_model_counterexample, reproduces};

/// The main loop spends the whole budget; the final single-removal pass must then stop at once
/// and report the result as not minimal (best found), never as 1-minimal.
#[test]
fn budget_exhausted_before_final_pass_is_not_minimal() {
    let input = [1u32, 2];
    let r = ddmin(&input, |c| c.len() == 2, 2);
    assert_eq!(r.reduced, vec![1, 2]);
    assert_eq!(r.tests_run, 2);
    assert!(!r.minimal);
    // Budget running out half-way through the final pass is not minimal either.
    let r = ddmin(&input, |c| c.len() == 2, 3);
    assert_eq!(r.tests_run, 3);
    assert!(!r.minimal);
    // With two more tests the final pass tries both single removals and proves 1-minimality.
    let r = ddmin(&input, |c| c.len() == 2, 4);
    assert_eq!(r.tests_run, 4);
    assert!(r.minimal);
}

/// A flaky (non-monotonic) oracle that only starts failing late is still handled: the final
/// pass keeps a single removal the oracle accepts, and the result is one the oracle accepted.
#[test]
fn final_pass_applies_removals_the_main_loop_missed() {
    let input = [10u32, 20];
    let mut calls = 0;
    let mut accepted: Vec<Vec<u32>> = Vec::new();
    let r = ddmin(
        &input,
        |c| {
            calls += 1;
            let fail = calls > 2;
            if fail {
                accepted.push(c.to_vec());
            }
            fail
        },
        10,
    );
    assert_eq!(r.reduced, vec![20]);
    assert_eq!(r.tests_run, 3);
    assert!(r.minimal);
    assert!(accepted.contains(&r.reduced));
}

#[test]
fn single_element_and_empty_inputs_need_no_tests() {
    let r = ddmin(&[7u32], |_| true, 5);
    assert_eq!((r.reduced, r.tests_run, r.minimal), (vec![7], 0, true));
    let r = ddmin::<u32>(&[], |_| true, 5);
    assert!(r.reduced.is_empty() && r.minimal);
}

fn path(xs: &[&str]) -> Vec<Action> {
    xs.iter().map(|s| s.parse().unwrap()).collect()
}

/// RL-FR-24: the explorer never expands a violating or goal *initial* state, so no replay from
/// it is accepted, and reduction returns the input unchanged and marked not minimal.
#[test]
fn replay_from_violating_or_goal_initial_state_is_rejected() {
    let sig = Signature {
        invariant: "schema-compat-v1".into(),
        subject: "api@v1".into(),
    };
    let none = Constraints::default();
    let p = path(&[
        "migrate:expand_orders",
        "migrate:backfill_contact_email",
        "migrate:drop_email",
    ]);

    // Initial state already violating: api@v1 requires a column that is not there.
    let mut bad = s1_expand_contract().model;
    bad.initial_features.clear();
    assert!(reproduces(&bad, &none, &p, &sig).is_none());
    let r = reduce_model_counterexample(&bad, &none, &p, &sig, 100);
    assert_eq!(r.reduced, p);
    assert!(!r.minimal);
    assert_eq!(r.tests_run, 1);

    // Initial state already a goal: nothing changes in the release.
    let mut done = s1_expand_contract().model;
    done.migrations.clear();
    done.services[0].new_version = "v1".into();
    assert!(reproduces(&done, &none, &p, &sig).is_none());
}
