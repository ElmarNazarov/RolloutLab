//! Bounded candidate synthesis and model checking (RL-FR-08, RL-FR-09, RL-FR-26).
//!
//! 1. Breadth-first exploration of the abstract state graph from the old revision, memoized by
//!    canonical state, bounded by `maxStates` and `maxTransitions`.
//! 2. Unsafe states become counterexamples (shortest in the explored graph, then ddmin-reduced).
//! 3. Goal paths through safe states are enumerated with goal-reachability pruning and a
//!    partial-order reduction that only merges orders the reducer *proved* commute.
//! 4. Candidates are ranked lexicographically (irreversible barrier latest, data risk, downtime,
//!    complexity, experimental cost, seeded tie) and annotated with guards and model rollback.
//!
//! Every bound that cuts the search is reported; nothing is claimed for unexplored states.

pub mod result;

use petgraph::graph::DiGraph;
use result::*;
use rolloutlab_ir::{
    Action, CheckResult, InvariantKind, Ir, Model, Phase, State, Violation, action_catalog, check,
    guards_for, ir_digest, validate,
};
use rolloutlab_solver_protocol::{
    ExternalSolver, SatAnswer, assignment, encode_invariants, mixed_window_query, solve,
};
use rolloutlab_trace_reducer::{Signature, reduce_model_counterexample, reproduces};
use sha2::{Digest, Sha256};
use std::collections::{BTreeMap, BTreeSet, HashMap, VecDeque};
use std::time::Instant;

pub const ENGINE_VERSION: &str = concat!("rolloutlab-planner/", env!("CARGO_PKG_VERSION"));

pub struct Options {
    pub include_graph: bool,
    pub graph_export_cap: usize,
    pub partial_order_reduction: bool,
    pub external_solver: Option<ExternalSolver>,
    /// Max explored states cross-checked against the boolean encoding.
    pub solver_crosscheck_cap: usize,
}

impl Default for Options {
    fn default() -> Self {
        Options {
            include_graph: false,
            graph_export_cap: 5_000,
            partial_order_reduction: true,
            external_solver: None,
            solver_crosscheck_cap: 2_000,
        }
    }
}

#[derive(Clone, PartialEq, Eq, Hash, PartialOrd, Ord)]
struct Node {
    st: State,
    happened: BTreeSet<String>,
}

struct Info {
    check: CheckResult,
    depth: usize,
    parent: Option<(usize, Action)>,
    goal: bool,
}

impl Info {
    fn violating(&self) -> bool {
        !self.check.violations.is_empty()
    }
    fn unknown(&self) -> bool {
        !self.check.unknowns.is_empty()
    }
}

struct Explored {
    nodes: Vec<Node>,
    infos: Vec<Info>,
    adj: Vec<Vec<(Action, usize)>>,
    index: HashMap<Node, usize>,
    edges: usize,
    truncated: bool,
    depth_cut: usize,
    order_blocked: usize,
    state_budget_hits: usize,
}

fn sha(s: &[u8]) -> String {
    format!("sha256:{}", hex::encode(Sha256::digest(s)))
}

fn order_allows(ir: &Ir, happened: &BTreeSet<String>, a: &Action) -> bool {
    let s = a.to_string();
    ir.constraints
        .order_before
        .iter()
        .all(|[first, then]| *then != s || happened.contains(first))
}

fn explore(ir: &Ir, catalog: &[Action]) -> Explored {
    let model = &ir.model;
    let firsts: BTreeSet<String> = ir
        .constraints
        .order_before
        .iter()
        .map(|[a, _]| a.clone())
        .collect();
    let root = Node {
        st: State::initial(model),
        happened: BTreeSet::new(),
    };
    let mut ex = Explored {
        nodes: vec![],
        infos: vec![],
        adj: vec![],
        index: HashMap::new(),
        edges: 0,
        truncated: false,
        depth_cut: 0,
        order_blocked: 0,
        state_budget_hits: 0,
    };
    let c = check(model, &root.st);
    let goal = root.st.is_goal(model);
    ex.index.insert(root.clone(), 0);
    ex.nodes.push(root);
    ex.infos.push(Info {
        check: c,
        depth: 0,
        parent: None,
        goal,
    });
    ex.adj.push(vec![]);
    let mut q = VecDeque::from([0usize]);
    while let Some(i) = q.pop_front() {
        if ex.infos[i].violating() || ex.infos[i].goal {
            continue;
        }
        let depth = ex.infos[i].depth;
        let node = ex.nodes[i].clone();
        let enabled: Vec<(Action, State)> = catalog
            .iter()
            .filter_map(|a| node.st.apply(model, a).ok().map(|s| (a.clone(), s)))
            .collect();
        if depth >= ir.budget.max_transitions {
            if !enabled.is_empty() {
                ex.depth_cut += 1;
            }
            continue;
        }
        for (a, st) in enabled {
            if !order_allows(ir, &node.happened, &a) {
                ex.order_blocked += 1;
                continue;
            }
            let mut happened = node.happened.clone();
            if firsts.contains(&a.to_string()) {
                happened.insert(a.to_string());
            }
            let child = Node { st, happened };
            let j = match ex.index.get(&child) {
                Some(&j) => j,
                None => {
                    if ex.nodes.len() >= ir.budget.max_states {
                        ex.truncated = true;
                        ex.state_budget_hits += 1;
                        continue;
                    }
                    let j = ex.nodes.len();
                    let c = check(model, &child.st);
                    let goal = child.st.is_goal(model);
                    ex.index.insert(child.clone(), j);
                    ex.nodes.push(child);
                    ex.infos.push(Info {
                        check: c,
                        depth: depth + 1,
                        parent: Some((i, a.clone())),
                        goal,
                    });
                    ex.adj.push(vec![]);
                    q.push_back(j);
                    j
                }
            };
            ex.adj[i].push((a, j));
            ex.edges += 1;
        }
    }
    ex
}

