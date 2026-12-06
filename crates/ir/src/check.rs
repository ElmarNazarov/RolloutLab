//! Invariant evaluation over abstract states and guard derivation for actions.

use crate::action::Action;
use crate::model::{ChannelKind, InvariantKind, Model, VersionSpec};
use crate::state::State;
use serde::{Deserialize, Serialize};
use std::collections::BTreeSet;

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub struct Violation {
    pub invariant: String,
    pub kind: InvariantKind,
    pub subject: String,
    pub detail: String,
}

#[derive(Serialize, Deserialize, Clone, Debug, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct CheckResult {
    pub violations: Vec<Violation>,
    /// Subjects of `Model::unknowns` that are live in this state.
    pub unknowns: Vec<String>,
}

impl CheckResult {
    pub fn is_safe(&self) -> bool {
        self.violations.is_empty() && self.unknowns.is_empty()
    }
}

pub fn version_spec<'a>(model: &'a Model, svc: &str, ver: &str) -> Option<&'a VersionSpec> {
    model
        .services
        .iter()
        .find(|s| s.name == svc)
        .and_then(|s| s.versions.get(ver))
}

fn inv_id(model: &Model, kind: InvariantKind) -> Option<String> {
    model
        .invariants
        .iter()
        .find(|i| i.kind == kind)
        .map(|i| i.id.clone())
}

/// Version-level schema problems (requires missing / forbids present).
fn schema_problems(spec: &VersionSpec, features: &BTreeSet<String>) -> Vec<String> {
    let mut out = Vec::new();
    for r in &spec.requires {
        if !features.contains(r) {
            out.push(format!("requires {r} which is absent"));
        }
    }
    for f in &spec.forbids {
        if features.contains(f) {
            out.push(format!("is incompatible with present {f}"));
        }
    }
    out
}

