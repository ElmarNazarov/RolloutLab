//! RL-NFR-02 measurement harness: planner p95 on a generated model with >=1k states / >=10k edges.
//! Run: `cargo test --release -p rolloutlab-planner --test nfr02_bench -- --ignored --nocapture`.
//! Set `ROLLOUTLAB_NFR02_OUT=<path>` to write the measured result as JSON and
//! `ROLLOUTLAB_NFR02_HOST=<label>` to label the host it was measured on. The 5 s p95 target
//! (RL-NFR-02) is asserted; it is specified for the reference 8 vCPU / 32 GiB host, so a result
//! measured elsewhere is recorded with its own host label and is not a reference-host claim.
//! `ROLLOUTLAB_NFR02_SAMPLES=<path>` writes the raw per-call times in run order (the first call of
//! the process is the cold one) for scripts/bench/reference-host.sh.

use rolloutlab_ir::fixtures::version;
use rolloutlab_ir::*;
use rolloutlab_planner::{Options, plan};
use std::collections::BTreeMap;
use std::time::Instant;

/// Reference model: 4 services x 4 replicas, expand + contract per service.
const REFERENCE: (usize, u32, usize) = (4, 4, 4);
const RUNS: usize = 20;
const P95_TARGET_S: f64 = 5.0;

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

/// RL-NFR-02: the reference model really has the size the requirement names (runs in CI).
#[test]
fn nfr02_reference_model_size() {
    let (s, r, m) = REFERENCE;
    let res = plan(&generated(s, r, m), &Options::default());
    assert!(
        !res.stats.truncated,
        "reference model must be explored exhaustively"
    );
    assert!(
        res.stats.states_explored >= 1_000,
        "benchmark model too small"
    );
    assert!(res.stats.edges >= 10_000, "benchmark model too small");
}

/// RL-NFR-02, RL-NFR-17: measured p95 over repeated runs, asserted against the 5 s target and
/// optionally recorded as a result file.
#[test]
#[ignore]
fn nfr02_planner_p95() {
    let (s, rep, m) = REFERENCE;
    let ir = generated(s, rep, m);
    let mut times = Vec::new();
    let mut last = None;
    for _ in 0..RUNS {
        let t = Instant::now();
        let r = plan(&ir, &Options::default());
        times.push(t.elapsed().as_secs_f64());
        last = Some(r);
    }
    let in_order = times.clone();
    times.sort_by(|a, b| a.partial_cmp(b).unwrap());
    let p95 = times[(times.len() * 95).div_ceil(100) - 1];
    let p50 = times[times.len() / 2];
    let r = last.unwrap();
    println!(
        "NFR-02 states={} edges={} candidates={} truncated={} p50={:.3}s p95={:.3}s max={:.3}s",
        r.stats.states_explored,
        r.stats.edges,
        r.candidates.len(),
        r.stats.truncated,
        p50,
        p95,
        times[times.len() - 1]
    );
    assert!(
        !r.stats.truncated,
        "reference model must be explored exhaustively"
    );
    assert!(
        r.stats.states_explored >= 1_000,
        "benchmark model too small"
    );
    assert!(r.stats.edges >= 10_000, "benchmark model too small");
    if let Ok(out) = std::env::var("ROLLOUTLAB_NFR02_SAMPLES") {
        let doc = serde_json::json!({
            "benchmark": "nfr02-planner-samples",
            "requirement": "RL-NFR-02",
            "engine": rolloutlab_planner::ENGINE_VERSION,
            "stats": {"states": r.stats.states_explored, "edges": r.stats.edges,
                      "truncated": r.stats.truncated, "candidates": r.candidates.len(),
                      "verdict": format!("{:?}", r.verdict)},
            "available_parallelism": std::thread::available_parallelism().map(|n| n.get()).unwrap_or(0),
            "samples_s": in_order,
        });
        std::fs::write(&out, serde_json::to_string_pretty(&doc).unwrap() + "\n")
            .expect("write NFR-02 samples");
    }
    if let Ok(out) = std::env::var("ROLLOUTLAB_NFR02_OUT") {
        let host = std::env::var("ROLLOUTLAB_NFR02_HOST").unwrap_or_else(|_| "unlabelled".into());
        let doc = serde_json::json!({
            "benchmark": "nfr02-planner-p95",
            "requirement": "RL-NFR-02",
            "engine": rolloutlab_planner::ENGINE_VERSION,
            "model": {"generator": "crates/planner/tests/nfr02_bench.rs::generated",
                      "services": s, "replicasPerService": rep, "contractMigrations": m},
            "stats": {"states": r.stats.states_explored, "edges": r.stats.edges,
                      "truncated": r.stats.truncated, "candidates": r.candidates.len(),
                      "verdict": format!("{:?}", r.verdict)},
            "runs": RUNS,
            "p50_s": (p50 * 1000.0).round() / 1000.0,
            "p95_s": (p95 * 1000.0).round() / 1000.0,
            "max_s": (times[times.len() - 1] * 1000.0).round() / 1000.0,
            "target_p95_s": P95_TARGET_S,
            "meets_target": p95 <= P95_TARGET_S,
            "host": {
                "label": host,
                "available_parallelism": std::thread::available_parallelism().map(|n| n.get()).unwrap_or(0),
                "os": std::env::consts::OS,
                "arch": std::env::consts::ARCH,
                "reference_host": false
            },
            "note": "Measured on the host named in host.label, not on the reference 8 vCPU / 32 GiB host; build profile release."
        });
        std::fs::write(&out, serde_json::to_string_pretty(&doc).unwrap() + "\n")
            .expect("write NFR-02 result");
    }
    assert!(
        p95 <= P95_TARGET_S,
        "RL-NFR-02: planner p95 {p95:.3}s exceeds the {P95_TARGET_S}s target"
    );
}
