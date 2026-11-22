//! Versioned planner output contract (`schemas/plan/plan-result.schema.json`).

use rolloutlab_ir::{Action, Guard, Violation};
use rolloutlab_solver_protocol::SolverAnswer;
use serde::{Deserialize, Serialize};

pub const RESULT_VERSION: &str = "rolloutlab.io/plan-result/v1";

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum ModelVerdict {
    /// At least one goal path satisfies every modeled invariant within the bounds. Not a runtime claim.
    ModelCandidates,
    /// No modeled goal path exists; counterexamples and code-change proposals explain why.
    NoModelPlan,
    /// Bounds, unknown facts or solver limits prevent a conclusion.
    Inconclusive,
    /// The IR failed validation; nothing was explored.
    InvalidInput,
}

#[derive(Serialize, Deserialize, Clone, Debug, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct Stats {
    pub states_explored: usize,
    pub edges: usize,
    pub unsafe_states: usize,
    pub unknown_states: usize,
    pub goal_states: usize,
    pub path_expansions: usize,
    pub truncated: bool,
    pub elapsed_ms: u64,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct Score {
    /// Steps executed after the first irreversible barrier (smaller = barrier later).
    pub barrier_tail: usize,
    /// Pre-barrier steps whose code-rollback projection violates an invariant (data risk window).
    pub rollback_exposure: usize,
    /// Sum of missing ready replicas over the path (downtime proxy).
    pub downtime: u64,
    pub complexity: usize,
    /// Estimated lab seconds.
    pub experimental_cost_s: u64,
    /// Seeded deterministic tie-breaker.
    pub tie: String,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct StepPlan {
    pub index: usize,
    pub action: Action,
    pub guards: Vec<Guard>,
    pub state_hash: String,
    /// Whether rolling every service back to its old binary right after this step is model-safe.
    pub model_rollback_safe: bool,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub model_rollback_violations: Vec<Violation>,
    pub after_barrier: bool,
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum CandidateCoverage {
    ModelChecked,
    ModelUnknown,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct Candidate {
    pub id: String,
    pub rank: usize,
    pub path_hash: String,
    pub actions: Vec<Action>,
    pub steps: Vec<StepPlan>,
    pub score: Score,
    pub first_irreversible_index: Option<usize>,
    /// Last step index after which model rollback is still safe (recovery boundary in the model).
    pub model_recovery_boundary: Option<usize>,
    pub coverage: CandidateCoverage,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub unknowns: Vec<String>,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct Counterexample {
    pub id: String,
    pub actions: Vec<Action>,
    pub violation: Violation,
    pub state_hash: String,
    /// Shortest within the explored graph, then ddmin-reduced; never claimed globally minimal.
    pub minimality: String,
    pub original_len: usize,
}

#[derive(Serialize, Deserialize, Clone, Copy, Debug, PartialEq, Eq)]
#[serde(rename_all = "SCREAMING_SNAKE_CASE")]
pub enum SuppliedVerdict {
    ModelPass,
    ModelUnsafe,
    ModelUnknown,
    NotGoal,
    InvalidSequence,
    ConstraintViolation,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct SuppliedResult {
    pub id: String,
    pub verdict: SuppliedVerdict,
    pub detail: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub failing_step: Option<usize>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub counterexample: Option<Counterexample>,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct CoverageGap {
    pub kind: String,
    pub subject: String,
    pub detail: String,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct PruneEntry {
    pub kind: String,
    pub count: usize,
    pub justification: String,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct CodeChangeProposal {
    pub id: String,
    pub status: String,
    pub requires_approval: bool,
    pub blocking: String,
    pub proposal: String,
    pub evidence: Vec<String>,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct ProofScope {
    pub exhaustive_within_bounds: bool,
    pub max_states: usize,
    pub max_transitions: usize,
    pub encoded_invariants: Vec<String>,
    pub reducer_only_invariants: Vec<String>,
    pub statement: String,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct GraphNode {
    pub id: usize,
    pub hash: String,
    pub status: String,
    pub goal: bool,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct GraphEdge {
    pub from: usize,
    pub to: usize,
    pub action: Action,
}

#[derive(Serialize, Deserialize, Clone, Debug, Default, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct StateGraph {
    pub nodes: Vec<GraphNode>,
    pub edges: Vec<GraphEdge>,
    pub truncated_for_export: bool,
}

#[derive(Serialize, Deserialize, Clone, Debug, PartialEq, Eq)]
#[serde(rename_all = "camelCase")]
pub struct PlanResult {
    pub result_version: String,
    pub engine_version: String,
    pub ir_digest: String,
    pub seed: u64,
    pub verdict: ModelVerdict,
    #[serde(default, skip_serializing_if = "Vec::is_empty")]
    pub validation_errors: Vec<String>,
    pub stats: Stats,
    pub candidates: Vec<Candidate>,
    pub counterexamples: Vec<Counterexample>,
    pub supplied: Vec<SuppliedResult>,
    pub coverage_gaps: Vec<CoverageGap>,
    pub pruning_log: Vec<PruneEntry>,
    pub code_change_required: Vec<CodeChangeProposal>,
    pub solver: Vec<SolverAnswer>,
    pub proof_scope: ProofScope,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub state_graph: Option<StateGraph>,
}
