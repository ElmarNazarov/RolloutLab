//! Finite constraint encoding of RolloutLab invariants, SMT-LIB2 emission, a bounded built-in
//! finite-domain solver, and an *isolated* external solver helper (Z3 subprocess with time and
//! memory limits, no network, no shell). Solver answers are model facts, never runtime evidence.

use rolloutlab_ir::{InvariantKind, Model, State};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};
use std::io::{Read, Write};
use std::process::{Command, Stdio};
use std::time::{Duration, Instant};

pub const PROTOCOL_VERSION: &str = "rolloutlab.io/solver/v1";

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq, PartialOrd, Ord)]
#[serde(rename_all = "camelCase", tag = "op", content = "args")]
pub enum Formula {
    Const(bool),
    Var(String),
    Not(Box<Formula>),
    And(Vec<Formula>),
    Or(Vec<Formula>),
    Implies(Box<Formula>, Box<Formula>),
}

impl Formula {
    pub fn var(s: impl Into<String>) -> Formula {
        Formula::Var(s.into())
    }
    #[allow(clippy::should_implement_trait)]
    pub fn not(f: Formula) -> Formula {
        Formula::Not(Box::new(f))
    }
    pub fn implies(a: Formula, b: Formula) -> Formula {
        Formula::Implies(Box::new(a), Box::new(b))
    }

    pub fn vars(&self, out: &mut BTreeSet<String>) {
        match self {
            Formula::Const(_) => {}
            Formula::Var(v) => {
                out.insert(v.clone());
            }
            Formula::Not(f) => f.vars(out),
            Formula::And(fs) | Formula::Or(fs) => fs.iter().for_each(|f| f.vars(out)),
            Formula::Implies(a, b) => {
                a.vars(out);
                b.vars(out);
            }
        }
    }

    /// Evaluate under a total assignment; unassigned variables are false.
    pub fn eval(&self, a: &BTreeMap<String, bool>) -> bool {
        match self {
            Formula::Const(b) => *b,
            Formula::Var(v) => a.get(v).copied().unwrap_or(false),
            Formula::Not(f) => !f.eval(a),
            Formula::And(fs) => fs.iter().all(|f| f.eval(a)),
            Formula::Or(fs) => fs.iter().any(|f| f.eval(a)),
            Formula::Implies(x, y) => !x.eval(a) || y.eval(a),
        }
    }

    pub fn to_smt(&self) -> String {
        match self {
            Formula::Const(true) => "true".into(),
            Formula::Const(false) => "false".into(),
            Formula::Var(v) => smt_symbol(v),
            Formula::Not(f) => format!("(not {})", f.to_smt()),
            Formula::And(fs) if fs.is_empty() => "true".into(),
            Formula::Or(fs) if fs.is_empty() => "false".into(),
            Formula::And(fs) => format!(
                "(and {})",
                fs.iter().map(|f| f.to_smt()).collect::<Vec<_>>().join(" ")
            ),
            Formula::Or(fs) => format!(
                "(or {})",
                fs.iter().map(|f| f.to_smt()).collect::<Vec<_>>().join(" ")
            ),
            Formula::Implies(a, b) => format!("(=> {} {})", a.to_smt(), b.to_smt()),
        }
    }
}

/// Quoted SMT-LIB symbol. `|` and `\` are not allowed inside quoted symbols, so the name is
/// percent-encoded (`%`, `|`, `\` and every non-printable or non-ASCII byte become `%XX`). The
/// encoding is injective: distinct model variables never share a solver constant (RL-FR-09).
pub fn smt_symbol(v: &str) -> String {
    let mut out = String::with_capacity(v.len() + 2);
    out.push('|');
    for b in v.bytes() {
        if b == b'%' || b == b'|' || b == b'\\' || !(0x20..=0x7e).contains(&b) {
            out.push_str(&format!("%{b:02X}"));
        } else {
            out.push(b as char);
        }
    }
    out.push('|');
    out
}

pub fn active_var(svc: &str, ver: &str) -> String {
    format!("active:{svc}@{ver}")
}
pub fn feat_var(f: &str) -> String {
    format!("feat:{f}")
}
pub fn flag_var(f: &str) -> String {
    format!("flag:{f}")
}
/// Channel/class pair; the channel is length-prefixed so `(q:x, y)` and `(q, x:y)` differ.
pub fn chan_var(c: &str, class: &str) -> String {
    format!("chan:{}:{c}:{class}", c.len())
}

