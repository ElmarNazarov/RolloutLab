//! Structural validation of untrusted IR before any search (bounded, explicit errors).

use crate::action::Action;
use crate::model::{IR_VERSION, Ir};
use std::collections::BTreeSet;

// The caps below and `ident_ok` are mirrored in schemas/ir/ir.v1.schema.json; drift is caught by
// crates/ir/tests/schema_caps.rs and internal/compiler/schema_test.go (which parses the
// `pub const MAX_X: usize|u32 = N;` lines here, so keep that shape).
pub const MAX_SERVICES: usize = 64;
pub const MAX_MIGRATIONS: usize = 64;
pub const MAX_REPLICAS: u32 = 16;
pub const MAX_STATES_CAP: usize = 1_000_000;
pub const MAX_TRANSITIONS_CAP: usize = 1_000;
/// Untrusted-input bounds (RL-NFR-01): every explored state clones flags/channels, and every
/// supplied candidate is replayed and ddmin-reduced, so these collections must be bounded.
pub const MAX_FLAGS: usize = 64;
pub const MAX_CHANNELS: usize = 64;
pub const MAX_VERSIONS_PER_SERVICE: usize = 8;
pub const MAX_UNKNOWNS: usize = 1_024;
pub const MAX_INVARIANTS: usize = 64;
pub const MAX_CANDIDATES: usize = 64;
pub const MAX_PATH_EXPANSIONS_CAP: usize = 10_000_000;

fn ident_ok(s: &str) -> bool {
    !s.is_empty()
        && s.len() <= 128
        && s.chars()
            .all(|c| c.is_ascii_alphanumeric() || "-_.".contains(c))
}

/// Returns all validation errors (empty = valid).
pub fn validate(ir: &Ir) -> Vec<String> {
    let mut e = Vec::new();
    if ir.ir_version != IR_VERSION {
        e.push(format!(
            "irVersion must be {IR_VERSION}, got {}",
            ir.ir_version
        ));
    }
    let m = &ir.model;
    if m.services.is_empty() {
        e.push("model.services must not be empty".into());
    }
    if m.services.len() > MAX_SERVICES {
        e.push(format!("too many services (max {MAX_SERVICES})"));
    }
    if m.migrations.len() > MAX_MIGRATIONS {
        e.push(format!("too many migrations (max {MAX_MIGRATIONS})"));
    }
    let mut names = BTreeSet::new();
    for s in &m.services {
        if !ident_ok(&s.name) {
            e.push(format!("invalid service name {:?}", s.name));
        }
        if !names.insert(s.name.clone()) {
            e.push(format!("duplicate service {}", s.name));
        }
        if s.replicas > MAX_REPLICAS {
            e.push(format!(
                "{}: replicas {} exceeds cap {MAX_REPLICAS}",
                s.name, s.replicas
            ));
        }
        if s.max_unavailable > s.replicas {
            e.push(format!("{}: maxUnavailable > replicas", s.name));
        }
        if s.old_version == s.new_version {
            // allowed: service unchanged; deploy action is then a no-op excluded by planner
        }
        for v in [&s.old_version, &s.new_version] {
            if !s.versions.contains_key(v) {
                e.push(format!("{}: version {v} has no spec", s.name));
            }
        }
        if s.versions.len() > MAX_VERSIONS_PER_SERVICE {
            e.push(format!(
                "{}: too many versions (max {MAX_VERSIONS_PER_SERVICE})",
                s.name
            ));
        }
        for v in s.versions.keys() {
            if !ident_ok(v) {
                e.push(format!("{}: invalid version label {v:?}", s.name));
            }
        }
    }
    if m.flags.len() > MAX_FLAGS {
        e.push(format!("too many flags (max {MAX_FLAGS})"));
    }
    if m.channels.len() > MAX_CHANNELS {
        e.push(format!("too many channels (max {MAX_CHANNELS})"));
    }
    if m.unknowns.len() > MAX_UNKNOWNS {
        e.push(format!("too many unknowns (max {MAX_UNKNOWNS})"));
    }
    if m.invariants.len() > MAX_INVARIANTS {
        e.push(format!("too many invariants (max {MAX_INVARIANTS})"));
    }
    if ir.candidates.len() > MAX_CANDIDATES {
        e.push(format!("too many candidates (max {MAX_CANDIDATES})"));
    }
    for c in &m.channels {
        if !ident_ok(&c.name) {
            e.push(format!("invalid channel name {:?}", c.name));
        }
    }
    let channels: BTreeSet<_> = m.channels.iter().map(|c| c.name.clone()).collect();
    if channels.len() != m.channels.len() {
        e.push("duplicate channel names".into());
    }
    for s in &m.services {
        for (v, spec) in &s.versions {
            for ch in spec.writes.keys().chain(spec.reads.keys()) {
                if !channels.contains(ch) {
                    e.push(format!("{}@{v} references undeclared channel {ch}", s.name));
                }
            }
        }
    }
    let mut mig_ids = BTreeSet::new();
    for mg in &m.migrations {
        if !ident_ok(&mg.id) {
            e.push(format!("invalid migration id {:?}", mg.id));
        }
        if !mig_ids.insert(mg.id.clone()) {
            e.push(format!("duplicate migration {}", mg.id));
        }
        if mg.irreversible == Some(false) && !mg.removes.is_empty() {
            e.push(format!(
                "migration {} removes features and cannot be declared irreversible: false",
                mg.id
            ));
        }
    }
    for mg in &m.migrations {
        for d in mg.depends_on.iter().flatten() {
            if !mig_ids.contains(d) {
                e.push(format!("migration {} depends on unknown {d}", mg.id));
            }
            if d == &mg.id {
                e.push(format!("migration {} depends on itself", mg.id));
            }
        }
    }
    if let Some(cycle) = dependency_cycle(m) {
        e.push(format!(
            "migration dependency cycle: {}",
            cycle.join(" -> ")
        ));
    }
    let mut flag_names = BTreeSet::new();
    for f in &m.flags {
        if !ident_ok(&f.name) {
            e.push(format!("invalid flag name {:?}", f.name));
        }
        if !flag_names.insert(f.name.clone()) {
            e.push(format!("duplicate flag {}", f.name));
        }
        for vr in &f.requires_versions {
            if !m
                .services
                .iter()
                .any(|s| s.name == vr.service && s.versions.contains_key(&vr.version))
            {
                e.push(format!(
                    "flag {} requires unknown {}@{}",
                    f.name, vr.service, vr.version
                ));
            }
        }
    }
    let ids: BTreeSet<_> = m.invariants.iter().map(|i| i.id.clone()).collect();
    if ids.len() != m.invariants.len() {
        e.push("duplicate invariant ids".into());
    }
    let b = &ir.budget;
    if b.max_states == 0 || b.max_states > MAX_STATES_CAP {
        e.push(format!("budget.maxStates must be in 1..={MAX_STATES_CAP}"));
    }
    if b.max_transitions == 0 || b.max_transitions > MAX_TRANSITIONS_CAP {
        e.push(format!(
            "budget.maxTransitions must be in 1..={MAX_TRANSITIONS_CAP}"
        ));
    }
    if b.max_plans == 0 || b.max_plans > 200 {
        e.push("budget.maxPlans must be in 1..=200".into());
    }
    if b.max_path_expansions == 0 || b.max_path_expansions > MAX_PATH_EXPANSIONS_CAP {
        e.push(format!(
            "budget.maxPathExpansions must be in 1..={MAX_PATH_EXPANSIONS_CAP}"
        ));
    }
    for pair in &ir.constraints.order_before {
        for a in pair {
            if a.parse::<Action>().is_err() {
                e.push(format!("constraints.orderBefore has invalid action {a:?}"));
            }
        }
    }
    for a in &ir.constraints.forbid {
        if a.parse::<Action>().is_err() {
            e.push(format!("constraints.forbid has invalid action {a:?}"));
        }
    }
    for c in &ir.candidates {
        if c.actions.len() > b.max_transitions {
            e.push(format!("candidate {} exceeds maxTransitions", c.id));
        }
        for a in &c.actions {
            if a.parse::<Action>().is_err() {
                e.push(format!("candidate {} has invalid action {a:?}", c.id));
            }
        }
    }
    e
}

