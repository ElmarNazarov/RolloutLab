# RFC 0004: Kubernetes operator without controller-runtime

- Requirements affected: RL-FR-35, RL-T-29, RL-NFR-19, SD-10
- Status: Proposed (awaiting owner decision; nothing in the Master changes until the owner approves, SD-01, SD-10, Master §16)
- Related ADR: [ADR 0009](../adr/0009-operator-without-controller-runtime.md)
- Date: 2026-12-22

## Context

Master §6 says "Go controller-runtime for Kubernetes operator". The operator (`internal/operator`,
`cmd/operator`) reconciles `RehearsalRun` custom resources (`rolloutlab.io/v1alpha1`) with the
standard library HTTP client: it reads the in-cluster service-account token and CA, lists
`rehearsalruns` in its own namespace on a fixed interval, starts or reads the matching campaign over
the RolloutLab API (idempotent by resource UID, bound to the spec digest), and patches the status
subresource. It never accepts a user-supplied API server URL and touches no other resource. No ADR
recorded this; ADR 0009 is added with this RFC.

## Master text affected

§6, paragraph "Use modular monorepo …", clause "Go controller-runtime for Kubernetes operator, no
cluster rights to Python or planner."

## Proposed Master change

```diff
-Go controller-runtime for Kubernetes operator, no cluster rights to Python or planner.
+Go Kubernetes operator with minimal namespaced rights (controller-runtime or an equivalent small
+reconciler over the in-cluster API; the choice is recorded by ADR), no cluster rights to Python or
+planner.
```

## Rationale

- The operator manages one namespaced resource and its status. controller-runtime's informer cache,
  watches across resources, webhooks and manager add code and RBAC surface (list/watch for cached
  types) that the operator does not need; §9 asks for "operator minimal cluster rights".
- The reconcile loop is small enough to test completely against an `httptest` API server
  (`TestReconcile` asserts that only the `rehearsalruns` path in its namespace is touched).
- One fewer large dependency tree in the operator binary (controller-runtime pulls in client-go
  informers, workqueue and metrics); `client-go` is used only by the kube lab runtime in the worker.

## Alternatives

1. controller-runtime as written: watch-driven latency instead of polling, leader election and
   metrics out of the box, at the cost of a broader dependency and RBAC footprint.
2. client-go informers without controller-runtime: still a watch cache and list/watch RBAC.

## Consequences

- Reconciliation is polling (every 10 s, `cmd/operator`), so status lags by up to one interval; the
  chart runs one replica and campaign starts are idempotent by UID, so a duplicate replica cannot
  start a second campaign but would double API traffic.
- No leader election: running more than one replica is unsupported and documented as such in ADR 0009.
- If rejected: rewrite on controller-runtime (manager, reconciler, leader election), widen RBAC to
  list/watch, and re-run RL-T-29 evidence (kind-e2e installs the operator).

## Tests

Existing: `internal/operator/operator_test.go::TestReconcile` and the operator install in the
`kind-e2e` workflow. No behaviour changes with this RFC.
