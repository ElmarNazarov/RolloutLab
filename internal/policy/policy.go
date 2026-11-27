// Package policy holds project execution policy, hard server caps and the deterministic CI gate.
// Deny by default: egress is always denied, unknown verdicts never pass a strict gate.
package policy

import (
	"fmt"
	"slices"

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
)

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

// Validate enforces semantic rules beyond the JSON schema.
func (p Policy) Validate() error {
	if p.Network.Egress != "deny" {
		return domain.E(domain.CodePolicyDenied, "policy %s: lab egress must be deny", p.ID)
	}
	if p.Gate.Mode != "strict" && p.Gate.Mode != "advisory" {
		return domain.E(domain.CodeInvalidInput, "policy %s: gate.mode must be strict or advisory", p.ID)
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
	b := req
	b.MaxWallSeconds = minPos(req.MaxWallSeconds, p.Limits.MaxWallSeconds, HardMaxWallSeconds)
	if b.MaxWallSeconds == 0 {
		b.MaxWallSeconds = DefaultWallSeconds
	}
	b.ParallelLabs = minPos(req.ParallelLabs, p.Limits.MaxParallelLabs, HardMaxParallelLabs)
	if b.ParallelLabs == 0 {
		b.ParallelLabs = DefaultParallelLabs
	}
	cr := req.MaxCandidateRuns
	if cr == 0 {
		cr = DefaultCandidateRuns
	}
	b.MaxCandidateRuns = minPos(cr, p.Limits.MaxCandidateRuns, HardMaxCandidateRuns)
	b.MaxStates = minPos(req.MaxStates, HardMaxStates)
	if b.MaxStates == 0 {
		b.MaxStates = 10_000
	}
	b.MaxTransitions = minPos(req.MaxTransitions, HardMaxTransitions)
	if b.MaxTransitions == 0 {
		b.MaxTransitions = 100
	}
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
	Verdict        domain.Verdict
	Recovery       []domain.RecoveryVerdict
	ForwardOnlyOK  bool // explicit, approved forward-only risk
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
	if p.Recovery.RequireRollbackTested && !in.ForwardOnlyOK {
		ok := slices.Contains(in.Recovery, domain.RecoveryRollbackTested)
		if !ok {
			return fail(ExitInconclusive, "RECOVERY_NOT_TESTED", "policy requires a passing rollback experiment")
		}
	}
	for _, r := range in.Recovery {
		if r == domain.RecoveryUnsafe && !in.ForwardOnlyOK {
			return fail(ExitUnsafe, "RECOVERY_UNSAFE", "a recovery experiment at a required checkpoint failed")
		}
	}
	for _, r := range in.Recovery {
		if r == domain.RecoveryUnknown && (p.Gate.UnknownIsFailure == nil || *p.Gate.UnknownIsFailure) && !in.ForwardOnlyOK {
			return fail(ExitInconclusive, "RECOVERY_UNKNOWN", "a required recovery checkpoint is UNKNOWN")
		}
	}
	if p.Recovery.RequireRestoreTested && !slices.Contains(in.Recovery, domain.RecoveryRestoreTestedWithLoss) {
		return fail(ExitInconclusive, "RESTORE_NOT_TESTED", "policy requires a restore experiment")
	}
	d.Passed, d.ExitCode, d.Outcome = true, ExitOK, "TESTED_PASS"
	d.Reason = "tested candidate, guards and profile only; not a production guarantee"
	return d
}