fn path_to(ex: &Explored, mut i: usize) -> Vec<Action> {
    let mut p = Vec::new();
    while let Some((par, a)) = &ex.infos[i].parent {
        p.push(a.clone());
        i = *par;
    }
    p.reverse();
    p
}

/// Backward reachability to a goal through nodes accepted by `ok` and edges accepted by `edge_ok`.
fn can_reach_goal(
    ex: &Explored,
    ok: impl Fn(&Info) -> bool,
    edge_ok: &dyn Fn(usize, usize) -> bool,
) -> Vec<bool> {
    let n = ex.nodes.len();
    let mut rev: Vec<Vec<usize>> = vec![vec![]; n];
    for (i, outs) in ex.adj.iter().enumerate() {
        for (_, j) in outs {
            if edge_ok(i, *j) {
                rev[*j].push(i);
            }
        }
    }
    let mut reach = vec![false; n];
    let mut q: VecDeque<usize> = (0..n)
        .filter(|&i| ex.infos[i].goal && ok(&ex.infos[i]))
        .collect();
    for &i in &q {
        reach[i] = true;
    }
    while let Some(j) = q.pop_front() {
        for &i in &rev[j] {
            if !reach[i] && ok(&ex.infos[i]) {
                reach[i] = true;
                q.push_back(i);
            }
        }
    }
    reach
}

type Frame = (usize, Vec<Action>, Option<(usize, Action)>);

struct Enumeration {
    paths: Vec<Vec<Action>>,
    expansions: usize,
    exhausted_budget: bool,
    por_merged: usize,
}

fn enumerate_paths(
    ex: &Explored,
    reach: &[bool],
    cap: usize,
    budget: usize,
    por: bool,
    catalog_pos: &HashMap<Action, usize>,
    edge_ok: &dyn Fn(usize, usize) -> bool,
) -> Enumeration {
    let mut out = Enumeration {
        paths: vec![],
        expansions: 0,
        exhausted_budget: false,
        por_merged: 0,
    };
    if ex.nodes.is_empty() || !reach[0] {
        return out;
    }
    // Iterative DFS: (node, path, last (prev_node, action))
    let mut stack: Vec<Frame> = vec![(0, vec![], None)];
    while let Some((i, path, last)) = stack.pop() {
        if out.paths.len() >= cap {
            break;
        }
        if out.expansions >= budget {
            out.exhausted_budget = true;
            break;
        }
        out.expansions += 1;
        if ex.infos[i].goal {
            out.paths.push(path);
            continue;
        }
        // Push in reverse so that catalog order is explored first (deterministic).
        for (b, j) in ex.adj[i].iter().rev() {
            if !reach[*j] || !edge_ok(i, *j) {
                continue;
            }
            if por {
                if let Some((prev, a)) = &last {
                    if catalog_pos[b] < catalog_pos[a] && commutes(ex, *prev, a, b, reach, edge_ok)
                    {
                        out.por_merged += 1;
                        continue;
                    }
                }
            }
            let mut p = path.clone();
            p.push(b.clone());
            stack.push((*j, p, Some((i, b.clone()))));
        }
    }
    out
}