/// Evaluate every declared invariant on a state. Deterministic ordering of results.
pub fn check(model: &Model, st: &State) -> CheckResult {
    let mut res = CheckResult::default();

    // Unknown facts that are live in this state. A subject naming an entity the model does not
    // declare (or a version label no replica can ever run) can never be ruled out by the model,
    // so it is conservatively live in every state (RL-FR-10): it must never be dropped silently.
    for u in &model.unknowns {
        let live = if let Some(rest) = u.subject.strip_prefix("service:") {
            let (name, ver) = match rest.split_once('@') {
                Some((s, v)) => (s, Some(v)),
                None => (rest, None),
            };
            match (model.services.iter().find(|s| s.name == name), ver) {
                (None, _) => true,
                (Some(s), Some(v)) if v != s.old_version && v != s.new_version => true,
                (Some(_), Some(v)) => st.count(name, v) > 0,
                (Some(_), None) => st.replicas.get(name).is_some_and(|m| !m.is_empty()),
            }
        } else if let Some(id) = u.subject.strip_prefix("migration:") {
            !model.migrations.iter().any(|m| m.id == id) || st.applied.contains(id)
        } else if let Some(c) = u.subject.strip_prefix("channel:") {
            !model.channels.iter().any(|ch| ch.name == c)
                || st.channels.get(c).is_some_and(|s| !s.is_empty())
        } else if let Some(f) = u.subject.strip_prefix("flag:") {
            match model.flags.iter().find(|fl| fl.name == f) {
                None => true,
                Some(fl) => st.flags.get(f).copied() != Some(fl.initial),
            }
        } else {
            true
        };
        if live {
            res.unknowns.push(u.subject.clone());
        }
    }

    let active: Vec<(String, String, u32)> = st
        .active()
        .map(|(s, v, c)| (s.to_string(), v.to_string(), c))
        .collect();

    for (svc, ver, _) in &active {
        let subject = format!("{svc}@{ver}");
        let Some(spec) = version_spec(model, svc, ver) else {
            res.unknowns.push(format!("service:{subject}"));
            continue;
        };
        if let Some(id) = inv_id(model, InvariantKind::SchemaCompat) {
            for d in schema_problems(spec, &st.features) {
                res.violations.push(Violation {
                    invariant: id.clone(),
                    kind: InvariantKind::SchemaCompat,
                    subject: subject.clone(),
                    detail: format!("{subject} {d}"),
                });
            }
        }
        if let Some(id) = inv_id(model, InvariantKind::DataCompleteness) {
            for f in &spec.invalidates {
                if st.features.contains(f) {
                    res.violations.push(Violation {
                        invariant: id.clone(),
                        kind: InvariantKind::DataCompleteness,
                        subject: subject.clone(),
                        detail: format!(
                            "{subject} writes rows lacking {f} after it was established"
                        ),
                    });
                }
            }
        }
        if let Some(id) = inv_id(model, InvariantKind::ChannelCompat) {
            for (ch, accepted) in &spec.reads {
                let present = st.channels.get(ch).cloned().unwrap_or_default();
                for class in present.iter().filter(|c| !accepted.contains(c)) {
                    let kind = model
                        .channels
                        .iter()
                        .find(|c| &c.name == ch)
                        .map(|c| c.kind);
                    let what = if kind == Some(ChannelKind::Cache) {
                        "cache entry shape"
                    } else {
                        "pending event class"
                    };
                    res.violations.push(Violation {
                        invariant: id.clone(),
                        kind: InvariantKind::ChannelCompat,
                        subject: subject.clone(),
                        detail: format!("{subject} cannot read {what} {class} on {ch}"),
                    });
                }
            }
        }
    }

    if let Some(id) = inv_id(model, InvariantKind::Availability) {
        for s in &model.services {
            let ready: u32 = st
                .replicas
                .get(&s.name)
                .map(|m| {
                    m.iter()
                        .filter(|(v, _)| {
                            model
                                .services
                                .iter()
                                .find(|x| x.name == s.name)
                                .and_then(|x| x.versions.get(*v))
                                .is_some_and(|spec| schema_problems(spec, &st.features).is_empty())
                        })
                        .map(|(_, c)| *c)
                        .sum()
                })
                .unwrap_or(0);
            let min = s.replicas.saturating_sub(s.max_unavailable);
            if ready < min {
                res.violations.push(Violation {
                    invariant: id.clone(),
                    kind: InvariantKind::Availability,
                    subject: s.name.clone(),
                    detail: format!("{} has {ready} ready replicas, minimum {min}", s.name),
                });
            }
        }
    }

    if let Some(id) = inv_id(model, InvariantKind::FlagGuards) {
        for f in &model.flags {
            if f.target == f.initial || st.flags.get(&f.name).copied() != Some(f.target) {
                continue;
            }
            for r in &f.requires {
                if !st.features.contains(r) {
                    res.violations.push(Violation {
                        invariant: id.clone(),
                        kind: InvariantKind::FlagGuards,
                        subject: format!("flag:{}", f.name),
                        detail: format!("flag {} switched while {r} is absent", f.name),
                    });
                }
            }
            for vr in &f.requires_versions {
                let total: u32 = st
                    .replicas
                    .get(&vr.service)
                    .map(|m| m.values().sum())
                    .unwrap_or(0);
                if st.count(&vr.service, &vr.version) != total {
                    res.violations.push(Violation {
                        invariant: id.clone(),
                        kind: InvariantKind::FlagGuards,
                        subject: format!("flag:{}", f.name),
                        detail: format!(
                            "flag {} switched while {} is not fully on {}",
                            f.name, vr.service, vr.version
                        ),
                    });
                }
            }
        }
    }

    res.violations.sort();
    res.violations.dedup();
    res.unknowns.sort();
    res.unknowns.dedup();
    res
}

