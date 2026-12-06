//! Counterexample reduction (RL-FR-24): delta debugging that only accepts reductions which keep
//! every step's preconditions meaningful AND reproduce the *same* violation signature. When the
//! test budget is exhausted the best reduction found so far is returned and marked as such.

use rolloutlab_ir::{Action, Constraints, Model, State, check};
use serde::{Deserialize, Serialize};
use std::collections::BTreeSet;

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct Reduction<T> {
    pub original_len: usize,
    pub reduced: Vec<T>,
    pub tests_run: usize,
    /// `true` = 1-minimal w.r.t. single-element removal; `false` = budget exhausted, best found.
    pub minimal: bool,
}

/// Classic ddmin over a sequence. `fails` must return true iff the candidate still reproduces the
/// failure. `budget` bounds the number of `fails` invocations.
#[allow(clippy::mut_range_bound)]
pub fn ddmin<T: Clone>(
    input: &[T],
    mut fails: impl FnMut(&[T]) -> bool,
    budget: usize,
) -> Reduction<T> {
    let mut cur: Vec<T> = input.to_vec();
    let mut tests = 0usize;
    let mut n = 2usize;
    let mut exhausted = false;
    'outer: while cur.len() >= 2 {
        let chunk = cur.len().div_ceil(n);
        let mut reduced = false;
        // Try complements first (remove one chunk).
        for i in 0..n {
            let start = i * chunk;
            if start >= cur.len() {
                break;
            }
            let end = (start + chunk).min(cur.len());
            let cand: Vec<T> = cur[..start]
                .iter()
                .chain(cur[end..].iter())
                .cloned()
                .collect();
            if cand.is_empty() {
                continue;
            }
            if tests >= budget {
                exhausted = true;
                break 'outer;
            }
            tests += 1;
            if fails(&cand) {
                cur = cand;
                n = (n - 1).max(2);
                reduced = true;
                break;
            }
        }
        if !reduced {
            if n >= cur.len() {
                break;
            }
            n = (n * 2).min(cur.len());
        }
    }
    // Final 1-minimality pass (single removals).
    if !exhausted {
        let mut i = 0;
        while i < cur.len() && cur.len() > 1 {
            if tests >= budget {
                exhausted = true;
                break;
            }
            let mut cand = cur.clone();
            cand.remove(i);
            tests += 1;
            if fails(&cand) {
                cur = cand;
            } else {
                i += 1;
            }
        }
    }
    Reduction {
        original_len: input.len(),
        reduced: cur,
        tests_run: tests,
        minimal: !exhausted,
    }
}

/// Violation signature used to decide that a reduced trace shows the *matching* failure.
#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
#[serde(rename_all = "camelCase")]
pub struct Signature {
    pub invariant: String,
    pub subject: String,
}

/// Whether `a` may run after the `happened` actions under the declared constraints (the same
/// rule the explorer uses: never a forbidden action, and every `orderBefore` pair `[x, a]` needs
/// `x` to have happened first).
pub fn constraints_allow(c: &Constraints, happened: &BTreeSet<String>, a: &Action) -> bool {
    let s = a.to_string();
    !c.forbid.contains(&s)
        && c.order_before
            .iter()
            .all(|[first, then]| *then != s || happened.contains(first))
}

/// Replays a path; returns the first signature-matching violation index, if every step is enabled
/// and allowed by the declared constraints (forbid / orderBefore), and no earlier state (initial
/// included) is violating or a goal (the explorer expands neither). A reduced trace is therefore
/// one the planner itself could have explored (RL-FR-24); the depth bound is not re-checked, as
/// reductions only shorten the trace.
pub fn reproduces(
    model: &Model,
    constraints: &Constraints,
    path: &[Action],
    sig: &Signature,
) -> Option<usize> {
    let mut st = State::initial(model);
    // The explorer never expands a violating or goal state, so every state before the signature
    // step (the initial state included) must be violation-free and not a goal.
    if !check(model, &st).violations.is_empty() || st.is_goal(model) {
        return None;
    }
    let mut happened = BTreeSet::new();
    for (i, a) in path.iter().enumerate() {
        if !constraints_allow(constraints, &happened, a) {
            return None;
        }
        happened.insert(a.to_string());
        st = st.apply(model, a).ok()?;
        let r = check(model, &st);
        if r.violations
            .iter()
            .any(|v| v.invariant == sig.invariant && v.subject == sig.subject)
        {
            return Some(i);
        }
        if !r.violations.is_empty() || st.is_goal(model) {
            return None;
        }
    }
    None
}