/// Boolean encoding of the declared invariants (all except Availability, which is a counting
/// constraint checked by the reducer; this limitation is reported as part of the proof scope).
pub fn encode_invariants(model: &Model) -> Formula {
    let has = |k: InvariantKind| model.invariants.iter().any(|i| i.kind == k);
    let mut parts = Vec::new();
    for s in &model.services {
        for (ver, spec) in &s.versions {
            let act = Formula::var(active_var(&s.name, ver));
            if has(InvariantKind::SchemaCompat) {
                for r in &spec.requires {
                    parts.push(Formula::implies(act.clone(), Formula::var(feat_var(r))));
                }
                for f in &spec.forbids {
                    parts.push(Formula::implies(
                        act.clone(),
                        Formula::not(Formula::var(feat_var(f))),
                    ));
                }
            }
            if has(InvariantKind::DataCompleteness) {
                for f in &spec.invalidates {
                    parts.push(Formula::implies(
                        act.clone(),
                        Formula::not(Formula::var(feat_var(f))),
                    ));
                }
            }
            if has(InvariantKind::ChannelCompat) {
                for (ch, accepted) in &spec.reads {
                    for class in channel_universe(model, ch) {
                        if !accepted.contains(&class) {
                            parts.push(Formula::implies(
                                act.clone(),
                                Formula::not(Formula::var(chan_var(ch, &class))),
                            ));
                        }
                    }
                }
            }
        }
    }
    if has(InvariantKind::FlagGuards) {
        for f in &model.flags {
            if f.initial == f.target {
                continue;
            }
            let on = if f.target {
                Formula::var(flag_var(&f.name))
            } else {
                Formula::not(Formula::var(flag_var(&f.name)))
            };
            for r in &f.requires {
                parts.push(Formula::implies(on.clone(), Formula::var(feat_var(r))));
            }
            for vr in &f.requires_versions {
                if let Some(s) = model.services.iter().find(|s| s.name == vr.service) {
                    for ver in s.versions.keys().filter(|v| **v != vr.version) {
                        parts.push(Formula::implies(
                            on.clone(),
                            Formula::not(Formula::var(active_var(&s.name, ver))),
                        ));
                    }
                }
            }
        }
    }
    Formula::And(parts)
}

/// All classes/shapes that can ever appear on a channel.
pub fn channel_universe(model: &Model, ch: &str) -> BTreeSet<String> {
    let mut u: BTreeSet<String> = model
        .channels
        .iter()
        .filter(|c| c.name == ch)
        .flat_map(|c| c.initial.iter().cloned())
        .collect();
    for s in &model.services {
        for spec in s.versions.values() {
            if let Some(w) = spec.writes.get(ch) {
                u.insert(w.clone());
            }
            if let Some(r) = spec.reads.get(ch) {
                u.extend(r.iter().cloned());
            }
        }
    }
    u
}