/// Dependency edges of a migration: explicit `dependsOn`, or the previous migration in
/// declaration order when `dependsOn` is absent (same rule as `State::deps_applied`).
fn deps_of(m: &crate::model::Model, idx: usize) -> Vec<usize> {
    let pos = |id: &str| m.migrations.iter().position(|x| x.id == id);
    match &m.migrations[idx].depends_on {
        Some(d) => d.iter().filter_map(|x| pos(x)).collect(),
        None if idx > 0 => vec![idx - 1],
        None => vec![],
    }
}

/// Returns one dependency cycle (as migration ids, first id repeated at the end), if any.
fn dependency_cycle(m: &crate::model::Model) -> Option<Vec<String>> {
    // 0 = unvisited, 1 = on stack, 2 = done. Iterative DFS (bounded by MAX_MIGRATIONS anyway).
    let n = m.migrations.len();
    let mut color = vec![0u8; n];
    for start in 0..n {
        if color[start] != 0 {
            continue;
        }
        let mut stack: Vec<(usize, Vec<usize>)> = vec![(start, deps_of(m, start))];
        color[start] = 1;
        while let Some((node, rest)) = stack.last_mut() {
            let node = *node;
            match rest.pop() {
                Some(next) if color[next] == 1 => {
                    let from = stack.iter().position(|(x, _)| *x == next).unwrap_or(0);
                    let mut ids: Vec<String> = stack[from..]
                        .iter()
                        .map(|(x, _)| m.migrations[*x].id.clone())
                        .collect();
                    ids.push(m.migrations[next].id.clone());
                    return Some(ids);
                }
                Some(next) if color[next] == 0 => {
                    color[next] = 1;
                    stack.push((next, deps_of(m, next)));
                }
                Some(_) => {}
                None => {
                    color[node] = 2;
                    stack.pop();
                }
            }
        }
    }
    None
}
