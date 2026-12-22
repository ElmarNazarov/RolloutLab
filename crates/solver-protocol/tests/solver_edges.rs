//! RL-FR-09, RL-NFR-17: the boolean encoding follows only declared invariants, solver limits end
//! in UNKNOWN (never SAT/UNSAT), and the isolated external solver's answers are parsed strictly.

use rolloutlab_ir::fixtures::s1_expand_contract;
use rolloutlab_ir::{Flag, InvariantKind, VersionRef};
use rolloutlab_solver_protocol::*;
use std::collections::BTreeMap;

fn query(formula: Formula, fixed: &[(&str, bool)], timeout_ms: u64) -> SolverQuery {
    SolverQuery {
        protocol: PROTOCOL_VERSION.into(),
        id: "q".into(),
        formula,
        fixed: fixed.iter().map(|(k, v)| (k.to_string(), *v)).collect(),
        timeout_ms,
    }
}

#[test]
fn empty_connectives_have_their_identity_value() {
    let empty = BTreeMap::new();
    assert_eq!(Formula::And(vec![]).to_smt(), "true");
    assert_eq!(Formula::Or(vec![]).to_smt(), "false");
    assert!(Formula::And(vec![]).eval(&empty));
    assert!(!Formula::Or(vec![]).eval(&empty));
    assert_eq!(Formula::Const(false).to_smt(), "false");
    let f = Formula::Or(vec![Formula::var("a"), Formula::not(Formula::var("b"))]);
    assert_eq!(f.to_smt(), "(or |a| (not |b|))");
}

#[test]
fn smtlib_asserts_fixed_literals_with_their_polarity() {
    let q = query(
        Formula::implies(Formula::var("x"), Formula::var("y")),
        &[("x", true), ("y", false)],
        1000,
    );
    let s = to_smtlib(&q);
    assert!(s.contains("(assert |x|)\n"), "{s}");
    assert!(s.contains("(assert (not |y|))\n"), "{s}");
    assert_eq!(builtin_solve(&q).answer, SatAnswer::Unsat);
}

/// A zero deadline is reported as UNKNOWN with a timeout note, never as SAT or UNSAT.
#[test]
fn builtin_deadline_yields_unknown() {
    let q = query(Formula::var("a"), &[], 0);
    let a = builtin_solve(&q);
    assert_eq!(a.answer, SatAnswer::Unknown);
    assert_eq!(a.note.as_deref(), Some("timeout"));
    assert!(a.model.is_none());
}

#[test]
fn encoding_without_declared_invariants_is_trivially_true() {
    let mut m = s1_expand_contract().model;
    m.invariants.clear();
    assert_eq!(encode_invariants(&m), Formula::And(vec![]));
    // A model whose only invariant is the counting one (Availability) has no boolean part either.
    m.invariants = rolloutlab_ir::default_invariants()
        .into_iter()
        .filter(|i| i.kind == InvariantKind::Availability)
        .collect();
    assert_eq!(encode_invariants(&m), Formula::And(vec![]));
}

#[test]
fn flag_guard_encoding_handles_polarity_and_unswitched_flags() {
    let mut m = s1_expand_contract().model;
    m.invariants.retain(|i| i.kind == InvariantKind::FlagGuards);
    m.flags = vec![
        // Never switched: no constraint.
        Flag {
            name: "steady".into(),
            initial: true,
            target: true,
            requires: vec!["col:a".into()],
            requires_versions: vec![],
        },
        // Switched off: "on" is the negated flag variable.
        Flag {
            name: "legacy".into(),
            initial: true,
            target: false,
            requires: vec!["col:b".into()],
            requires_versions: vec![
                VersionRef {
                    service: "api".into(),
                    version: "v2".into(),
                },
                VersionRef {
                    service: "ghost".into(),
                    version: "v1".into(),
                },
            ],
        },
    ];
    let f = encode_invariants(&m);
    let legacy_off = Formula::not(Formula::var(flag_var("legacy")));
    assert_eq!(
        f,
        Formula::And(vec![
            Formula::implies(legacy_off.clone(), Formula::var(feat_var("col:b"))),
            Formula::implies(
                legacy_off,
                Formula::not(Formula::var(active_var("api", "v1")))
            ),
        ])
    );
    // Flag still on (initial): the guard is vacuous.
    let mut a = BTreeMap::new();
    a.insert(flag_var("legacy"), true);
    a.insert(active_var("api", "v1"), true);
    assert!(f.eval(&a));
    // Switched off while api@v1 runs and col:b is absent: violated.
    a.insert(flag_var("legacy"), false);
    assert!(!f.eval(&a));
}

