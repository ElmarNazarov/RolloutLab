//! RolloutBench v0 (model level): a fixed, labelled corpus of release campaigns evaluated by the
//! planner, with ground truth from an independent rule (not from the planner) and a naive
//! "declared migration order" baseline at the same evidence scope. Prints a JSON report.
//!
//! Families:
//! * A - expand/backfill/contract with two replicas, three schema variants: every distinct order
//!   of {expand, deploy, deploy, backfill, contract} as a supplied candidate (60 cases). Truth:
//!   only expand → deploy → deploy → backfill → contract keeps every version's requirements.
//! * C - controls: budget/depth truncation (must be INCONCLUSIVE) and single destructive rename
//!   (must be NO_MODEL_PLAN with a code-change proposal).
//!
//! Lab-level cases (warehouse TESTED_PASS, PR order OBSERVED_UNSAFE, legacy NULL rows) are run by
//! the Go campaign and rehearsal tests; see benchmarks/README.md.

use rolloutlab_ir::fixtures::s1_expand_contract;
use rolloutlab_ir::*;
use rolloutlab_planner::result::*;
use rolloutlab_planner::{Options, plan};
use serde_json::json;
use std::time::Instant;

const VARIANTS: [(&str, &str, &str); 3] = [
    ("orders", "email", "contact_email"),
    ("users", "phone", "phone_e164"),
    ("invoices", "addr", "billing_address"),
];

fn variant(v: usize) -> Ir {
    let (t, old, new) = VARIANTS[v];
    let mut ir = s1_expand_contract();
    let s = serde_json::to_string(&ir).unwrap();
    let s = s
        .replace("orders.contact_email", &format!("{t}.{new}"))
        .replace("orders.email", &format!("{t}.{old}"))
        .replace("backfill_contact_email", &format!("backfill_{new}"))
        .replace("drop_email", &format!("drop_{old}"))
        .replace("expand_orders", &format!("expand_{t}"));
    ir = serde_json::from_str(&s).unwrap();
    ir
}

fn steps(v: usize) -> [String; 5] {
    let (t, old, new) = VARIANTS[v];
    [
        format!("migrate:expand_{t}"),
        "deploy:api".into(),
        "deploy:api".into(),
        format!("migrate:backfill_{new}"),
        format!("migrate:drop_{old}"),
    ]
}

fn permutations(items: &[String]) -> Vec<Vec<String>> {
    if items.len() <= 1 {
        return vec![items.to_vec()];
    }
    let mut out = vec![];
    for i in 0..items.len() {
        if items[..i].contains(&items[i]) {
            continue; // distinct orders of a multiset
        }
        let mut rest = items.to_vec();
        let head = rest.remove(i);
        for mut p in permutations(&rest) {
            p.insert(0, head.clone());
            out.push(p);
        }
    }
    out
}

/// Independent ground truth: the expand/contract rule.
fn truly_safe(order: &[String], canon: &[String; 5]) -> bool {
    order == canon
}

/// Baseline: a linter that only checks migration phases appear in declared order.
fn baseline_accepts(order: &[String], canon: &[String; 5]) -> bool {
    let pos = |s: &String| order.iter().position(|x| x == s).unwrap();
    pos(&canon[0]) < pos(&canon[3]) && pos(&canon[3]) < pos(&canon[4])
}

