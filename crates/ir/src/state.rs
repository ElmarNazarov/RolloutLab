//! Canonical abstract state and the pure transition reducer.

use crate::action::Action;
use crate::model::{ChannelKind, Model};
use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, BTreeSet};
use std::fmt;

/// Abstract state. All collections are ordered, so serialization is canonical.
#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub struct State {
    /// service -> version -> replica count (only non-zero counts are stored).
    pub replicas: BTreeMap<String, BTreeMap<String, u32>>,
    pub applied: BTreeSet<String>,
    pub features: BTreeSet<String>,
    pub flags: BTreeMap<String, bool>,
    /// channel -> pending event classes (queue) or present entry shapes (cache).
    pub channels: BTreeMap<String, BTreeSet<String>>,
    /// An irreversible barrier has been crossed.
    pub barrier: bool,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum TransitionError {
    UnknownTarget(String),
    PreconditionFailed(String),
}

impl fmt::Display for TransitionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            TransitionError::UnknownTarget(s) => write!(f, "unknown target: {s}"),
            TransitionError::PreconditionFailed(s) => write!(f, "precondition failed: {s}"),
        }
    }
}

impl std::error::Error for TransitionError {}

impl State {
    pub fn initial(model: &Model) -> State {
        let mut st = State {
            replicas: BTreeMap::new(),
            applied: BTreeSet::new(),
            features: model.initial_features.iter().cloned().collect(),
            flags: model
                .flags
                .iter()
                .map(|f| (f.name.clone(), f.initial))
                .collect(),
            channels: model
                .channels
                .iter()
                .map(|c| (c.name.clone(), c.initial.iter().cloned().collect()))
                .collect(),
            barrier: false,
        };
        for s in &model.services {
            let mut m = BTreeMap::new();
            if s.replicas > 0 {
                m.insert(s.old_version.clone(), s.replicas);
            }
            st.replicas.insert(s.name.clone(), m);
        }
        st.absorb_writes(model);
        st
    }

    /// Canonical hash: sha256 over canonical JSON (sorted maps/sets).
    pub fn canonical_hash(&self) -> String {
        let bytes = serde_json::to_vec(self).expect("state serializes");
        format!("sha256:{}", hex::encode(Sha256::digest(&bytes)))
    }

    pub fn count(&self, service: &str, version: &str) -> u32 {
        self.replicas
            .get(service)
            .and_then(|m| m.get(version))
            .copied()
            .unwrap_or(0)
    }

    /// Active (service, version) pairs with at least one replica.
    pub fn active(&self) -> impl Iterator<Item = (&str, &str, u32)> {
        self.replicas.iter().flat_map(|(s, m)| {
            m.iter()
                .filter(|(_, c)| **c > 0)
                .map(move |(v, c)| (s.as_str(), v.as_str(), *c))
        })
    }

    /// Writers of active versions keep producing their shapes/classes.
    fn absorb_writes(&mut self, model: &Model) {
        let mut adds: Vec<(String, String)> = Vec::new();
        for (svc, ver, _) in self.active() {
            if let Some(spec) = model
                .services
                .iter()
                .find(|s| s.name == svc)
                .and_then(|s| s.versions.get(ver))
            {
                for (ch, shape) in &spec.writes {
                    adds.push((ch.clone(), shape.clone()));
                }
            }
        }
        for (ch, shape) in adds {
            self.channels.entry(ch).or_default().insert(shape);
        }
    }

    fn produced_by_active(&self, model: &Model, channel: &str) -> BTreeSet<String> {
        let mut out = BTreeSet::new();
        for (svc, ver, _) in self.active() {
            if let Some(spec) = model
                .services
                .iter()
                .find(|s| s.name == svc)
                .and_then(|s| s.versions.get(ver))
            {
                if let Some(shape) = spec.writes.get(channel) {
                    out.insert(shape.clone());
                }
            }
        }
        out
    }

    /// Whether every migration this one depends on is applied.
    pub fn deps_applied(&self, model: &Model, id: &str) -> Result<bool, TransitionError> {
        let idx = model
            .migrations
            .iter()
            .position(|m| m.id == id)
            .ok_or_else(|| TransitionError::UnknownTarget(format!("migration:{id}")))?;
        let m = &model.migrations[idx];
        let deps: Vec<String> = match &m.depends_on {
            Some(d) => d.clone(),
            None if idx > 0 => vec![model.migrations[idx - 1].id.clone()],
            None => vec![],
        };
        Ok(deps.iter().all(|d| self.applied.contains(d)))
    }

