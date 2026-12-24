# 0009 Kubernetes operator without controller-runtime

Status: accepted by the implementer (RL-FR-35, RL-T-29); the deviation from the technical
specification is proposed to the owner in RFC 0004 (internal).

**Context.** The operator reconciles one namespaced custom resource (`RehearsalRun`,
`rolloutlab.io/v1alpha1`) into RolloutLab campaigns and mirrors their state, verdict, gate and
evidence digest into the status subresource. §9 asks for minimal cluster rights and forbids a
user-supplied API server URL. The technical specification §6 (private) names controller-runtime.

**Decision.** A small reconciler on `net/http`: in-cluster configuration only
(`KUBERNETES_SERVICE_HOST`, service-account CA and token), list of `rehearsalruns` in the operator's
own namespace on a fixed interval, JSON merge patch of `/status`, campaign start idempotent by
resource UID and bound to the spec digest. One replica; no leader election.

**Consequences.** RBAC is get/list on `rehearsalruns` and patch on `rehearsalruns/status` in one
namespace (the chart granted watch and update too until 2026-12-22; they were never used and were
removed); no watch cache. Status lags by up to one polling interval (10 s). Running two replicas is
unsupported (idempotency by UID prevents a second campaign, but API calls double). The whole loop
is unit-tested against a fake API server.

**Alternatives.** controller-runtime (watch-driven, leader election and metrics, larger dependency
and RBAC footprint); client-go informers (watch cache and list/watch RBAC without the manager).