/// `a` then `b` from `prev` equals `b` then `a`, with the alternative intermediate node explored and
/// clean. Only then is the order irrelevant for every modeled invariant (proved by the reducer).
/// The kept order (`b` then `a`) must also survive enumeration itself: its intermediate node must
/// be in `reach` and both of its edges must pass `edge_ok` (the requireRollbackBeforeBarrier
/// filter), otherwise POR would drop the only order the policy allows (RL-FR-26).
fn commutes(
    ex: &Explored,
    prev: usize,
    a: &Action,
    b: &Action,
    reach: &[bool],
    edge_ok: &dyn Fn(usize, usize) -> bool,
) -> bool {
    if a == b {
        return false;
    }
    let via_a = ex.adj[prev].iter().find(|(x, _)| x == a).map(|(_, m)| *m);
    let via_b = ex.adj[prev].iter().find(|(x, _)| x == b).map(|(_, m)| *m);
    let (Some(ma), Some(mb)) = (via_a, via_b) else {
        return false;
    };
    let end_ab = ex.adj[ma].iter().find(|(y, _)| y == b).map(|(_, e)| *e);
    let end_ba = ex.adj[mb].iter().find(|(y, _)| y == a).map(|(_, e)| *e);
    match (end_ab, end_ba) {
        (Some(x), Some(y)) => {
            x == y
                && ex.infos[mb].check.is_safe()
                && ex.infos[ma].check.is_safe()
                && reach[mb]
                && reach[y]
                && edge_ok(prev, mb)
                && edge_ok(mb, y)
        }
        _ => false,
    }
}

fn duration_s(model: &Model, a: &Action) -> u64 {
    match a {
        Action::Deploy(_) | Action::Rollback(_) => 30,
        Action::Migrate(id) => match model
            .migrations
            .iter()
            .find(|m| &m.id == id)
            .map(|m| m.phase)
        {
            Some(Phase::Expand) | Some(Phase::Contract) => 10,
            Some(Phase::Backfill) => 60,
            _ => 20,
        },
        Action::Flag(_) | Action::Invalidate(_) => 2,
        Action::Drain(_) => 20,
    }
}

fn build_candidate(
    ir: &Ir,
    digest: &str,
    path: &[Action],
    coverage: CandidateCoverage,
) -> Candidate {
    let model = &ir.model;
    let mut st = State::initial(model);
    let mut steps = Vec::with_capacity(path.len());
    let mut first_irrev = None;
    let mut exposure = 0;
    let mut downtime = 0u64;
    let mut boundary: Option<usize> = None;
    let mut boundary_open = true;
    let mut unknowns = BTreeSet::new();
    for (i, a) in path.iter().enumerate() {
        let after_barrier = st.barrier;
        st = st.apply(model, a).expect("enumerated path is enabled");
        if st.barrier && first_irrev.is_none() {
            first_irrev = Some(i);
        }
        let c = check(model, &st);
        unknowns.extend(c.unknowns.iter().cloned());
        let rb = st.rolled_back(model);
        let rbc = check(model, &rb);
        let rb_safe = rbc.violations.is_empty();
        if !rb_safe && !st.barrier {
            exposure += 1;
        }
        if rb_safe && boundary_open {
            boundary = Some(i);
        } else {
            boundary_open = false;
        }
        for s in &model.services {
            let ready: u32 = st
                .replicas
                .get(&s.name)
                .map(|m| m.values().sum())
                .unwrap_or(0);
            downtime += u64::from(s.replicas.saturating_sub(ready));
        }
        steps.push(StepPlan {
            index: i,
            action: a.clone(),
            guards: guards_for(model, a),
            state_hash: st.canonical_hash(),
            model_rollback_safe: rb_safe,
            model_rollback_violations: rbc.violations,
            after_barrier,
        });
    }
    let text: String = path
        .iter()
        .map(|a| a.to_string())
        .collect::<Vec<_>>()
        .join("\n");
    let path_hash = sha(format!("{digest}\n{text}").as_bytes());
    let mut tie_in = ir.seed.to_le_bytes().to_vec();
    tie_in.extend_from_slice(text.as_bytes());
    Candidate {
        id: String::new(),
        rank: 0,
        path_hash,
        actions: path.to_vec(),
        steps,
        score: Score {
            barrier_tail: first_irrev.map(|i| path.len() - i).unwrap_or(0),
            rollback_exposure: exposure,
            downtime,
            complexity: path.len(),
            experimental_cost_s: path.iter().map(|a| duration_s(model, a)).sum(),
            tie: sha(&tie_in),
        },
        first_irreversible_index: first_irrev,
        model_recovery_boundary: boundary,
        coverage,
        unknowns: unknowns.into_iter().collect(),
    }
}

fn score_key(c: &Candidate) -> (usize, usize, u64, usize, u64, String) {
    let s = &c.score;
    (
        s.barrier_tail,
        s.rollback_exposure,
        s.downtime,
        s.complexity,
        s.experimental_cost_s,
        s.tie.clone(),
    )
}

