//! Abstract release model (finite generations, never raw database contents).

use serde::{Deserialize, Serialize};
use std::collections::BTreeMap;

pub const IR_VERSION: &str = "rolloutlab.io/ir/v1";

/// Complete planner input: model + constraints + budget + seed (+ optional supplied candidates).
#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Ir {
    pub ir_version: String,
    pub model: Model,
    #[serde(default)]
    pub constraints: Constraints,
    #[serde(default)]
    pub budget: Budget,
    #[serde(default)]
    pub seed: u64,
    /// Manually supplied strategies to check (e.g. the PR author's proposed order).
    #[serde(default)]
    pub candidates: Vec<SuppliedCandidate>,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Model {
    pub services: Vec<Service>,
    #[serde(default)]
    pub migrations: Vec<Migration>,
    #[serde(default)]
    pub flags: Vec<Flag>,
    #[serde(default)]
    pub channels: Vec<Channel>,
    /// Schema/data features present before the release (e.g. `col:orders.email`).
    #[serde(default)]
    pub initial_features: Vec<String>,
    /// Facts the importer could not establish. Any reachable state touching them is UNKNOWN.
    #[serde(default)]
    pub unknowns: Vec<Unknown>,
    #[serde(default = "default_invariants")]
    pub invariants: Vec<InvariantRef>,
}

pub fn default_invariants() -> Vec<InvariantRef> {
    use InvariantKind::*;
    [
        ("schema-compat-v1", SchemaCompat),
        ("data-completeness-v1", DataCompleteness),
        ("channel-compat-v1", ChannelCompat),
        ("availability-v1", Availability),
        ("flag-guards-v1", FlagGuards),
    ]
    .into_iter()
    .map(|(id, kind)| InvariantRef {
        id: id.to_string(),
        kind,
    })
    .collect()
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub enum ServiceKind {
    Http,
    Worker,
    Job,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Service {
    pub name: String,
    pub kind: ServiceKind,
    pub old_version: String,
    pub new_version: String,
    pub replicas: u32,
    #[serde(default)]
    pub max_unavailable: u32,
    #[serde(default = "one")]
    pub max_surge: u32,
    pub versions: BTreeMap<String, VersionSpec>,
}

fn one() -> u32 {
    1
}

#[derive(Serialize, Deserialize, Clone, Debug, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct VersionSpec {
    /// Features that must be present while this version serves traffic.
    #[serde(default)]
    pub requires: Vec<String>,
    /// Features whose presence breaks this version (e.g. a NOT NULL column it does not write).
    #[serde(default)]
    pub forbids: Vec<String>,
    /// Data-completeness features this version silently invalidates while active (writes rows without them).
    #[serde(default)]
    pub invalidates: Vec<String>,
    /// channel -> shape/class written (queue payload class or cache entry shape).
    #[serde(default)]
    pub writes: BTreeMap<String, String>,
    /// channel -> accepted shapes/classes.
    #[serde(default)]
    pub reads: BTreeMap<String, Vec<String>>,
    #[serde(default)]
    pub provenance: Vec<Provenance>,
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub enum EvidenceKind {
    Declared,
    Static,
    Observed,
    Hypothesized,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Provenance {
    pub kind: EvidenceKind,
    /// `path@commit:line`, contract id, or test id.
    pub reference: String,
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub enum Phase {
    Expand,
    Backfill,
    Contract,
    Other,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Migration {
    pub id: String,
    pub phase: Phase,
    #[serde(default)]
    pub adds: Vec<String>,
    #[serde(default)]
    pub removes: Vec<String>,
    /// `None` = depends on the previous migration in declaration order.
    #[serde(default)]
    pub depends_on: Option<Vec<String>>,
    /// `None` = irreversible iff it removes features.
    #[serde(default)]
    pub irreversible: Option<bool>,
    #[serde(default = "yes")]
    pub transactional: bool,
    #[serde(default)]
    pub provenance: Vec<Provenance>,
}

fn yes() -> bool {
    true
}

impl Migration {
    /// A migration that removes features is always irreversible: an explicit `false` cannot
    /// loosen the barrier (validate() also rejects that combination for untrusted IR).
    pub fn is_irreversible(&self) -> bool {
        !self.removes.is_empty() || self.irreversible.unwrap_or(false)
    }
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct VersionRef {
    pub service: String,
    pub version: String,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Flag {
    pub name: String,
    pub initial: bool,
    pub target: bool,
    #[serde(default)]
    pub requires: Vec<String>,
    /// All replicas of the service must run this version while the flag is at target.
    #[serde(default)]
    pub requires_versions: Vec<VersionRef>,
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub enum ChannelKind {
    Queue,
    Cache,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Channel {
    pub name: String,
    pub kind: ChannelKind,
    /// Pending event classes / cached shapes present before the release.
    #[serde(default)]
    pub initial: Vec<String>,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Unknown {
    /// `service:<name>@<version>`, `migration:<id>`, `channel:<name>`, `flag:<name>`.
    /// A subject naming an entity the model does not declare is live in every state.
    pub subject: String,
    pub reason: String,
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
#[serde(rename_all = "camelCase")]
pub enum InvariantKind {
    SchemaCompat,
    DataCompleteness,
    ChannelCompat,
    Availability,
    FlagGuards,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct InvariantRef {
    pub id: String,
    pub kind: InvariantKind,
}

#[derive(Serialize, Deserialize, Clone, Debug, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Constraints {
    /// Pairs `[a, b]`: action `a` must occur before action `b`.
    #[serde(default)]
    pub order_before: Vec<[String; 2]>,
    /// Actions that must never be used.
    #[serde(default)]
    pub forbid: Vec<String>,
    /// Policy: every step before the irreversible barrier must be model-rollback-safe.
    #[serde(default)]
    pub require_rollback_before_barrier: bool,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Budget {
    #[serde(default = "d_states")]
    pub max_states: usize,
    #[serde(default = "d_plans")]
    pub max_plans: usize,
    #[serde(default = "d_transitions")]
    pub max_transitions: usize,
    #[serde(default = "d_solver")]
    pub solver_timeout_ms: u64,
    /// Bound on goal-path enumeration work (DFS expansions) - prevents factorial blow-up.
    #[serde(default = "d_enum")]
    pub max_path_expansions: usize,
}

fn d_states() -> usize {
    10_000
}
fn d_plans() -> usize {
    20
}
fn d_transitions() -> usize {
    100
}
fn d_solver() -> u64 {
    5_000
}
fn d_enum() -> usize {
    200_000
}

impl Default for Budget {
    fn default() -> Self {
        Budget {
            max_states: d_states(),
            max_plans: d_plans(),
            max_transitions: d_transitions(),
            solver_timeout_ms: d_solver(),
            max_path_expansions: d_enum(),
        }
    }
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct SuppliedCandidate {
    pub id: String,
    pub actions: Vec<String>,
}
