//! RolloutLab transition IR (RL-FR-07).
//!
//! The IR is an *abstract* model of finite generations (versions, schema features, flag values,
//! channel classes). It is never silently equated with concrete lab observations.

pub mod action;
pub mod check;
pub mod model;
pub mod state;
pub mod validate;

pub use action::Action;
pub use check::{CheckResult, Guard, Violation, check, guards_for};
pub use model::*;
pub use state::{State, TransitionError};
pub use validate::validate;

use sha2::{Digest, Sha256};

/// Digest of the IR document in canonical JSON form.
pub fn ir_digest(ir: &Ir) -> String {
    let v = serde_json::to_value(ir).expect("ir serializes");
    let bytes = serde_json::to_vec(&v).expect("value serializes");
    format!("sha256:{}", hex::encode(Sha256::digest(&bytes)))
}

/// All actions that are syntactically applicable to this model (the approved transition catalog).
pub fn action_catalog(model: &Model) -> Vec<Action> {
    let mut v = Vec::new();
    for s in &model.services {
        if s.old_version != s.new_version && s.replicas > 0 {
            v.push(Action::Deploy(s.name.clone()));
        }
    }
    for m in &model.migrations {
        v.push(Action::Migrate(m.id.clone()));
    }
    for f in &model.flags {
        if f.initial != f.target {
            v.push(Action::Flag(f.name.clone()));
        }
    }
    for c in &model.channels {
        v.push(match c.kind {
            ChannelKind::Queue => Action::Drain(c.name.clone()),
            ChannelKind::Cache => Action::Invalidate(c.name.clone()),
        });
    }
    v
}

/// Test helpers and the canonical S1 fixture (old API reads a column the new release drops).
pub mod fixtures {
    use super::*;
    use std::collections::BTreeMap;

    pub fn version(requires: &[&str]) -> VersionSpec {
        VersionSpec {
            requires: requires.iter().map(|s| s.to_string()).collect(),
            ..Default::default()
        }
    }

    /// S1: orders.email -> orders.contact_email via expand/backfill/contract; 2 api replicas.
    pub fn s1_expand_contract() -> Ir {
        let mut versions = BTreeMap::new();
        let mut v1 = version(&["col:orders.email"]);
        v1.invalidates = vec!["backfilled:orders.contact_email".into()];
        versions.insert("v1".to_string(), v1);
        versions.insert("v2".to_string(), version(&["col:orders.contact_email"]));
        Ir {
            ir_version: IR_VERSION.into(),
            model: Model {
                services: vec![Service {
                    name: "api".into(),
                    kind: ServiceKind::Http,
                    old_version: "v1".into(),
                    new_version: "v2".into(),
                    replicas: 2,
                    max_unavailable: 0,
                    max_surge: 1,
                    versions,
                }],
                migrations: vec![
                    Migration {
                        id: "expand_orders".into(),
                        phase: Phase::Expand,
                        adds: vec!["col:orders.contact_email".into()],
                        removes: vec![],
                        depends_on: None,
                        irreversible: None,
                        transactional: true,
                        provenance: vec![],
                    },
                    Migration {
                        id: "backfill_contact_email".into(),
                        phase: Phase::Backfill,
                        adds: vec!["backfilled:orders.contact_email".into()],
                        removes: vec![],
                        depends_on: None,
                        irreversible: None,
                        transactional: false,
                        provenance: vec![],
                    },
                    Migration {
                        id: "drop_email".into(),
                        phase: Phase::Contract,
                        adds: vec![],
                        removes: vec!["col:orders.email".into()],
                        depends_on: None,
                        irreversible: None,
                        transactional: true,
                        provenance: vec![],
                    },
                ],
                flags: vec![],
                channels: vec![],
                initial_features: vec!["col:orders.email".into()],
                unknowns: vec![],
                invariants: default_invariants(),
            },
            constraints: Constraints::default(),
            budget: Budget::default(),
            seed: 10482,
            candidates: vec![],
        }
    }
}
