//! Structural validation of untrusted IR before any search (bounded, explicit errors).

use crate::action::Action;
use crate::model::{IR_VERSION, Ir};
use std::collections::BTreeSet;

pub const MAX_SERVICES: usize = 64;
pub const MAX_MIGRATIONS: usize = 64;
pub const MAX_REPLICAS: u32 = 16;
pub const MAX_STATES_CAP: usize = 1_000_000;
pub const MAX_TRANSITIONS_CAP: usize = 1_000;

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
    let mut flag_names = BTreeSet::new();
    for f in &m.flags {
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