/// A guard is a precondition that must be observed (in the lab) before executing an action.
#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase", tag = "kind")]
pub enum Guard {
    /// No replica of `service@version` may be active.
    VersionDrained {
        service: String,
        version: String,
        reason: String,
    },
    /// Feature must be present (schema/backfill observed).
    FeaturePresent { feature: String, reason: String },
    /// Feature must be absent.
    FeatureAbsent { feature: String, reason: String },
    /// Queue/cache must contain only classes acceptable to the readers that will be active.
    ChannelClean {
        channel: String,
        allowed: Vec<String>,
        reason: String,
    },
    /// All replicas ready and healthy on the version before proceeding.
    VersionReady {
        service: String,
        version: String,
        reason: String,
    },
}

/// Derive the guards for an action from the model (independent of the path).
pub fn guards_for(model: &Model, action: &Action) -> Vec<Guard> {
    let mut g: BTreeSet<Guard> = BTreeSet::new();
    match action {
        Action::Migrate(id) => {
            if let Some(m) = model.migrations.iter().find(|m| &m.id == id) {
                for svc in &model.services {
                    for (ver, spec) in &svc.versions {
                        for r in &m.removes {
                            if spec.requires.contains(r) {
                                g.insert(Guard::VersionDrained {
                                    service: svc.name.clone(),
                                    version: ver.clone(),
                                    reason: format!(
                                        "{id} removes {r} required by {}@{ver}",
                                        svc.name
                                    ),
                                });
                            }
                        }
                        for a in &m.adds {
                            if spec.forbids.contains(a) {
                                g.insert(Guard::VersionDrained {
                                    service: svc.name.clone(),
                                    version: ver.clone(),
                                    reason: format!(
                                        "{id} adds {a} which {}@{ver} cannot tolerate",
                                        svc.name
                                    ),
                                });
                            }
                            if spec.invalidates.contains(a) {
                                g.insert(Guard::VersionDrained {
                                    service: svc.name.clone(),
                                    version: ver.clone(),
                                    reason: format!(
                                        "{}@{ver} would write rows lacking {a} after {id}",
                                        svc.name
                                    ),
                                });
                            }
                        }
                    }
                }
            }
        }
        Action::Deploy(svc_name) => {
            if let Some(svc) = model.services.iter().find(|s| &s.name == svc_name) {
                if let Some(spec) = svc.versions.get(&svc.new_version) {
                    for r in &spec.requires {
                        g.insert(Guard::FeaturePresent {
                            feature: r.clone(),
                            reason: format!("{}@{} requires {r}", svc.name, svc.new_version),
                        });
                    }
                    for f in &spec.forbids {
                        g.insert(Guard::FeatureAbsent {
                            feature: f.clone(),
                            reason: format!("{}@{} cannot tolerate {f}", svc.name, svc.new_version),
                        });
                    }
                    for (ch, acc) in &spec.reads {
                        g.insert(Guard::ChannelClean {
                            channel: ch.clone(),
                            allowed: acc.clone(),
                            reason: format!("{}@{} reads {ch}", svc.name, svc.new_version),
                        });
                    }
                }
                g.insert(Guard::VersionReady {
                    service: svc.name.clone(),
                    version: svc.new_version.clone(),
                    reason: "rolled replica must be ready before the next step".into(),
                });
            }
        }
        Action::Flag(name) => {
            if let Some(f) = model.flags.iter().find(|f| &f.name == name) {
                for r in &f.requires {
                    g.insert(Guard::FeaturePresent {
                        feature: r.clone(),
                        reason: format!("flag {name} requires {r}"),
                    });
                }
                for vr in &f.requires_versions {
                    if let Some(svc) = model.services.iter().find(|s| s.name == vr.service) {
                        for ver in svc.versions.keys().filter(|v| **v != vr.version) {
                            g.insert(Guard::VersionDrained {
                                service: svc.name.clone(),
                                version: ver.clone(),
                                reason: format!(
                                    "flag {name} requires {} fully on {}",
                                    vr.service, vr.version
                                ),
                            });
                        }
                    }
                }
            }
        }
        Action::Drain(_) | Action::Invalidate(_) | Action::Rollback(_) => {}
    }
    g.into_iter().collect()
}