#[test]
fn external_answers_are_returned_and_fallback_is_only_for_unavailable_solvers() {
    let q = query(Formula::var("a"), &[], 1000);
    let x = ExternalSolver {
        binary: "/nonexistent/z3".into(),
        memory_mb: 64,
    };
    let direct = x.solve(&q);
    assert_eq!(direct.answer, SatAnswer::Unknown);
    assert!(direct.note.unwrap().starts_with("solver unavailable"));
    assert_eq!(solve(&q, None).engine, "builtin-exhaustive");
}

/// The external solver runs a fixed argv with the SMT-LIB script on stdin only; its first output
/// line is the answer. Anything else (no output, garbage, timeout) is UNKNOWN, and such an
/// answer from a solver that *did* run is not silently replaced by the built-in solver.
#[cfg(unix)]
#[test]
fn external_solver_protocol_with_fake_binaries() {
    use std::os::unix::fs::PermissionsExt;
    let dir = std::env::temp_dir().join(format!("rl-fake-solver-{}", std::process::id()));
    std::fs::create_dir_all(&dir).unwrap();
    let scripts = [
        ("sat", "#!/bin/sh\n/bin/cat >/dev/null\necho sat\n"),
        ("unsat", "#!/bin/sh\n/bin/cat >/dev/null\necho ' unsat '\n"),
        (
            "garbage",
            "#!/bin/sh\n/bin/cat >/dev/null\necho '(error \"x\")'\n",
        ),
        ("silent", "#!/bin/sh\n/bin/cat >/dev/null\n"),
        ("hang", "#!/bin/sh\nexec /bin/sleep 30\n"),
    ];
    // Write and close every script before spawning any of them (avoids ETXTBSY).
    for (name, body) in scripts {
        let p = dir.join(name);
        std::fs::write(&p, body).unwrap();
        std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o755)).unwrap();
    }
    let fake = |name: &str| ExternalSolver {
        binary: dir.join(name).to_string_lossy().into_owned(),
        memory_mb: 64,
    };
    let q = query(Formula::var("a"), &[], 1000);

    let a = solve(&q, Some(&fake("sat")));
    assert_eq!(a.answer, SatAnswer::Sat);
    assert!(a.engine.starts_with("external:"), "{}", a.engine);
    assert_eq!(solve(&q, Some(&fake("unsat"))).answer, SatAnswer::Unsat);

    let g = solve(&q, Some(&fake("garbage")));
    assert_eq!(g.answer, SatAnswer::Unknown);
    assert!(
        g.engine.starts_with("external:"),
        "no fallback for a solver that ran"
    );
    assert_eq!(g.note.as_deref(), Some("(error \"x\")"));

    let s = solve(&q, Some(&fake("silent")));
    assert_eq!(s.answer, SatAnswer::Unknown);
    assert!(s.note.is_none());
    assert!(s.engine.starts_with("external:"));

    let h = fake("hang").solve(&query(Formula::var("a"), &[], 0));
    assert_eq!(h.answer, SatAnswer::Unknown);
    assert_eq!(h.note.as_deref(), Some("timeout"));

    let _ = std::fs::remove_dir_all(&dir);
}