/// Reduce a model counterexample, keeping preconditions meaningful, the declared constraints
/// satisfied and the violation identical.
pub fn reduce_model_counterexample(
    model: &Model,
    constraints: &Constraints,
    path: &[Action],
    sig: &Signature,
    budget: usize,
) -> Reduction<Action> {
    // Truncate after the first matching violation: later steps are irrelevant.
    let trimmed: Vec<Action> = match reproduces(model, constraints, path, sig) {
        Some(i) => path[..=i].to_vec(),
        None => {
            return Reduction {
                original_len: path.len(),
                reduced: path.to_vec(),
                tests_run: 1,
                minimal: false,
            };
        }
    };
    let mut r = ddmin(
        &trimmed,
        |cand| reproduces(model, constraints, cand, sig).is_some(),
        budget,
    );
    r.original_len = path.len();
    r
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;
    use rolloutlab_ir::Flag;
    use rolloutlab_ir::fixtures::s1_expand_contract;

    #[test]
    fn ddmin_finds_single_culprit() {
        let input: Vec<u32> = (0..32).collect();
        let r = ddmin(&input, |c| c.contains(&17), 1000);
        assert_eq!(r.reduced, vec![17]);
        assert!(r.minimal);
    }

    #[test]
    fn ddmin_pair_dependency() {
        let input: Vec<u32> = (0..20).collect();
        let r = ddmin(&input, |c| c.contains(&3) && c.contains(&11), 1000);
        assert_eq!(r.reduced, vec![3, 11]);
    }

    #[test]
    fn budget_exhaustion_is_best_found() {
        let input: Vec<u32> = (0..64).collect();
        let r = ddmin(&input, |c| c.contains(&5), 3);
        assert!(!r.minimal);
        assert!(r.reduced.contains(&5));
        assert!(r.tests_run <= 3);
    }

    #[test]
    fn rl_t_22_model_reduction_keeps_same_violation() {
        let m = s1_expand_contract().model;
        // Backfilling while api@v1 (which invalidates the backfill) still runs breaks data
        // completeness; the deploy and the later steps are irrelevant to that violation.
        let path: Vec<Action> = [
            "migrate:expand_orders",
            "deploy:api",
            "migrate:backfill_contact_email",
            "migrate:drop_email",
            "deploy:api",
        ]
        .iter()
        .map(|s| s.parse().unwrap())
        .collect();
        let sig = Signature {
            invariant: "data-completeness-v1".into(),
            subject: "api@v1".into(),
        };
        let none = Constraints::default();
        assert_eq!(reproduces(&m, &none, &path, &sig), Some(2));
        let r = reduce_model_counterexample(&m, &none, &path, &sig, 200);
        assert!(r.reduced.len() < path.len());
        assert!(
            reproduces(&m, &none, &r.reduced, &sig).is_some(),
            "reduced trace must keep the same violation"
        );
        // Preconditions remain meaningful: the backfill needs its expand migration.
        assert_eq!(
            r.reduced.iter().map(|a| a.to_string()).collect::<Vec<_>>(),
            vec!["migrate:expand_orders", "migrate:backfill_contact_email"]
        );
    }

    /// RL-FR-24: reductions never break orderBefore or use forbidden actions.
    #[test]
    fn reduction_respects_declared_constraints() {
        let mut m = s1_expand_contract().model;
        m.services[0]
            .versions
            .get_mut("v2")
            .unwrap()
            .requires
            .push("col:never_added".into());
        m.flags.push(Flag {
            name: "f".into(),
            initial: false,
            target: true,
            requires: vec![],
            requires_versions: vec![],
        });
        let path: Vec<Action> = ["flag:f", "deploy:api"]
            .iter()
            .map(|s| s.parse().unwrap())
            .collect();
        let sig = Signature {
            invariant: "schema-compat-v1".into(),
            subject: "api@v2".into(),
        };
        let mut c = Constraints::default();
        c.order_before.push(["flag:f".into(), "deploy:api".into()]);
        let r = reduce_model_counterexample(&m, &c, &path, &sig, 200);
        assert_eq!(r.reduced, path, "flag:f must stay before deploy:api");
        // Unconstrained, the flag is irrelevant and is removed.
        let r = reduce_model_counterexample(&m, &Constraints::default(), &path, &sig, 200);
        assert_eq!(r.reduced.len(), 1);
        // A forbidden action never appears in an accepted replay.
        let mut c = Constraints::default();
        c.forbid.push("flag:f".into());
        assert!(reproduces(&m, &c, &path, &sig).is_none());
    }

    /// RL-FR-24: the explorer never expands a violating or goal
    /// state, so a replay that passes through one before the signature step is not a trace the
    /// planner could have reached and must be rejected.
    #[test]
    fn replay_rejects_paths_through_states_the_explorer_stops_at() {
        let mut m = s1_expand_contract().model;
        m.services[0]
            .versions
            .get_mut("v2")
            .unwrap()
            .requires
            .push("col:never_added".into());
        let dc = Signature {
            invariant: "data-completeness-v1".into(),
            subject: "api@v1".into(),
        };
        let none = Constraints::default();
        let direct: Vec<Action> = ["migrate:expand_orders", "migrate:backfill_contact_email"]
            .iter()
            .map(|s| s.parse().unwrap())
            .collect();
        assert_eq!(reproduces(&m, &none, &direct, &dc), Some(1));
        // deploy:api first yields a different violation (api@v2 needs columns that are absent):
        // the explorer stops there and never reaches the backfill along this path.
        let mut via_other = vec!["deploy:api".parse().unwrap()];
        via_other.extend(direct.iter().cloned());
        assert!(reproduces(&m, &none, &via_other, &dc).is_none());
        // Even when the violation shows on the earlier step, the earlier step must be the
        // signature: a path whose first violation differs is rejected, never skipped over.
        let sig = Signature {
            invariant: "schema-compat-v1".into(),
            subject: "api@v1".into(),
        };
        let mut through_violation = direct.clone();
        through_violation.push("migrate:drop_email".parse().unwrap());
        assert!(reproduces(&m, &none, &through_violation, &sig).is_none());

        // A goal state before the signature step is not expanded either: rolling back after
        // the rollout completed would reproduce api@v1, but the explorer stops at the goal.
        let mut g = s1_expand_contract().model;
        g.services[0].replicas = 1;
        let through_goal: Vec<Action> = [
            "migrate:expand_orders",
            "deploy:api",
            "migrate:backfill_contact_email",
            "migrate:drop_email",
            "rollback:api",
        ]
        .iter()
        .map(|s| s.parse().unwrap())
        .collect();
        let st = through_goal[..4]
            .iter()
            .try_fold(State::initial(&g), |s, a| s.apply(&g, a))
            .unwrap();
        assert!(st.is_goal(&g), "fixture: goal after four steps");
        assert!(
            check(&g, &st).violations.is_empty(),
            "fixture: goal is clean"
        );
        let after = st.apply(&g, &through_goal[4]).unwrap();
        assert!(
            check(&g, &after)
                .violations
                .iter()
                .any(|v| v.invariant == sig.invariant && v.subject == sig.subject),
            "fixture: rollback after the goal shows the signature"
        );
        assert!(reproduces(&g, &none, &through_goal, &sig).is_none());
    }

    proptest! {
        #[test]
        fn ddmin_result_always_fails(target in 0u32..40, extra in 0u32..40) {
            let input: Vec<u32> = (0..40).collect();
            let pred = |c: &[u32]| c.contains(&target) && c.contains(&extra);
            let r = ddmin(&input, pred, 10_000);
            prop_assert!(pred(&r.reduced));
            prop_assert!(r.reduced.len() <= 2);
        }
    }
}