/// Concrete assignment for an abstract state.
pub fn assignment(model: &Model, st: &State) -> BTreeMap<String, bool> {
    let mut a = BTreeMap::new();
    for s in &model.services {
        for ver in s.versions.keys() {
            a.insert(active_var(&s.name, ver), st.count(&s.name, ver) > 0);
        }
    }
    for f in &st.features {
        a.insert(feat_var(f), true);
    }
    for (f, v) in &st.flags {
        a.insert(flag_var(f), *v);
    }
    for (c, classes) in &st.channels {
        for class in classes {
            a.insert(chan_var(c, class), true);
        }
    }
    a
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum SatAnswer {
    Sat,
    Unsat,
    /// Solver gave up, timed out, or the bounded built-in solver exceeded its variable cap.
    Unknown,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct SolverQuery {
    pub protocol: String,
    pub id: String,
    pub formula: Formula,
    /// Variables fixed by the query (the rest are free).
    #[serde(default)]
    pub fixed: BTreeMap<String, bool>,
    pub timeout_ms: u64,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct SolverAnswer {
    pub id: String,
    pub answer: SatAnswer,
    pub engine: String,
    pub elapsed_ms: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub model: Option<BTreeMap<String, bool>>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub note: Option<String>,
}

/// Maximum number of free variables the built-in exhaustive solver will enumerate.
pub const BUILTIN_MAX_FREE_VARS: usize = 22;

/// Exhaustive finite-domain solver: exact for small queries, UNKNOWN above the cap or deadline.
pub fn builtin_solve(q: &SolverQuery) -> SolverAnswer {
    let start = Instant::now();
    let deadline = Duration::from_millis(q.timeout_ms);
    let mut vars = BTreeSet::new();
    q.formula.vars(&mut vars);
    let free: Vec<String> = vars
        .into_iter()
        .filter(|v| !q.fixed.contains_key(v))
        .collect();
    let done = |answer, model, note: Option<String>| SolverAnswer {
        id: q.id.clone(),
        answer,
        engine: "builtin-exhaustive".into(),
        elapsed_ms: start.elapsed().as_millis() as u64,
        model,
        note,
    };
    if free.len() > BUILTIN_MAX_FREE_VARS {
        return done(
            SatAnswer::Unknown,
            None,
            Some(format!("{} free vars exceeds cap", free.len())),
        );
    }
    let mut a = q.fixed.clone();
    for bits in 0u64..(1u64 << free.len()) {
        if bits & 0xfff == 0 && start.elapsed() > deadline {
            return done(SatAnswer::Unknown, None, Some("timeout".into()));
        }
        for (i, v) in free.iter().enumerate() {
            a.insert(v.clone(), bits >> i & 1 == 1);
        }
        if q.formula.eval(&a) {
            return done(SatAnswer::Sat, Some(a), None);
        }
    }
    done(SatAnswer::Unsat, None, None)
}

/// SMT-LIB2 script for a query.
pub fn to_smtlib(q: &SolverQuery) -> String {
    let mut vars = BTreeSet::new();
    q.formula.vars(&mut vars);
    vars.extend(q.fixed.keys().cloned());
    let mut s = String::from("(set-logic QF_UF)\n");
    for v in &vars {
        s.push_str(&format!("(declare-const {} Bool)\n", smt_symbol(v)));
    }
    s.push_str(&format!("(assert {})\n", q.formula.to_smt()));
    for (v, b) in &q.fixed {
        let lit = if *b {
            smt_symbol(v)
        } else {
            format!("(not {})", smt_symbol(v))
        };
        s.push_str(&format!("(assert {lit})\n"));
    }
    s.push_str("(check-sat)\n(exit)\n");
    s
}

/// Isolated external solver: fixed argv (no shell), stdin script only, wall-clock and memory
/// limits, killed on deadline. Network access is not granted by this helper (and Z3 needs none).
pub struct ExternalSolver {
    pub binary: String,
    pub memory_mb: u64,
}

impl ExternalSolver {
    pub fn solve(&self, q: &SolverQuery) -> SolverAnswer {
        let start = Instant::now();
        let secs = q.timeout_ms.div_ceil(1000).max(1);
        let mk = |answer, note: Option<String>| SolverAnswer {
            id: q.id.clone(),
            answer,
            engine: format!("external:{}", self.binary),
            elapsed_ms: start.elapsed().as_millis() as u64,
            model: None,
            note,
        };
        let child = Command::new(&self.binary)
            .args([
                "-in",
                "-smt2",
                &format!("-T:{secs}"),
                &format!("-memory:{}", self.memory_mb),
            ])
            .stdin(Stdio::piped())
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .env_clear()
            .spawn();
        let mut child = match child {
            Ok(c) => c,
            Err(e) => return mk(SatAnswer::Unknown, Some(format!("solver unavailable: {e}"))),
        };
        if let Some(mut stdin) = child.stdin.take() {
            let _ = stdin.write_all(to_smtlib(q).as_bytes());
        }
        let deadline = Duration::from_millis(q.timeout_ms + 500);
        loop {
            match child.try_wait() {
                Ok(Some(_)) => break,
                Ok(None) if start.elapsed() > deadline => {
                    let _ = child.kill();
                    let _ = child.wait();
                    return mk(SatAnswer::Unknown, Some("timeout".into()));
                }
                Ok(None) => std::thread::sleep(Duration::from_millis(5)),
                Err(e) => return mk(SatAnswer::Unknown, Some(e.to_string())),
            }
        }
        let mut out = String::new();
        if let Some(mut so) = child.stdout.take() {
            let _ = so.read_to_string(&mut out);
        }
        match out.lines().next().map(str::trim) {
            Some("sat") => mk(SatAnswer::Sat, None),
            Some("unsat") => mk(SatAnswer::Unsat, None),
            other => mk(SatAnswer::Unknown, other.map(|s| s.to_string())),
        }
    }
}

/// Solve with the external solver when configured, otherwise the bounded built-in solver.
pub fn solve(q: &SolverQuery, external: Option<&ExternalSolver>) -> SolverAnswer {
    match external {
        Some(x) => {
            let a = x.solve(q);
            if a.answer == SatAnswer::Unknown
                && a.note
                    .as_deref()
                    .is_some_and(|n| n.starts_with("solver unavailable"))
            {
                builtin_solve(q)
            } else {
                a
            }
        }
        None => builtin_solve(q),
    }
}

/// Can `old` and `new` versions of `svc` be active simultaneously under some schema/flag/channel
/// configuration? UNSAT means no rolling (mixed-version) window exists for that service.
pub fn mixed_window_query(model: &Model, svc: &str, timeout_ms: u64) -> Option<SolverQuery> {
    let s = model.services.iter().find(|s| s.name == svc)?;
    let mut fixed = BTreeMap::new();
    fixed.insert(active_var(svc, &s.old_version), true);
    fixed.insert(active_var(svc, &s.new_version), true);
    Some(SolverQuery {
        protocol: PROTOCOL_VERSION.into(),
        id: format!("mixed-window:{svc}"),
        formula: encode_invariants(model),
        fixed,
        timeout_ms,
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use rolloutlab_ir::fixtures::s1_expand_contract;

    /// RL-FR-09: distinct model variables never share an SMT symbol.
    #[test]
    fn variable_names_are_injective() {
        assert_ne!(smt_symbol("feat:a|b"), smt_symbol("feat:a_b"));
        assert_ne!(smt_symbol("feat:a\\b"), smt_symbol("feat:a_b"));
        assert_ne!(smt_symbol("feat:a%7Cb"), smt_symbol("feat:a|b"));
        assert_ne!(chan_var("q:x", "y"), chan_var("q", "x:y"));
        for v in ["feat:a|b", "x\\y", "plain", "%", "\u{e9}\n"] {
            let s = smt_symbol(v);
            let inner = &s[1..s.len() - 1];
            assert!(s.starts_with('|') && s.ends_with('|'));
            assert!(!inner.contains('|') && !inner.contains('\\'), "{s}");
            assert!(inner.chars().all(|c| (' '..='~').contains(&c)), "{s}");
        }
    }

    #[test]
    fn smtlib_is_well_formed() {
        let m = s1_expand_contract().model;
        let q = mixed_window_query(&m, "api", 1000).unwrap();
        let s = to_smtlib(&q);
        assert!(s.contains("(check-sat)"));
        assert_eq!(s.matches('(').count(), s.matches(')').count());
    }

    #[test]
    fn mixed_window_exists_for_expand_contract() {
        let m = s1_expand_contract().model;
        let a = builtin_solve(&mixed_window_query(&m, "api", 1000).unwrap());
        assert_eq!(a.answer, SatAnswer::Sat);
    }

    #[test]
    fn mixed_window_absent_when_versions_conflict() {
        let mut m = s1_expand_contract().model;
        // v2 forbids the column v1 requires: no configuration lets both run.
        m.services[0]
            .versions
            .get_mut("v2")
            .unwrap()
            .forbids
            .push("col:orders.email".into());
        let a = builtin_solve(&mixed_window_query(&m, "api", 1000).unwrap());
        assert_eq!(a.answer, SatAnswer::Unsat);
    }

    #[test]
    fn missing_external_solver_falls_back_to_builtin() {
        let m = s1_expand_contract().model;
        let q = mixed_window_query(&m, "api", 500).unwrap();
        let x = ExternalSolver {
            binary: "/nonexistent/z3".into(),
            memory_mb: 64,
        };
        let a = solve(&q, Some(&x));
        assert_eq!(a.engine, "builtin-exhaustive");
        assert_eq!(a.answer, SatAnswer::Sat);
    }

    #[test]
    fn builtin_reports_unknown_above_cap() {
        let vars: Vec<Formula> = (0..30).map(|i| Formula::var(format!("v{i}"))).collect();
        let q = SolverQuery {
            protocol: PROTOCOL_VERSION.into(),
            id: "big".into(),
            formula: Formula::And(vars),
            fixed: BTreeMap::new(),
            timeout_ms: 100,
        };
        assert_eq!(builtin_solve(&q).answer, SatAnswer::Unknown);
    }
}
