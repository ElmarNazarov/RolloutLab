//! Counterexample reduction (RL-FR-24): delta debugging that only accepts reductions which keep
//! every step's preconditions meaningful AND reproduce the *same* violation signature. When the
//! test budget is exhausted the best reduction found so far is returned and marked as such.

use rolloutlab_ir::{Action, Model, State, check};
use serde::{Deserialize, Serialize};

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

/// Replays a path; returns the first signature-matching violation index, if every step is enabled.
pub fn reproduces(model: &Model, path: &[Action], sig: &Signature) -> Option<usize> {
    let mut st = State::initial(model);
    for (i, a) in path.iter().enumerate() {
        st = st.apply(model, a).ok()?;
        let r = check(model, &st);
        if r.violations
            .iter()
            .any(|v| v.invariant == sig.invariant && v.subject == sig.subject)
        {
            return Some(i);
        }
    }
    None
}

/// Reduce a model counterexample, keeping preconditions meaningful and the violation identical.
pub fn reduce_model_counterexample(
    model: &Model,
    path: &[Action],
    sig: &Signature,
    budget: usize,
) -> Reduction<Action> {
    // Truncate after the first matching violation: later steps are irrelevant.
    let trimmed: Vec<Action> = match reproduces(model, path, sig) {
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
        |cand| reproduces(model, cand, sig).is_some(),
        budget,
    );
    r.original_len = path.len();
    r
}

#[cfg(test)]
mod tests {
    use super::*;
    use proptest::prelude::*;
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
            invariant: "schema-compat-v1".into(),
            subject: "api@v1".into(),
        };
        assert!(reproduces(&m, &path, &sig).is_some());
        let r = reduce_model_counterexample(&m, &path, &sig, 200);
        assert!(r.reduced.len() < path.len());
        assert!(
            reproduces(&m, &r.reduced, &sig).is_some(),
            "reduced trace must keep the same violation"
        );
        // Preconditions remain meaningful: drop_email needs its predecessors.
        assert_eq!(
            r.reduced.iter().map(|a| a.to_string()).collect::<Vec<_>>(),
            vec![
                "migrate:expand_orders",
                "migrate:backfill_contact_email",
                "migrate:drop_email"
            ]
        );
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