fn make_counterexample(
    ir: &Ir,
    id: String,
    path: &[Action],
    v: &Violation,
    budget: usize,
) -> Counterexample {
    let model = &ir.model;
    let mut st = State::initial(model);
    if path.is_empty() {
        // The initial (old-revision) state itself violates the invariant: nothing to reduce.
        return Counterexample {
            id,
            actions: vec![],
            violation: v.clone(),
            state_hash: st.canonical_hash(),
            minimality: "initial-state".into(),
            original_len: 0,
        };
    }
    let sig = Signature {
        invariant: v.invariant.clone(),
        subject: v.subject.clone(),
    };
    let red = reduce_model_counterexample(model, &ir.constraints, path, &sig, budget);
    // Recompute violating state for the reduced path.
    let mut hash = st.canonical_hash();
    let mut violation = v.clone();
    if let Some(k) = reproduces(model, &ir.constraints, &red.reduced, &sig) {
        for a in &red.reduced[..=k] {
            st = st.apply(model, a).expect("reduced path enabled");
        }
        hash = st.canonical_hash();
        if let Some(found) = check(model, &st)
            .violations
            .into_iter()
            .find(|x| x.invariant == sig.invariant && x.subject == sig.subject)
        {
            violation = found;
        }
    }
    Counterexample {
        id,
        actions: red.reduced,
        violation,
        state_hash: hash,
        minimality: if red.minimal {
            "shortest-in-explored-graph+1-minimal".into()
        } else {
            "best-found-budget-exhausted".into()
        },
        original_len: red.original_len,
    }
}

fn check_supplied(ir: &Ir, digest: &str) -> Vec<SuppliedResult> {
    let model = &ir.model;
    let forbid: BTreeSet<&String> = ir.constraints.forbid.iter().collect();
    let mut out = Vec::new();
    for c in &ir.candidates {
        let actions: Vec<Action> = c.actions.iter().filter_map(|a| a.parse().ok()).collect();
        let mut st = State::initial(model);
        let mut happened = BTreeSet::new();
        let mut result = None;
        // The initial state is checked exactly like the explorer's root (RL-FR-08): a sequence
        // that starts from an unsafe state is never MODEL_PASS, even if step 0 repairs it.
        let r0 = check(model, &st);
        let mut unknown = !r0.unknowns.is_empty();
        if let Some(v) = r0.violations.first() {
            result = Some(SuppliedResult {
                id: c.id.clone(),
                verdict: SuppliedVerdict::ModelUnsafe,
                detail: format!("initial state already violates: {}", v.detail),
                failing_step: None,
                counterexample: Some(make_counterexample(
                    ir,
                    format!("cx-{}-initial", c.id),
                    &[],
                    v,
                    500,
                )),
            });
        }
        let steps: &[Action] = if result.is_some() { &[] } else { &actions };
        for (i, a) in steps.iter().enumerate() {
            if forbid.contains(&a.to_string()) || !order_allows(ir, &happened, a) {
                result = Some(SuppliedResult {
                    id: c.id.clone(),
                    verdict: SuppliedVerdict::ConstraintViolation,
                    detail: format!("step {i} ({a}) violates a declared constraint"),
                    failing_step: Some(i),
                    counterexample: None,
                });
                break;
            }
            happened.insert(a.to_string());
            let barrier_before = st.barrier;
            match st.apply(model, a) {
                Err(e) => {
                    result = Some(SuppliedResult {
                        id: c.id.clone(),
                        verdict: SuppliedVerdict::InvalidSequence,
                        detail: format!("step {i} ({a}): {e}"),
                        failing_step: Some(i),
                        counterexample: None,
                    });
                    break;
                }
                Ok(n) => st = n,
            }
            let r = check(model, &st);
            if let Some(v) = r.violations.first() {
                let cx =
                    make_counterexample(ir, format!("cx-{}-{}", c.id, i), &actions[..=i], v, 500);
                result = Some(SuppliedResult {
                    id: c.id.clone(),
                    verdict: SuppliedVerdict::ModelUnsafe,
                    detail: v.detail.clone(),
                    failing_step: Some(i),
                    counterexample: Some(cx),
                });
                break;
            }
            unknown |= !r.unknowns.is_empty();
            // Same rollback-before-barrier policy as generated candidates (RL-FR-26).
            if ir.constraints.require_rollback_before_barrier
                && !policy_edge_ok(model, barrier_before, &st)
            {
                result = Some(SuppliedResult {
                    id: c.id.clone(),
                    verdict: SuppliedVerdict::ConstraintViolation,
                    detail: format!(
                        "step {i} ({a}) is not model-rollback-safe before the irreversible barrier (requireRollbackBeforeBarrier)"
                    ),
                    failing_step: Some(i),
                    counterexample: None,
                });
                break;
            }
        }
        let _ = digest;
        out.push(result.unwrap_or_else(|| {
            if !st.is_goal(model) {
                SuppliedResult {
                    id: c.id.clone(),
                    verdict: SuppliedVerdict::NotGoal,
                    detail: "sequence does not reach the target revision".into(),
                    failing_step: None,
                    counterexample: None,
                }
            } else if unknown {
                SuppliedResult {
                    id: c.id.clone(),
                    verdict: SuppliedVerdict::ModelUnknown,
                    detail: "sequence passes through states with unknown facts".into(),
                    failing_step: None,
                    counterexample: None,
                }
            } else {
                SuppliedResult {
                    id: c.id.clone(),
                    verdict: SuppliedVerdict::ModelPass,
                    detail: "all modeled invariants hold on every intermediate state (model only, not tested)".into(),
                    failing_step: None,
                    counterexample: None,
                }
            }
        }));
    }
    out
}

