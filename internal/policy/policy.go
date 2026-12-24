// Package policy holds project execution policy, hard server caps and the deterministic CI gate.
// Deny by default: egress is always denied, unknown verdicts never pass a strict gate.
package policy

import (
	"fmt"
	"slices"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

type Policy struct {
	APIVersion string `json:"apiVersion" yaml:"apiVersion"`
	Kind       string `json:"kind" yaml:"kind"`
	ID         string `json:"id" yaml:"id"`
	Network    struct {
		Egress string `json:"egress" yaml:"egress"`
	} `json:"network" yaml:"network"`
	Runtimes []string `json:"runtimes,omitempty" yaml:"runtimes,omitempty"`
	Gate     struct {
		Mode             string `json:"mode" yaml:"mode"`
		UnknownIsFailure *bool  `json:"unknownIsFailure,omitempty" yaml:"unknownIsFailure,omitempty"`
	} `json:"gate" yaml:"gate"`
	Recovery struct {
		RequireRollbackTested bool `json:"requireRollbackTested" yaml:"requireRollbackTested"`
		AllowForwardOnly      bool `json:"allowForwardOnly" yaml:"allowForwardOnly"`
		RequireRestoreTested  bool `json:"requireRestoreTested" yaml:"requireRestoreTested"`
	} `json:"recovery" yaml:"recovery"`
	AI struct {
		Provider   string  `json:"provider" yaml:"provider"`
		Model      string  `json:"model,omitempty" yaml:"model,omitempty"`
		MaxTokens  int     `json:"maxTokens,omitempty" yaml:"maxTokens,omitempty"`
		MaxCostUSD float64 `json:"maxCostUsd,omitempty" yaml:"maxCostUsd,omitempty"`
	} `json:"ai" yaml:"ai"`
	Limits struct {
		MaxWallSeconds         int `json:"maxWallSeconds,omitempty" yaml:"maxWallSeconds,omitempty"`
		MaxParallelLabs        int `json:"maxParallelLabs,omitempty" yaml:"maxParallelLabs,omitempty"`
		MaxCandidateRuns       int `json:"maxCandidateRuns,omitempty" yaml:"maxCandidateRuns,omitempty"`
		MaxConcurrentCampaigns int `json:"maxConcurrentCampaigns,omitempty" yaml:"maxConcurrentCampaigns,omitempty"`
	} `json:"limits" yaml:"limits"`
	RequiredApprovals []string `json:"requiredApprovals,omitempty" yaml:"requiredApprovals,omitempty"`
	Retention         struct {
		EvidenceDays int `json:"evidenceDays,omitempty" yaml:"evidenceDays,omitempty"`
		RawDays      int `json:"rawDays,omitempty" yaml:"rawDays,omitempty"`
		AuditDays    int `json:"auditDays,omitempty" yaml:"auditDays,omitempty"`
	} `json:"retention" yaml:"retention"`
}

// Server hard caps (RL-NFR-01/03). Releases and policies can only lower them.
const (
	HardMaxWallSeconds   = 4 * 3600
	HardMaxParallelLabs  = 4
	HardMaxCandidateRuns = 20
	HardMaxStates        = 200_000
	HardMaxTransitions   = 200
	DefaultWallSeconds   = 1800
	DefaultCandidateRuns = 3
	DefaultParallelLabs  = 2
	// Planner search defaults (§10; the same as the IR defaults in crates/ir/src/model.rs).
	DefaultMaxStates      = 10_000
	DefaultMaxTransitions = 100

	HardMaxConcurrentCampaigns = 8
	DefaultConcurrentCampaigns = 2

	// Per-project backlog of campaigns waiting for a worker; a submission beyond it is refused with
	// RESOURCE_LIMIT and the queue status (RL-NFR-08). Set per plane (ROLLOUTLAB_MAX_QUEUED_PER_PROJECT).
	DefaultQueuedCampaigns = 20
	HardMaxQueuedCampaigns = 500

	// Backlog of campaigns waiting for a worker across all projects of a plane: beyond it every
	// submission is shed with a server-scoped RESOURCE_LIMIT (HTTP 503, RL-NFR-08 load shedding).
	// Set per plane (ROLLOUTLAB_MAX_QUEUED_GLOBAL).
	DefaultQueuedCampaignsGlobal = 200
	HardMaxQueuedCampaignsGlobal = 10_000
)

// ConcurrentCampaigns is the effective per-project cap on campaigns running at the same time (RL-NFR-01).
func (p Policy) ConcurrentCampaigns() int {
	if p.Limits.MaxConcurrentCampaigns <= 0 {
		return DefaultConcurrentCampaigns
	}
	return min(p.Limits.MaxConcurrentCampaigns, HardMaxConcurrentCampaigns)
}

// ProjectParallelLabs is the effective cap on open labs across all campaigns of a project
// (maxParallelLabs, bounded by the hard cap; RL-NFR-01).
func (p Policy) ProjectParallelLabs() int {
	if p.Limits.MaxParallelLabs <= 0 {
		return DefaultParallelLabs
	}
	return min(p.Limits.MaxParallelLabs, HardMaxParallelLabs)
}

// Builtin returns the default local policy "test-only-v1".
func Builtin() Policy {
	var p Policy
	p.APIVersion, p.Kind, p.ID = "rolloutlab.io/v1", "Policy", "test-only-v1"
	p.Network.Egress = "deny"
	p.Runtimes = []string{"compose-pg", "compose-pg-rabbitmq", "compose-pg-kafka", "compose-mysql", "kind-pg"}
	p.Gate.Mode = "strict"
	t := true
	p.Gate.UnknownIsFailure = &t
	p.Recovery.RequireRollbackTested = true
	p.AI.Provider = "off"
	p.Limits.MaxWallSeconds = DefaultWallSeconds
	p.Limits.MaxParallelLabs = DefaultParallelLabs
	p.Limits.MaxCandidateRuns = DefaultCandidateRuns
	p.Limits.MaxConcurrentCampaigns = 2
	p.RequiredApprovals = []string{"recipes", "invariants"}
	p.Retention.EvidenceDays, p.Retention.RawDays, p.Retention.AuditDays = 30, 7, 90
	return p
}

// Floor returns p, but never weaker than base on the rules that decide a gate: strict mode,
// UNKNOWN as failure, the recovery requirements, the forward-only permission and the required
// approval classes. Limits keep the stricter (smaller) value. An unapproved registry policy is
// applied with the builtin policy as its floor, so a PR can tighten the policy but relaxing it
// needs a digest-bound human approval of the policy (RL-FR-26).
func (p Policy) Floor(base Policy) Policy {
	out := p
	if base.Gate.Mode == "strict" {
		out.Gate.Mode = "strict"
	}
	if base.Gate.UnknownIsFailure != nil && *base.Gate.UnknownIsFailure {
		t := true
		out.Gate.UnknownIsFailure = &t
	}
	out.Recovery.RequireRollbackTested = p.Recovery.RequireRollbackTested || base.Recovery.RequireRollbackTested
	out.Recovery.RequireRestoreTested = p.Recovery.RequireRestoreTested || base.Recovery.RequireRestoreTested
	out.Recovery.AllowForwardOnly = p.Recovery.AllowForwardOnly && base.Recovery.AllowForwardOnly
	out.RequiredApprovals = slices.Clone(p.RequiredApprovals)
	for _, c := range base.RequiredApprovals {
		if !slices.Contains(out.RequiredApprovals, c) {
			out.RequiredApprovals = append(out.RequiredApprovals, c)
		}
	}
	out.Network.Egress = "deny"
	out.Limits.MaxWallSeconds = minPos(p.Limits.MaxWallSeconds, base.Limits.MaxWallSeconds)
	out.Limits.MaxParallelLabs = minPos(p.Limits.MaxParallelLabs, base.Limits.MaxParallelLabs)
	out.Limits.MaxCandidateRuns = minPos(p.Limits.MaxCandidateRuns, base.Limits.MaxCandidateRuns)
	out.Limits.MaxConcurrentCampaigns = minPos(p.Limits.MaxConcurrentCampaigns, base.Limits.MaxConcurrentCampaigns)
	return out
}

// Validate enforces semantic rules beyond the JSON schema.
func (p Policy) Validate() error {
	if p.Network.Egress != "deny" {
		return domain.E(domain.CodePolicyDenied, "policy %s: lab egress must be deny", p.ID)
	}
	if p.Gate.Mode != "strict" && p.Gate.Mode != "advisory" {
		return domain.E(domain.CodeInvalidInput, "policy %s: gate.mode must be strict or advisory", p.ID)
	}
	// §8.4: "Unknown tests block strict gate"; a strict gate can never treat UNKNOWN as pass.
	if p.Gate.Mode == "strict" && p.Gate.UnknownIsFailure != nil && !*p.Gate.UnknownIsFailure {
		return domain.E(domain.CodePolicyDenied, "policy %s: gate.unknownIsFailure:false is not allowed with gate.mode strict", p.ID)
	}
	switch p.AI.Provider {
	case "", "off", "local", "openai", "anthropic":
	default:
		return domain.E(domain.CodeInvalidInput, "policy %s: unknown ai provider", p.ID)
	}
	return nil
}

// RuntimeAllowed checks whether a runtime profile may be used.
func (p Policy) RuntimeAllowed(rt string) bool {
	return len(p.Runtimes) == 0 || slices.Contains(p.Runtimes, rt)
}

// RequiresApproval reports whether the policy requires approval of a resource class.
func (p Policy) RequiresApproval(class string) bool {
	return slices.Contains(p.RequiredApprovals, class)
}

func orDefault(v, def int) int {
	if v <= 0 {
		return def
	}
	return v
}

func minPos(vals ...int) int {
	m := 0
	for _, v := range vals {
		if v > 0 && (m == 0 || v < m) {
			m = v
		}
	}
	return m
}

// Budget is the effective, server-enforced campaign budget.
type Budget struct {
	MaxPlans         int `json:"maxPlans"`
	MaxStates        int `json:"maxStates"`
	MaxTransitions   int `json:"maxTransitions"`
	MaxWallSeconds   int `json:"maxWallSeconds"`
	ParallelLabs     int `json:"parallelLabs"`
	MaxCandidateRuns int `json:"maxCandidateRuns"`
	SolverTimeoutMs  int `json:"solverTimeoutMs"`
}

// Effective clamps a requested budget by policy limits and hard caps.
func (p Policy) Effective(req Budget) Budget {
	// An unset (or non-positive) request field takes its default first; only then do the policy
	// limit and the hard cap clamp it. (Defaulting after the clamp could never fire: minPos always
	// returns the positive hard cap, so unset fields silently got the cap.)
	b := req
	b.MaxWallSeconds = minPos(orDefault(req.MaxWallSeconds, DefaultWallSeconds), p.Limits.MaxWallSeconds, HardMaxWallSeconds)
	b.ParallelLabs = minPos(orDefault(req.ParallelLabs, DefaultParallelLabs), p.Limits.MaxParallelLabs, HardMaxParallelLabs)
	b.MaxCandidateRuns = minPos(orDefault(req.MaxCandidateRuns, DefaultCandidateRuns), p.Limits.MaxCandidateRuns, HardMaxCandidateRuns)
	b.MaxStates = minPos(orDefault(req.MaxStates, DefaultMaxStates), HardMaxStates)
	b.MaxTransitions = minPos(orDefault(req.MaxTransitions, DefaultMaxTransitions), HardMaxTransitions)
	if b.MaxPlans <= 0 || b.MaxPlans > 200 {
		b.MaxPlans = 20
	}
	if b.SolverTimeoutMs <= 0 || b.SolverTimeoutMs > 60_000 {
		b.SolverTimeoutMs = 5_000
	}
	return b
}

// Exit codes (§9, §17.1).
const (
	ExitOK           = 0
	ExitPolicy       = 2
	ExitUnsafe       = 3
	ExitInconclusive = 4
	ExitInfra        = 5
)

// GateInput is what the deterministic gate decides on.
type GateInput struct {
	Verdict  domain.Verdict
	Recovery []domain.RecoveryVerdict
	// ForwardOnlyOK reports a recorded, digest-bound human approval of forward-only risk. It only has
	// effect when the policy itself sets recovery.allowForwardOnly, and it only waives the
	// rollback-tested requirement: UNSAFE and UNKNOWN recovery still block.
	ForwardOnlyOK  bool
	SignatureValid bool
	ScopeMatches   bool
}

// GateDecision is machine-readable; Reason is informational only.
type GateDecision struct {
	Passed   bool   `json:"passed"`
	ExitCode int    `json:"exitCode"`
	Mode     string `json:"mode"`
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason"`
}

// FailClosed turns an incomplete decision (zero value, or missing mode/outcome, e.g. a result stored
// before the gate ran) into a blocking INCONCLUSIVE decision. Complete decisions are returned unchanged.
func (d GateDecision) FailClosed() GateDecision {
	if d.Mode != "" && d.Outcome != "" {
		return d
	}
	return GateDecision{Passed: false, ExitCode: ExitInconclusive, Mode: "strict", Outcome: "NO_GATE_DECISION",
		Reason: "no complete gate decision was recorded; nothing is treated as passed"}
}

// OutcomeExit maps a gate outcome to its strict CI exit code. An ADVISORY_ prefix is ignored, so an
// advisory decision maps to the code the same outcome has in strict mode. Unknown outcomes are 4.
func OutcomeExit(outcome string) int {
	switch strings.TrimPrefix(outcome, "ADVISORY_") {
	case "TESTED_PASS":
		return ExitOK
	case "INVALID_EVIDENCE", "INVALID_POLICY":
		return ExitPolicy
	case string(domain.VerdictModelUnsafe), string(domain.VerdictObservedUnsafe), "RECOVERY_UNSAFE":
		return ExitUnsafe
	case string(domain.VerdictInfraError):
		return ExitInfra
	default:
		return ExitInconclusive
	}
}

// StrictResult is the strict reading of a stored decision, shared by every surface that mirrors a gate
// (CLI, MCP, operator; RL-FR-22, RL-FR-35). It passes only a complete, consistent TESTED_PASS (passed,
// exit 0) recorded in strict or advisory mode. Anything else is blocking with a non-zero exit code: the
// recorded one, or, for an advisory decision (recorded exit 0), the strict code of its outcome, so an
// ADVISORY_OBSERVED_UNSAFE decision is 3 everywhere. Never (false, 0).
func (d GateDecision) StrictResult() (passed bool, exitCode int) {
	d = d.FailClosed()
	if d.Mode != "strict" && d.Mode != "advisory" {
		return false, ExitInconclusive
	}
	if d.Passed && d.ExitCode == ExitOK && d.Outcome == "TESTED_PASS" {
		return true, ExitOK
	}
	if strings.TrimPrefix(d.Outcome, "ADVISORY_") == "TESTED_PASS" {
		return false, ExitInconclusive // inconsistent: TESTED_PASS without passed=true and exit 0
	}
	if d.ExitCode != ExitOK {
		return false, d.ExitCode
	}
	if code := OutcomeExit(d.Outcome); code != ExitOK {
		return false, code
	}
	return false, ExitInconclusive
}

// CampaignGate derives the mirrored strict gate of a campaign from its state, verdict and stored gate.
// A stored passing gate counts only when the campaign is COMPLETED with verdict TESTED_PASS: a gate left
// over from an interrupted attempt (FAILED, CANCELLED, requeued) or read during PACKAGING never passes
// (RL-FR-22, RL-FR-26). A stored blocking gate keeps its strict exit code. Otherwise the code comes from
// the campaign: POLICY_DENIED 2, FAILED or INFRA_ERROR 5, anything else 4. Never (false, 0).
func CampaignGate(state domain.CampaignState, verdict domain.Verdict, stored *GateDecision) (passed bool, exitCode int) {
	if stored != nil {
		p, code := stored.StrictResult()
		if p && state == domain.StateCompleted && verdict == domain.VerdictTestedPass {
			return true, ExitOK
		}
		if !p {
			return false, code
		}
	}
	switch {
	case state == domain.StatePolicyDenied:
		return false, ExitPolicy
	case state == domain.StateFailed || verdict == domain.VerdictInfraError:
		return false, ExitInfra
	default:
		return false, ExitInconclusive
	}
}

// Decide is the strict/advisory CI gate decision. Unknown is never pass.
func (p Policy) Decide(in GateInput) GateDecision {
	mode := p.Gate.Mode
	if mode == "" {
		mode = "strict"
	}
	d := GateDecision{Mode: mode}
	fail := func(code int, outcome, reason string) GateDecision {
		d.Passed, d.Outcome, d.Reason = false, outcome, reason
		d.ExitCode = code
		if mode == "advisory" {
			// Advisory never blocks the pipeline, but it never reports pass either.
			d.ExitCode = ExitOK
			d.Outcome = "ADVISORY_" + outcome
		}
		return d
	}
	if !in.SignatureValid || !in.ScopeMatches {
		return fail(ExitPolicy, "INVALID_EVIDENCE", "bundle signature or scope does not match the release under review")
	}
	switch in.Verdict {
	case domain.VerdictTestedPass:
	case domain.VerdictModelUnsafe, domain.VerdictObservedUnsafe:
		return fail(ExitUnsafe, string(in.Verdict), "known failing condition in the tested or modeled scope")
	case domain.VerdictInfraError:
		return fail(ExitInfra, "INFRA_ERROR", "lab infrastructure error; nothing was verified")
	default:
		return fail(ExitInconclusive, string(in.Verdict), fmt.Sprintf("%s is not a tested pass", in.Verdict))
	}
	// A forward-only exception counts only when the policy permits it AND a human approved it.
	forward := in.ForwardOnlyOK && p.Recovery.AllowForwardOnly
	for _, r := range in.Recovery {
		if r == domain.RecoveryUnsafe {
			return fail(ExitUnsafe, "RECOVERY_UNSAFE", "a recovery experiment at a required checkpoint failed")
		}
	}
	// UNKNOWN always blocks: unknownIsFailure:false is rejected for strict gates by Validate, and an
	// advisory gate never reports pass anyway.
	for _, r := range in.Recovery {
		if r == domain.RecoveryUnknown {
			return fail(ExitInconclusive, "RECOVERY_UNKNOWN", "a required recovery checkpoint is UNKNOWN")
		}
	}
	if p.Recovery.RequireRollbackTested && !forward {
		if !slices.Contains(in.Recovery, domain.RecoveryRollbackTested) {
			return fail(ExitInconclusive, "RECOVERY_NOT_TESTED", "policy requires a passing rollback experiment")
		}
	}
	if p.Recovery.RequireRestoreTested && !slices.Contains(in.Recovery, domain.RecoveryRestoreTestedWithLoss) {
		return fail(ExitInconclusive, "RESTORE_NOT_TESTED", "policy requires a restore experiment")
	}
	d.Passed, d.ExitCode, d.Outcome = true, ExitOK, "TESTED_PASS"
	d.Reason = "tested candidate, guards and profile only; not a production guarantee"
	if forward && !slices.Contains(in.Recovery, domain.RecoveryRollbackTested) {
		d.Reason += "; rollback not tested: approved forward-only exception"
	}
	return d
}