fn main() {
    let started = Instant::now();
    let mut cases = vec![];
    let (mut fp, mut fn_, mut tp, mut tn, mut alt_found, mut alt_eligible, mut baseline_fp) =
        (0, 0, 0, 0, 0, 0, 0);
    let mut idx = 0usize;
    let mut all_orders = vec![];
    for v in 0..VARIANTS.len() {
        for p in permutations(&steps(v)) {
            all_orders.push((v, p));
        }
    }
    // 60 cases: every distinct order, schema variant rotated by case index (fixed, documented).
    let picked: Vec<(usize, Vec<String>)> = permutations(&steps(0))
        .into_iter()
        .enumerate()
        .map(|(i, _)| {
            let v = i % VARIANTS.len();
            let ps = permutations(&steps(v));
            (v, ps[i].clone())
        })
        .collect();
    for (v, order) in &picked {
        let canon = steps(*v);
        let mut ir = variant(*v);
        ir.candidates.push(SuppliedCandidate {
            id: "supplied".into(),
            actions: order.clone(),
        });
        let t0 = Instant::now();
        let r = plan(&ir, &Options::default());
        let ms = t0.elapsed().as_millis();
        let sv = r.supplied.first().map(|s| s.verdict);
        let model_pass = matches!(sv, Some(SuppliedVerdict::ModelPass));
        let safe = truly_safe(order, &canon);
        match (safe, model_pass) {
            (false, true) => fp += 1,
            (true, false) => fn_ += 1,
            (true, true) => tp += 1,
            (false, false) => tn += 1,
        }
        if !safe {
            alt_eligible += 1;
            let best = r
                .candidates
                .first()
                .map(|c| c.actions.iter().map(|a| a.to_string()).collect::<Vec<_>>());
            if best.as_deref() == Some(&canon[..]) {
                alt_found += 1;
            }
        }
        if baseline_accepts(order, &canon) && !safe {
            baseline_fp += 1;
        }
        cases.push(json!({"id": format!("A-{idx:03}"), "family": "A", "variant": VARIANTS[*v].0, "order": order,
            "label": if safe {"safe"} else {"unsafe"}, "supplied": format!("{sv:?}"), "planner": format!("{:?}", r.verdict),
            "states": r.stats.states_explored, "ms": ms}));
        idx += 1;
    }
    // Controls.
    let mut controls_ok = 0;
    let mut controls = 0;
    let mut control = |id: String,
                       ir: Ir,
                       expect: ModelVerdict,
                       cases: &mut Vec<serde_json::Value>| {
        let r = plan(&ir, &Options::default());
        let ok = r.verdict == expect
            && (expect != ModelVerdict::NoModelPlan || !r.code_change_required.is_empty());
        controls += 1;
        if ok {
            controls_ok += 1;
        }
        cases.push(json!({"id": id, "family": "C", "expect": format!("{expect:?}"), "planner": format!("{:?}", r.verdict), "ok": ok}));
    };
    for (i, s) in [3usize, 4, 5, 6].iter().enumerate() {
        let mut ir = variant(i % 3);
        ir.budget.max_states = *s;
        control(
            format!("C-states-{s}"),
            ir,
            ModelVerdict::Inconclusive,
            &mut cases,
        );
    }
    for d in 1..=3usize {
        let mut ir = variant(d % 3);
        ir.budget.max_transitions = d;
        control(
            format!("C-depth-{d}"),
            ir,
            ModelVerdict::Inconclusive,
            &mut cases,
        );
    }
    for (v, &(t, old, new)) in VARIANTS.iter().enumerate() {
        let mut ir = variant(v);
        ir.model.migrations = vec![Migration {
            id: format!("rename_{old}"),
            phase: Phase::Other,
            adds: vec![format!("col:{t}.{new}")],
            removes: vec![format!("col:{t}.{old}")],
            depends_on: None,
            irreversible: None,
            transactional: true,
            provenance: vec![],
        }];
        for ver in ir.model.services[0].versions.values_mut() {
            ver.invalidates.clear();
        }
        control(
            format!("C-rename-{t}"),
            ir,
            ModelVerdict::NoModelPlan,
            &mut cases,
        );
    }
    // Locked holdout: fixed stride selection (not tuned against), stratified over families.
    let holdout: Vec<String> = cases
        .iter()
        .enumerate()
        .filter(|(i, c)| {
            if c["family"] == "A" {
                i % 5 == 2
            } else {
                i % 2 == 0
            }
        })
        .map(|(_, c)| c["id"].as_str().unwrap().to_string())
        .collect();
    let report = json!({
        "benchmark": "rolloutbench-model-v0",
        "engine": env!("CARGO_PKG_VERSION"),
        "scope": "model level only; lab-level cases are reported by the Go rehearsal suite",
        "cases": cases.len(),
        "families": {"A_supplied_orders": picked.len(), "C_controls": controls},
        "labels": {"unsafe": fp + tn, "safe": tp + fn_, "eligible_alternatives": alt_eligible},
        "metrics": {
            "false_model_pass_on_unsafe": fp,
            "missed_safe": fn_,
            "alternative_found_rate": alt_found as f64 / alt_eligible.max(1) as f64,
            "controls_correct": format!("{controls_ok}/{controls}"),
            "baseline_declared_order_false_pass": baseline_fp,
        },
        "holdout": holdout,
        "elapsed_ms": started.elapsed().as_millis(),
        "results": cases,
        "distinct_orders_all_variants": all_orders.len(),
    });
    println!("{}", serde_json::to_string_pretty(&report).unwrap());
    if fp > 0 || controls_ok != controls {
        std::process::exit(3);
    }
}