/// requireRollbackBeforeBarrier for one step: allowed when the barrier was already crossed, when
/// this step crosses it (the first irreversible step), or when rolling back after it is safe.
fn policy_edge_ok(model: &Model, barrier_before: bool, after: &State) -> bool {
    barrier_before
        || after.barrier
        || check(model, &after.rolled_back(model))
            .violations
            .is_empty()
}

fn proposals(
    model: &Model,
    cxs: &[Counterexample],
    solver: &[rolloutlab_solver_protocol::SolverAnswer],
) -> Vec<CodeChangeProposal> {
    let mut out: BTreeMap<String, CodeChangeProposal> = BTreeMap::new();
    let mut add = |blocking: String, proposal: String, evidence: Vec<String>| {
        let id = format!("ccr-{:02}", out.len() + 1);
        out.entry(blocking.clone()).or_insert(CodeChangeProposal {
            id,
            status: "CODE_CHANGE_REQUIRED".into(),
            requires_approval: true,
            blocking,
            proposal,
            evidence,
        });
    };
    for cx in cxs {
        let v = &cx.violation;
        let ev = vec![
            format!("counterexample:{}", cx.id),
            format!("state:{}", cx.state_hash),
        ];
        let (svc, ver) = v
            .subject
            .split_once('@')
            .unwrap_or((v.subject.as_str(), ""));
        match v.kind {
            InvariantKind::SchemaCompat => {
                let feature = v
                    .detail
                    .split_whitespace()
                    .find(|w| w.contains(':'))
                    .unwrap_or("")
                    .to_string();
                let remover = model
                    .migrations
                    .iter()
                    .find(|m| m.removes.contains(&feature));
                let adder = model.migrations.iter().find(|m| m.adds.contains(&feature));
                let text = match (remover, adder) {
                    (Some(m), _)
                        if m.adds.iter().any(|a| {
                            model.services.iter().any(|s| {
                                s.versions
                                    .get(&s.new_version)
                                    .is_some_and(|x| x.requires.contains(a))
                            })
                        }) =>
                    {
                        format!(
                            "Migration {} both adds what the new version needs and removes {feature} that {svc}@{ver} needs: no mixed-version window. Split it into an additive expand migration and a later contract migration run only after {svc}@{ver} is drained.",
                            m.id
                        )
                    }
                    (Some(m), _) => format!(
                        "Run {} only after {svc}@{ver} is drained, or supply a reviewed version of {svc} that does not require {feature}.",
                        m.id
                    ),
                    (None, None) => format!(
                        "{svc}@{ver} requires {feature} but no approved migration creates it: supply and approve a migration recipe."
                    ),
                    (None, Some(m)) => {
                        format!("Deploy {svc}@{ver} only after {} is applied.", m.id)
                    }
                };
                add(format!("{}:{}", v.invariant, v.subject), text, ev);
            }
            InvariantKind::DataCompleteness => add(
                format!("{}:{}", v.invariant, v.subject),
                format!(
                    "{svc}@{ver} writes rows that miss backfilled data. Supply a dual-write version of {svc}, or a re-runnable backfill executed after {svc}@{ver} is drained."
                ),
                ev,
            ),
            InvariantKind::ChannelCompat => add(
                format!("{}:{}", v.invariant, v.subject),
                format!(
                    "{}. Supply a consumer version that accepts both payload classes (or an approved bridge), or drain the channel before the incompatible reader becomes active.",
                    v.detail
                ),
                ev,
            ),
            InvariantKind::FlagGuards | InvariantKind::Availability => add(
                format!("{}:{}", v.invariant, v.subject),
                format!(
                    "{}: adjust guards or supply a compatible version.",
                    v.detail
                ),
                ev,
            ),
        }
    }
    for a in solver {
        if a.answer == SatAnswer::Unsat {
            if let Some(svc) = a.id.strip_prefix("mixed-window:") {
                add(
                    format!("no-mixed-window:{svc}"),
                    format!(
                        "The old and new versions of {svc} cannot run at the same time under any modeled schema/flag/channel configuration. Supply a backward-compatible intermediate version, or obtain approval for a recreate (downtime) strategy."
                    ),
                    vec![format!("solver:{}", a.id)],
                );
            }
        }
    }
    out.into_values().collect()
}