    /// Pure reducer. Never performs I/O.
    pub fn apply(&self, model: &Model, action: &Action) -> Result<State, TransitionError> {
        let mut next = self.clone();
        match action {
            Action::Deploy(svc) => {
                let s = model
                    .services
                    .iter()
                    .find(|s| &s.name == svc)
                    .ok_or_else(|| TransitionError::UnknownTarget(format!("service:{svc}")))?;
                let old = self.count(svc, &s.old_version);
                if old == 0 {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "{svc}: no {} replicas left",
                        s.old_version
                    )));
                }
                let m = next.replicas.entry(svc.clone()).or_default();
                if old == 1 {
                    m.remove(&s.old_version);
                } else {
                    m.insert(s.old_version.clone(), old - 1);
                }
                *m.entry(s.new_version.clone()).or_insert(0) += 1;
            }
            Action::Rollback(svc) => {
                let s = model
                    .services
                    .iter()
                    .find(|s| &s.name == svc)
                    .ok_or_else(|| TransitionError::UnknownTarget(format!("service:{svc}")))?;
                if self.count(svc, &s.new_version) == 0 {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "{svc}: nothing to roll back"
                    )));
                }
                let m = next.replicas.entry(svc.clone()).or_default();
                m.clear();
                if s.replicas > 0 {
                    m.insert(s.old_version.clone(), s.replicas);
                }
            }
            Action::Migrate(id) => {
                let mig = model
                    .migrations
                    .iter()
                    .find(|m| &m.id == id)
                    .ok_or_else(|| TransitionError::UnknownTarget(format!("migration:{id}")))?;
                if self.applied.contains(id) {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "migration {id} already applied"
                    )));
                }
                if !self.deps_applied(model, id)? {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "migration {id}: dependencies not applied"
                    )));
                }
                next.applied.insert(id.clone());
                for r in &mig.removes {
                    next.features.remove(r);
                }
                for a in &mig.adds {
                    next.features.insert(a.clone());
                }
                if mig.is_irreversible() {
                    next.barrier = true;
                }
            }
            Action::Flag(name) => {
                let f = model
                    .flags
                    .iter()
                    .find(|f| &f.name == name)
                    .ok_or_else(|| TransitionError::UnknownTarget(format!("flag:{name}")))?;
                if self.flags.get(name).copied() == Some(f.target) {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "flag {name} already at target"
                    )));
                }
                next.flags.insert(name.clone(), f.target);
            }
            Action::Drain(ch) | Action::Invalidate(ch) => {
                let c = model
                    .channels
                    .iter()
                    .find(|c| &c.name == ch)
                    .ok_or_else(|| TransitionError::UnknownTarget(format!("channel:{ch}")))?;
                let want = if matches!(action, Action::Drain(_)) {
                    ChannelKind::Queue
                } else {
                    ChannelKind::Cache
                };
                if c.kind != want {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "{ch} is not a {:?}",
                        want
                    )));
                }
                let keep = self.produced_by_active(model, ch);
                let present = self.channels.get(ch).cloned().unwrap_or_default();
                if present == keep {
                    return Err(TransitionError::PreconditionFailed(format!(
                        "{ch}: nothing to drain/invalidate"
                    )));
                }
                if c.kind == ChannelKind::Queue {
                    // Every stale class must be consumable by at least one active reader, else drain never completes.
                    for class in present.difference(&keep) {
                        let consumable = self.active().any(|(svc, ver, _)| {
                            model
                                .services
                                .iter()
                                .find(|s| s.name == svc)
                                .and_then(|s| s.versions.get(ver))
                                .and_then(|v| v.reads.get(ch))
                                .is_some_and(|acc| acc.contains(class))
                        });
                        if !consumable {
                            return Err(TransitionError::PreconditionFailed(format!(
                                "{ch}: pending class {class} has no active consumer"
                            )));
                        }
                    }
                }
                next.channels.insert(ch.clone(), keep);
            }
        }
        next.absorb_writes(model);
        Ok(next)
    }

    pub fn is_goal(&self, model: &Model) -> bool {
        model
            .services
            .iter()
            .all(|s| s.replicas == 0 || self.count(&s.name, &s.new_version) == s.replicas)
            && model
                .migrations
                .iter()
                .all(|m| self.applied.contains(&m.id))
            && model
                .flags
                .iter()
                .all(|f| self.flags.get(&f.name).copied() == Some(f.target))
    }

    /// Recovery projection: every service back on the old binary, flags reset; schema, data and
    /// already-published events/caches stay as they are (code rollback does not roll back data).
    pub fn rolled_back(&self, model: &Model) -> State {
        let mut st = self.clone();
        for s in &model.services {
            let m = st.replicas.entry(s.name.clone()).or_default();
            m.clear();
            if s.replicas > 0 {
                m.insert(s.old_version.clone(), s.replicas);
            }
        }
        for f in &model.flags {
            st.flags.insert(f.name.clone(), f.initial);
        }
        st.absorb_writes(model);
        st
    }
}
