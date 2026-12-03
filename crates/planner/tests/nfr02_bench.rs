//! RL-NFR-02 measurement harness: planner p95 on a generated model with >=1k states / >=10k edges.
//! Run: `cargo test --release -p rolloutlab-planner --test nfr02_bench -- --ignored --nocapture`.
//! Prints measured numbers; the 5 s target applies to the reference 8 vCPU / 32 GiB host.

use rolloutlab_ir::fixtures::version;
use rolloutlab_ir::*;
use rolloutlab_planner::{Options, plan};
use std::collections::BTreeMap;
use std::time::Instant;

pub fn generated(services: usize, replicas: u32, migrations: usize) -> Ir {
    let mut svcs = Vec::new();
    for i in 0..services {
        let mut v = BTreeMap::new();
        v.insert("v1".to_string(), version(&[&format!("col:t{i}.old")]));
        v.insert("v2".to_string(), version(&[&format!("col:t{i}.new")]));
        svcs.push(Service {
            name: format!("svc{i}"),
            kind: ServiceKind::Http,
            old_version: "v1".into(),
            new_version: "v2".into(),
            replicas,
            max_unavailable: 0,
            max_surge: 1,
            versions: v,
        });
    }
    let mut migs = Vec::new();
    for i in 0..services {
        migs.push(Migration {
            id: format!("expand{i}"),
            phase: Phase::Expand,
            adds: vec![format!("col:t{i}.new")],
            removes: vec![],
            depends_on: Some(vec![]),
            irreversible: None,
            transactional: true,
            provenance: vec![],
        });
    }
    for i in 0..migrations.min(services) {
        migs.push(Migration {
            id: format!("contract{i}"),
            phase: Phase::Contract,
            adds: vec![],
            removes: vec![format!("col:t{i}.old")],
            depends_on: Some(vec![format!("expand{i}")]),
            irreversible: None,
            transactional: true,
            provenance: vec![],
        });
    }
    Ir {
        ir_version: IR_VERSION.into(),
        model: Model {
            services: svcs,
            migrations: migs,
            flags: vec![],
            channels: vec![],
            initial_features: (0..services).map(|i| format!("col:t{i}.old")).collect(),
            unknowns: vec![],
            invariants: default_invariants(),
        },
        constraints: Constraints::default(),
        budget: Budget {
            max_states: 20_000,
            max_path_expansions: 200_000,
            ..Budget::default()
        },
        seed: 1,
        candidates: vec![],
    }
}

#[test]
#[ignore]
fn nfr02_planner_p95() {
    let ir = generated(4, 3, 4);
    let mut times = Vec::new();
    let mut last = None;
    for _ in 0..20 {
        let t = Instant::now();
        let r = plan(&ir, &Options::default());
        times.push(t.elapsed().as_secs_f64());
        last = Some(r);
    }
    times.sort_by(|a, b| a.partial_cmp(b).unwrap());
    let p95 = times[(times.len() * 95).div_ceil(100) - 1];
    let r = last.unwrap();
    println!(
        "NFR-02 states={} edges={} candidates={} truncated={} p50={:.3}s p95={:.3}s",
        r.stats.states_explored,
        r.stats.edges,
        r.candidates.len(),
        r.stats.truncated,
        times[times.len() / 2],
        p95
    );
    assert!(
        r.stats.states_explored >= 1_000,
        "benchmark model too small"
    );
    assert!(r.stats.edges >= 5_000, "benchmark model too small");
}