pub fn plan(ir: &Ir, opts: &Options) -> PlanResult {
    let start = Instant::now();
    let digest = ir_digest(ir);
    let errors = validate(ir);
    let mk_scope = |exhaustive: bool| ProofScope {
        exhaustive_within_bounds: exhaustive,
        max_states: ir.budget.max_states,
        max_transitions: ir.budget.max_transitions,
        encoded_invariants: ir
            .model
            .invariants
            .iter()
            .filter(|i| i.kind != InvariantKind::Availability)
            .map(|i| i.id.clone())
            .collect(),
        reducer_only_invariants: ir
            .model
            .invariants
            .iter()
            .filter(|i| i.kind == InvariantKind::Availability)
            .map(|i| i.id.clone())
            .collect(),
        statement: format!(
            "Model facts only: {} abstract states within maxStates={} and maxTransitions={}. Unmodeled behaviour, unexplored states and runtime effects are not covered and require lab evidence.",
            if exhaustive {
                "all reachable"
            } else {
                "a bounded subset of"
            },
            ir.budget.max_states,
            ir.budget.max_transitions
        ),
    };
    if !errors.is_empty() {
        return PlanResult {
            result_version: RESULT_VERSION.into(),
            engine_version: ENGINE_VERSION.into(),
            ir_digest: digest,
            seed: ir.seed,
            verdict: ModelVerdict::InvalidInput,
            validation_errors: errors,
            stats: Stats {
                elapsed_ms: start.elapsed().as_millis() as u64,
                ..Default::default()
            },
            candidates: vec![],
            counterexamples: vec![],
            supplied: vec![],
            coverage_gaps: vec![],
            pruning_log: vec![],
            code_change_required: vec![],
            solver: vec![],
            proof_scope: mk_scope(false),
            state_graph: None,
        };
    }
    let model = &ir.model;
    let forbid: BTreeSet<String> = ir.constraints.forbid.iter().cloned().collect();
    let full_catalog = action_catalog(model);
    let catalog: Vec<Action> = full_catalog
        .iter()
        .filter(|a| !forbid.contains(&a.to_string()))
        .cloned()
        .collect();
    let catalog_pos: HashMap<Action, usize> = catalog
        .iter()
        .cloned()
        .enumerate()
        .map(|(i, a)| (a, i))
        .collect();
    let ex = explore(ir, &catalog);

    // petgraph view of the explored graph (used for export and structural statistics).
    let mut g: DiGraph<usize, Action> = DiGraph::with_capacity(ex.nodes.len(), ex.edges);
    let idx: Vec<_> = (0..ex.nodes.len()).map(|i| g.add_node(i)).collect();
    for (i, outs) in ex.adj.iter().enumerate() {
        for (a, j) in outs {
            g.add_edge(idx[i], idx[*j], a.clone());
        }
    }
    let acyclic = !petgraph::algo::is_cyclic_directed(&g);

    let mut pruning = Vec::new();
    let mut gaps = Vec::new();
    if !forbid.is_empty() {
        pruning.push(PruneEntry {
            kind: "forbiddenAction".into(),
            count: full_catalog.len() - catalog.len(),
            justification: "excluded by constraints.forbid".into(),
        });
    }
    if ex.order_blocked > 0 {
        pruning.push(PruneEntry {
            kind: "orderConstraint".into(),
            count: ex.order_blocked,
            justification: "transition blocked by constraints.orderBefore".into(),
        });
    }
    if ex.truncated {
        pruning.push(PruneEntry {
            kind: "stateBudget".into(),
            count: ex.state_budget_hits,
            justification: format!(
                "maxStates={} reached; successors not explored",
                ir.budget.max_states
            ),
        });
        gaps.push(CoverageGap {
            kind: "stateBudget".into(),
            subject: "graph".into(),
            detail: format!("exploration truncated at {} states", ir.budget.max_states),
        });
    }
    if ex.depth_cut > 0 {
        pruning.push(PruneEntry {
            kind: "depthLimit".into(),
            count: ex.depth_cut,
            justification: format!(
                "maxTransitions={} reached with enabled actions",
                ir.budget.max_transitions
            ),
        });
        gaps.push(CoverageGap {
            kind: "depthLimit".into(),
            subject: "graph".into(),
            detail: format!("{} states cut at maxTransitions", ex.depth_cut),
        });
    }
    let mut unknown_subjects = BTreeSet::new();
    for inf in &ex.infos {
        unknown_subjects.extend(inf.check.unknowns.iter().cloned());
    }
    for u in &unknown_subjects {
        let reason = model
            .unknowns
            .iter()
            .find(|x| &x.subject == u)
            .map(|x| x.reason.clone())
            .unwrap_or_else(|| "no specification".into());
        gaps.push(CoverageGap {
            kind: "unknownFact".into(),
            subject: u.clone(),
            detail: reason,
        });
    }

    // Solver: cross-check encoding vs reducer on explored states, then mixed-window queries.
    let formula = encode_invariants(model);
    let mut mismatches = 0;
    for (i, n) in ex.nodes.iter().enumerate().take(opts.solver_crosscheck_cap) {
        let enc_ok = formula.eval(&assignment(model, &n.st));
        let red_ok = ex.infos[i]
            .check
            .violations
            .iter()
            .all(|v| v.kind == InvariantKind::Availability);
        if enc_ok != red_ok {
            mismatches += 1;
        }
    }
    if mismatches > 0 {
        gaps.push(CoverageGap {
            kind: "solverMismatch".into(),
            subject: "encoding".into(),
            detail: format!("{mismatches} states disagree between boolean encoding and reducer"),
        });
    }
    let mut solver_answers = Vec::new();
    for s in &model.services {
        if s.old_version != s.new_version {
            if let Some(q) = mixed_window_query(model, &s.name, ir.budget.solver_timeout_ms) {
                let a = solve(&q, opts.external_solver.as_ref());
                if a.answer == SatAnswer::Unknown {
                    gaps.push(CoverageGap {
                        kind: "solverUnknown".into(),
                        subject: q.id.clone(),
                        detail: a
                            .note
                            .clone()
                            .unwrap_or_else(|| "solver returned unknown".into()),
                    });
                }
                solver_answers.push(a);
            }
        }
    }

    // Counterexamples: shortest path per violation signature.
    let mut cxs = Vec::new();
    let mut seen_sig = BTreeSet::new();
    let mut unsafe_states = 0;
    for i in 0..ex.nodes.len() {
        if !ex.infos[i].violating() {
            continue;
        }
        unsafe_states += 1;
        for v in &ex.infos[i].check.violations {
            let key = (v.invariant.clone(), v.subject.clone());
            if seen_sig.len() >= 50 || !seen_sig.insert(key) {
                continue;
            }
            let p = path_to(&ex, i);
            cxs.push(make_counterexample(
                ir,
                format!("cx-{:02}", cxs.len() + 1),
                &p,
                v,
                500,
            ));
        }
    }

    // The rollback-before-barrier policy is a property of each edge (it depends only on the
    // states on both ends), so it is enforced inside reachability and enumeration: policy-
    // violating paths can never crowd a compliant plan out of the candidate cap (RL-FR-26).
    let policy = ir.constraints.require_rollback_before_barrier;
    let rb_safe: Vec<bool> = if policy {
        ex.nodes
            .iter()
            .map(|n| check(model, &n.st.rolled_back(model)).violations.is_empty())
            .collect()
    } else {
        vec![]
    };
    let edge_ok = |i: usize, j: usize| -> bool {
        !policy || ex.nodes[i].st.barrier || ex.nodes[j].st.barrier || rb_safe[j]
    };
    if policy {
        let blocked = ex
            .adj
            .iter()
            .enumerate()
            .map(|(i, outs)| outs.iter().filter(|(_, j)| !edge_ok(i, *j)).count())
            .sum::<usize>();
        if blocked > 0 {
            pruning.push(PruneEntry {
                kind: "rollbackPolicy".into(),
                count: blocked,
                justification:
                    "transitions that leave a non-model-rollback-safe state before the irreversible barrier are excluded (requireRollbackBeforeBarrier)".into(),
            });
        }
    }

    // Enumerate candidates: clean paths first; unknown-tainted only if no clean path.
    let reach_clean = can_reach_goal(&ex, |inf| inf.check.is_safe(), &edge_ok);
    let reach_any = can_reach_goal(&ex, |inf| !inf.violating(), &edge_ok);
    let cap = (ir.budget.max_plans * 8).max(40);
    let mut en = enumerate_paths(
        &ex,
        &reach_clean,
        cap,
        ir.budget.max_path_expansions,
        opts.partial_order_reduction,
        &catalog_pos,
        &edge_ok,
    );
    let mut coverage = CandidateCoverage::ModelChecked;
    if en.paths.is_empty() {
        en = enumerate_paths(
            &ex,
            &reach_any,
            cap,
            ir.budget.max_path_expansions,
            opts.partial_order_reduction,
            &catalog_pos,
            &edge_ok,
        );
        coverage = CandidateCoverage::ModelUnknown;
    }
    if en.por_merged > 0 {
        pruning.push(PruneEntry {
            kind: "partialOrderReduction".into(),
            count: en.por_merged,
            justification: "adjacent actions proved to commute by the reducer (same successor, both intermediates clean); one order kept".into(),
        });
    }
    if en.exhausted_budget {
        pruning.push(PruneEntry {
            kind: "pathExpansionBudget".into(),
            count: en.expansions,
            justification: format!(
                "maxPathExpansions={} reached; best paths found so far ranked",
                ir.budget.max_path_expansions
            ),
        });
        gaps.push(CoverageGap {
            kind: "pathExpansionBudget".into(),
            subject: "candidates".into(),
            detail: format!(
                "goal-path enumeration stopped at maxPathExpansions={}; unenumerated orders are not ranked",
                ir.budget.max_path_expansions
            ),
        });
    }
    let cap_hit = en.paths.len() >= cap;
    if cap_hit {
        pruning.push(PruneEntry {
            kind: "candidateCap".into(),
            count: en.paths.len(),
            justification: format!("collected {cap} goal paths before ranking"),
        });
    }
    let mut cands: Vec<Candidate> = en
        .paths
        .iter()
        .map(|p| build_candidate(ir, &digest, p, coverage))
        .collect();
    // Defensive re-check of the policy on built candidates (enumeration already enforces it).
    let mut policy_pruned = 0;
    if ir.constraints.require_rollback_before_barrier {
        let before = cands.len();
        cands.retain(|c| {
            c.steps.iter().all(|s| {
                s.after_barrier
                    || s.model_rollback_safe
                    || s.index == c.first_irreversible_index.unwrap_or(usize::MAX)
            })
        });
        policy_pruned = before - cands.len();
        if policy_pruned > 0 {
            pruning.push(PruneEntry {
                kind: "rollbackPolicyCandidates".into(),
                count: policy_pruned,
                justification:
                    "policy requires model-rollback safety before the irreversible barrier".into(),
            });
        }
    }
    cands.sort_by_key(score_key);
    cands.truncate(ir.budget.max_plans);
    for (r, c) in cands.iter_mut().enumerate() {
        c.rank = r + 1;
        c.id = format!("cand-{:02}-{}", r + 1, &c.path_hash[7..15]);
    }

    let supplied = check_supplied(ir, &digest);
    let exhaustive = !ex.truncated && ex.depth_cut == 0;
    let goal_states = ex.infos.iter().filter(|i| i.goal).count();
    // A goal is reachable in the explored graph (under every constraint and policy) but no
    // candidate survived: the enumeration, not the model, came up empty.
    let goal_reachable = reach_clean[0] || reach_any[0];
    let enumeration_incomplete = en.exhausted_budget || cap_hit || policy_pruned > 0;
    let verdict = if cands
        .iter()
        .any(|c| c.coverage == CandidateCoverage::ModelChecked)
        && mismatches == 0
    {
        ModelVerdict::ModelCandidates
    } else if !cands.is_empty()
        || !exhaustive
        || mismatches > 0
        || !unknown_subjects.is_empty()
        || enumeration_incomplete
        || goal_reachable
    {
        ModelVerdict::Inconclusive
    } else {
        ModelVerdict::NoModelPlan
    };
    if cands.is_empty() && goal_reachable {
        // Say why the verdict is INCONCLUSIVE rather than NO_MODEL_PLAN (RL-FR-09, RL-NFR-05).
        gaps.push(CoverageGap {
            kind: "enumerationIncomplete".into(),
            subject: "candidates".into(),
            detail: format!(
                "a goal is reachable in the explored graph under every constraint and policy, but no candidate survived enumeration ({} expansions, budget exhausted: {}, cap hit: {}, policy-pruned: {})",
                en.expansions, en.exhausted_budget, cap_hit, policy_pruned
            ),
        });
    }
    let ccr = if verdict == ModelVerdict::ModelCandidates || goal_reachable {
        vec![]
    } else {
        proposals(model, &cxs, &solver_answers)
    };
    if !acyclic {
        gaps.push(CoverageGap {
            kind: "cyclicGraph".into(),
            subject: "graph".into(),
            detail: "explored graph contains cycles; path enumeration bounded by maxPathExpansions"
                .into(),
        });
    }

    let state_graph = opts.include_graph.then(|| {
        let n = ex.nodes.len().min(opts.graph_export_cap);
        StateGraph {
            nodes: (0..n)
                .map(|i| GraphNode {
                    id: i,
                    hash: ex.nodes[i].st.canonical_hash(),
                    status: if ex.infos[i].violating() {
                        "unsafe".into()
                    } else if ex.infos[i].unknown() {
                        "unknown".into()
                    } else {
                        "safe".into()
                    },
                    goal: ex.infos[i].goal,
                })
                .collect(),
            edges: ex
                .adj
                .iter()
                .enumerate()
                .take(n)
                .flat_map(|(i, outs)| {
                    outs.iter()
                        .filter(|(_, j)| *j < n)
                        .map(move |(a, j)| GraphEdge {
                            from: i,
                            to: *j,
                            action: a.clone(),
                        })
                })
                .collect(),
            truncated_for_export: ex.nodes.len() > n,
        }
    });

    PlanResult {
        result_version: RESULT_VERSION.into(),
        engine_version: ENGINE_VERSION.into(),
        ir_digest: digest,
        seed: ir.seed,
        verdict,
        validation_errors: vec![],
        stats: Stats {
            states_explored: ex.nodes.len(),
            edges: ex.edges,
            unsafe_states,
            unknown_states: ex.infos.iter().filter(|i| i.unknown()).count(),
            goal_states,
            path_expansions: en.expansions,
            truncated: ex.truncated,
            elapsed_ms: start.elapsed().as_millis() as u64,
        },
        candidates: cands,
        counterexamples: cxs,
        supplied,
        coverage_gaps: gaps,
        pruning_log: pruning,
        code_change_required: ccr,
        solver: solver_answers,
        proof_scope: mk_scope(exhaustive),
        state_graph,
    }
}
