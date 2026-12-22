package policy

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RL-NFR-01: the per-project cap on open labs defaults when unset (or non-positive), keeps a smaller
// policy value and never exceeds the server hard cap.
func TestProjectParallelLabsClamped(t *testing.T) {
	cases := []struct {
		name  string
		limit int
		want  int
	}{
		{"unset", 0, DefaultParallelLabs},
		{"negative", -3, DefaultParallelLabs},
		{"within-cap", 1, 1},
		{"at-cap", HardMaxParallelLabs, HardMaxParallelLabs},
		{"above-cap", 99, HardMaxParallelLabs},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var p Policy
			p.Limits.MaxParallelLabs = tc.limit
			if got := p.ProjectParallelLabs(); got != tc.want {
				t.Fatalf("ProjectParallelLabs(%d) = %d, want %d", tc.limit, got, tc.want)
			}
		})
	}
}

// RL-NFR-01: a project can lower the concurrent campaign cap below the default.
func TestConcurrentCampaignsKeepsLowerPolicyValue(t *testing.T) {
	var p Policy
	p.Limits.MaxConcurrentCampaigns = 1
	if got := p.ConcurrentCampaigns(); got != 1 {
		t.Fatalf("ConcurrentCampaigns = %d, want 1", got)
	}
	p.Limits.MaxConcurrentCampaigns = -1
	if got := p.ConcurrentCampaigns(); got != DefaultConcurrentCampaigns {
		t.Fatalf("negative cap: ConcurrentCampaigns = %d, want default %d", got, DefaultConcurrentCampaigns)
	}
}

// RL-FR-26: the floor only enforces what the base enforces. A non-strict base, or a base that does not
// set unknownIsFailure, leaves the registry policy's own (validated) gate settings as they are, while
// egress is denied and limits keep the stricter positive value whatever the base says.
func TestFloorOnlyEnforcesWhatBaseEnforces(t *testing.T) {
	var base Policy
	base.Gate.Mode = "advisory"
	base.Limits.MaxWallSeconds = 600
	base.Limits.MaxParallelLabs = 0 // unset in base: the policy value stays
	base.RequiredApprovals = []string{"recipes"}

	p := Builtin()
	p.Network.Egress = "allow"
	p.Limits.MaxWallSeconds = 1200
	p.Limits.MaxParallelLabs = 3
	p.Limits.MaxCandidateRuns = 0
	p.Limits.MaxConcurrentCampaigns = 0
	got := p.Floor(base)
	if got.Gate.Mode != "strict" {
		t.Fatalf("a strict policy must stay strict under an advisory base: %q", got.Gate.Mode)
	}
	if got.Gate.UnknownIsFailure == nil || !*got.Gate.UnknownIsFailure {
		t.Fatalf("policy unknownIsFailure:true lost under a base without it: %v", got.Gate.UnknownIsFailure)
	}
	if got.Network.Egress != "deny" {
		t.Fatalf("Floor must always deny egress, got %q", got.Network.Egress)
	}
	if got.Limits.MaxWallSeconds != 600 || got.Limits.MaxParallelLabs != 3 {
		t.Fatalf("limits must keep the smaller positive value: %+v", got.Limits)
	}
	if got.Limits.MaxCandidateRuns != 0 || got.Limits.MaxConcurrentCampaigns != 0 {
		t.Fatalf("limits unset on both sides must stay unset (server defaults apply): %+v", got.Limits)
	}
	if len(got.RequiredApprovals) != 2 {
		t.Fatalf("a base approval class already present must not be duplicated: %v", got.RequiredApprovals)
	}

	adv := Builtin()
	adv.Gate.Mode = "advisory"
	adv.Gate.UnknownIsFailure = nil
	f := false
	base.Gate.UnknownIsFailure = &f
	got = adv.Floor(base)
	if got.Gate.Mode != "advisory" || got.Gate.UnknownIsFailure != nil {
		t.Fatalf("a base that enforces nothing must not change the gate: %+v", got.Gate)
	}
	// Even when the floored policy is advisory, its gate never reports pass on a non-pass verdict.
	if d := got.Decide(GateInput{Verdict: domain.VerdictNoTestedPlan, SignatureValid: true, ScopeMatches: true}); d.Passed {
		t.Fatalf("advisory floor result reported pass: %+v", d)
	}
}

// RL-FR-26: Floor does not alias the approval slice of the registry policy, so appending the base
// classes never mutates the caller's policy.
func TestFloorDoesNotMutateInput(t *testing.T) {
	p := Builtin()
	p.RequiredApprovals = make([]string, 1, 8)
	p.RequiredApprovals[0] = "contracts"
	_ = p.Floor(Builtin())
	if got := p.RequiredApprovals[:cap(p.RequiredApprovals)][1]; got != "" {
		t.Fatalf("Floor wrote %q into the input approval slice", got)
	}
}

// RL-FR-26, §8.4: Validate rejects unknown gate modes and AI providers with INVALID_INPUT, egress other
// than deny with POLICY_DENIED, and accepts every documented provider.
func TestValidateRules(t *testing.T) {
	strictNil := Builtin()
	strictNil.Gate.UnknownIsFailure = nil
	cases := []struct {
		name string
		mut  func(*Policy)
		code domain.Code // "" means valid
	}{
		{"builtin", func(*Policy) {}, ""},
		{"strict-unknownIsFailure-unset", func(p *Policy) { p.Gate.UnknownIsFailure = nil }, ""},
		{"advisory", func(p *Policy) { p.Gate.Mode = "advisory" }, ""},
		{"empty-mode", func(p *Policy) { p.Gate.Mode = "" }, domain.CodeInvalidInput},
		{"lenient-mode", func(p *Policy) { p.Gate.Mode = "lenient" }, domain.CodeInvalidInput},
		{"egress-empty", func(p *Policy) { p.Network.Egress = "" }, domain.CodePolicyDenied},
		{"egress-allow", func(p *Policy) { p.Network.Egress = "allow" }, domain.CodePolicyDenied},
		{"provider-empty", func(p *Policy) { p.AI.Provider = "" }, ""},
		{"provider-off", func(p *Policy) { p.AI.Provider = "off" }, ""},
		{"provider-local", func(p *Policy) { p.AI.Provider = "local" }, ""},
		{"provider-openai", func(p *Policy) { p.AI.Provider = "openai" }, ""},
		{"provider-anthropic", func(p *Policy) { p.AI.Provider = "anthropic" }, ""},
		{"provider-unknown", func(p *Policy) { p.AI.Provider = "somecloud" }, domain.CodeInvalidInput},
		{"provider-case", func(p *Policy) { p.AI.Provider = "OpenAI" }, domain.CodeInvalidInput},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := Builtin()
			tc.mut(&p)
			err := p.Validate()
			if tc.code == "" {
				if err != nil {
					t.Fatalf("valid policy rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("invalid policy accepted: %+v", p)
			}
			if got := domain.CodeOf(err); got != tc.code {
				t.Fatalf("code = %s, want %s (%v)", got, tc.code, err)
			}
		})
	}
}

// RL-FR-07: an empty runtime list allows every profile; a non-empty list allows only its entries.
func TestRuntimeAllowed(t *testing.T) {
	var open Policy
	if !open.RuntimeAllowed("anything") {
		t.Fatal("empty runtime list must allow every profile")
	}
	p := Builtin()
	if !p.RuntimeAllowed("compose-pg") || !p.RuntimeAllowed("kind-pg") {
		t.Fatal("builtin runtime rejected")
	}
	for _, rt := range []string{"", "compose-PG", "prod-cluster"} {
		if p.RuntimeAllowed(rt) {
			t.Fatalf("runtime %q allowed by the builtin policy", rt)
		}
	}
}

// RL-NFR-01/03: a request inside every cap is kept; plans and solver timeout use their defaults when
// unset or out of range, and are kept at the inclusive bounds.
func TestEffectiveBudgetKeepsValidRequest(t *testing.T) {
	p := Builtin()
	req := Budget{MaxPlans: 7, MaxStates: 500, MaxTransitions: 40, MaxWallSeconds: 60, ParallelLabs: 1, MaxCandidateRuns: 2, SolverTimeoutMs: 250}
	if got := p.Effective(req); got != req {
		t.Fatalf("a request inside every cap changed: got %+v, want %+v", got, req)
	}
	cases := []struct {
		name          string
		plans, solver int
		wantP, wantS  int
	}{
		{"unset", 0, 0, 20, 5_000},
		{"negative", -1, -1, 20, 5_000},
		{"lower-bound", 1, 1, 1, 1},
		{"upper-bound", 200, 60_000, 200, 60_000},
		{"above", 201, 60_001, 20, 5_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := p.Effective(Budget{MaxPlans: tc.plans, SolverTimeoutMs: tc.solver})
			if b.MaxPlans != tc.wantP || b.SolverTimeoutMs != tc.wantS {
				t.Fatalf("plans/solver = %d/%d, want %d/%d", b.MaxPlans, b.SolverTimeoutMs, tc.wantP, tc.wantS)
			}
		})
	}
}

// RL-NFR-01/03: an unset candidate-run request gets the default, then the policy limit and the hard cap
// apply; a policy without limits is still bounded by the hard caps.
func TestEffectiveCandidateRunsAndHardCaps(t *testing.T) {
	var none Policy // no policy limits at all
	b := none.Effective(Budget{})
	if b.MaxCandidateRuns != DefaultCandidateRuns {
		t.Fatalf("unset candidate runs = %d, want default %d", b.MaxCandidateRuns, DefaultCandidateRuns)
	}
	b = none.Effective(Budget{MaxWallSeconds: 1 << 30, ParallelLabs: 1 << 10, MaxCandidateRuns: 1 << 10, MaxStates: 1 << 30, MaxTransitions: 1 << 20})
	if b.MaxWallSeconds != HardMaxWallSeconds || b.ParallelLabs != HardMaxParallelLabs || b.MaxCandidateRuns != HardMaxCandidateRuns ||
		b.MaxStates != HardMaxStates || b.MaxTransitions != HardMaxTransitions {
		t.Fatalf("hard caps not applied without policy limits: %+v", b)
	}
	tight := Builtin()
	tight.Limits.MaxCandidateRuns = 1
	if b := tight.Effective(Budget{}); b.MaxCandidateRuns != 1 {
		t.Fatalf("policy limit below the default must win: %d", b.MaxCandidateRuns)
	}
	// Whatever is requested, nothing exceeds a hard cap or drops to zero.
	for _, req := range []Budget{{}, {MaxWallSeconds: -5, ParallelLabs: -1, MaxCandidateRuns: -1, MaxStates: -1, MaxTransitions: -1}} {
		for _, pol := range []Policy{none, Builtin(), tight} {
			b := pol.Effective(req)
			if b.MaxWallSeconds <= 0 || b.MaxWallSeconds > HardMaxWallSeconds || b.ParallelLabs <= 0 || b.ParallelLabs > HardMaxParallelLabs ||
				b.MaxCandidateRuns <= 0 || b.MaxCandidateRuns > HardMaxCandidateRuns || b.MaxStates <= 0 || b.MaxStates > HardMaxStates ||
				b.MaxTransitions <= 0 || b.MaxTransitions > HardMaxTransitions {
				t.Fatalf("budget out of bounds for %+v under %s: %+v", req, pol.ID, b)
			}
		}
	}
}

// §10 planner budget defaults and RL-NFR-01/03: a field the request leaves unset gets the documented
// default (10k abstract states, max 100 transitions, 1800 s wall clock, 2 parallel labs), the same as
// the planner IR defaults in crates/ir/src/model.rs, never the larger hard cap; policy limits below
// the default still win.
func TestEffectiveAppliesDefaultsBeforeClamping(t *testing.T) {
	var none Policy
	b := none.Effective(Budget{})
	if b.MaxStates != 10_000 || b.MaxTransitions != 100 || b.MaxWallSeconds != DefaultWallSeconds || b.ParallelLabs != DefaultParallelLabs {
		t.Fatalf("unset budget fields must get the documented defaults, got %+v", b)
	}
	tight := Builtin()
	tight.Limits.MaxWallSeconds = 60
	tight.Limits.MaxParallelLabs = 1
	if b := tight.Effective(Budget{}); b.MaxWallSeconds != 60 || b.ParallelLabs != 1 {
		t.Fatalf("policy limits below the defaults must win: %+v", b)
	}
}

// §9, §17.1: every gate outcome maps to its strict CI exit code; the ADVISORY_ prefix is ignored and
// anything unrecognised (UNKNOWN, NO_TESTED_PLAN, a typo) is INCONCLUSIVE (4), never 0.
func TestOutcomeExit(t *testing.T) {
	cases := map[string]int{
		"TESTED_PASS":                   ExitOK,
		"ADVISORY_TESTED_PASS":          ExitOK,
		"INVALID_EVIDENCE":              ExitPolicy,
		"INVALID_POLICY":                ExitPolicy,
		"ADVISORY_INVALID_POLICY":       ExitPolicy,
		"MODEL_UNSAFE":                  ExitUnsafe,
		"OBSERVED_UNSAFE":               ExitUnsafe,
		"ADVISORY_MODEL_UNSAFE":         ExitUnsafe,
		"RECOVERY_UNSAFE":               ExitUnsafe,
		"ADVISORY_RECOVERY_UNSAFE":      ExitUnsafe,
		"INFRA_ERROR":                   ExitInfra,
		"ADVISORY_INFRA_ERROR":          ExitInfra,
		"INCONCLUSIVE":                  ExitInconclusive,
		"NO_TESTED_PLAN":                ExitInconclusive,
		"MODEL_ONLY":                    ExitInconclusive,
		"RECOVERY_UNKNOWN":              ExitInconclusive,
		"RECOVERY_NOT_TESTED":           ExitInconclusive,
		"RESTORE_NOT_TESTED":            ExitInconclusive,
		"NO_GATE_DECISION":              ExitInconclusive,
		"":                              ExitInconclusive,
		"tested_pass":                   ExitInconclusive,
		"ADVISORY_ADVISORY_TESTED_PASS": ExitInconclusive,
	}
	for outcome, want := range cases {
		if got := OutcomeExit(outcome); got != want {
			t.Errorf("OutcomeExit(%q) = %d, want %d", outcome, got, want)
		}
	}
}

// RL-FR-22: a stored advisory TESTED_PASS that is not marked passed is inconsistent and never passes.
func TestStrictResultInconsistentAdvisoryPass(t *testing.T) {
	d := GateDecision{Passed: false, ExitCode: ExitOK, Mode: "advisory", Outcome: "ADVISORY_TESTED_PASS"}
	if pass, exit := d.StrictResult(); pass || exit != ExitInconclusive {
		t.Fatalf("got (%v, %d), want (false, %d)", pass, exit, ExitInconclusive)
	}
	// A recorded non-zero exit code is kept as the strict code of a blocking decision.
	d = GateDecision{Passed: false, ExitCode: ExitInfra, Mode: "strict", Outcome: "INFRA_ERROR"}
	if pass, exit := d.StrictResult(); pass || exit != ExitInfra {
		t.Fatalf("got (%v, %d), want (false, %d)", pass, exit, ExitInfra)
	}
}

// RL-FR-22 ("unknown is never pass"): a policy without gate.mode decides as strict and blocks.
func TestDecideEmptyModeIsStrict(t *testing.T) {
	p := Builtin()
	p.Gate.Mode = ""
	d := p.Decide(GateInput{Verdict: domain.VerdictNoTestedPlan, SignatureValid: true, ScopeMatches: true})
	if d.Mode != "strict" || d.Passed || d.ExitCode != ExitInconclusive || d.Outcome != "NO_TESTED_PLAN" {
		t.Fatalf("empty mode did not decide strictly: %+v", d)
	}
	if d := p.Decide(GateInput{Verdict: domain.VerdictTestedPass, SignatureValid: true, ScopeMatches: false}); d.Mode != "strict" || d.ExitCode != ExitPolicy {
		t.Fatalf("scope mismatch under empty mode: %+v", d)
	}
}

// RL-FR-22, RL-T-09: every non-pass verdict blocks a strict gate with its own outcome and exit code,
// and the same verdicts under advisory keep exit 0 but are never reported as passed.
func TestDecideVerdictTable(t *testing.T) {
	cases := []struct {
		v       domain.Verdict
		exit    int
		outcome string
	}{
		{domain.VerdictModelUnsafe, ExitUnsafe, "MODEL_UNSAFE"},
		{domain.VerdictObservedUnsafe, ExitUnsafe, "OBSERVED_UNSAFE"},
		{domain.VerdictInfraError, ExitInfra, "INFRA_ERROR"},
		{domain.VerdictInconclusive, ExitInconclusive, "INCONCLUSIVE"},
		{domain.VerdictNoTestedPlan, ExitInconclusive, "NO_TESTED_PLAN"},
		{domain.VerdictModelOnly, ExitInconclusive, "MODEL_ONLY"},
		{domain.VerdictUnsupported, ExitInconclusive, "UNSUPPORTED"},
		{domain.VerdictPending, ExitInconclusive, "PENDING"},
		{domain.Verdict(""), ExitInconclusive, ""},
		{domain.Verdict("UNKNOWN"), ExitInconclusive, "UNKNOWN"},
	}
	strict := Builtin()
	adv := Builtin()
	adv.Gate.Mode = "advisory"
	for _, tc := range cases {
		in := passIn(domain.RecoveryRollbackTested)
		in.Verdict = tc.v
		d := strict.Decide(in)
		if d.Passed || d.ExitCode != tc.exit || d.Outcome != tc.outcome || d.Mode != "strict" {
			t.Errorf("strict %q: %+v", tc.v, d)
		}
		if pass, exit := d.StrictResult(); pass || exit != tc.exit {
			t.Errorf("strict %q StrictResult = (%v, %d)", tc.v, pass, exit)
		}
		a := adv.Decide(in)
		if a.Passed || a.ExitCode != ExitOK || a.Outcome != "ADVISORY_"+tc.outcome {
			t.Errorf("advisory %q: %+v", tc.v, a)
		}
		if pass, exit := a.StrictResult(); pass || exit != tc.exit {
			t.Errorf("advisory %q StrictResult = (%v, %d), want (false, %d)", tc.v, pass, exit, tc.exit)
		}
	}
}

// RL-FR-22 (§8.4 recovery): requireRestoreTested blocks a tested pass until a restore experiment with
// declared loss is recorded; rollback evidence alone does not satisfy it.
func TestDecideRequiresRestoreEvidence(t *testing.T) {
	p := Builtin()
	p.Recovery.RequireRestoreTested = true
	d := p.Decide(passIn(domain.RecoveryRollbackTested))
	if d.Passed || d.ExitCode != ExitInconclusive || d.Outcome != "RESTORE_NOT_TESTED" {
		t.Fatalf("pass without restore evidence: %+v", d)
	}
	d = p.Decide(passIn(domain.RecoveryRollbackTested, domain.RecoveryRestoreTestedWithLoss))
	if !d.Passed || d.ExitCode != ExitOK || d.Outcome != "TESTED_PASS" {
		t.Fatalf("restore + rollback evidence should pass: %+v", d)
	}
	p.Gate.Mode = "advisory"
	d = p.Decide(passIn(domain.RecoveryRollbackTested))
	if d.Passed || d.ExitCode != ExitOK || d.Outcome != "ADVISORY_RESTORE_NOT_TESTED" {
		t.Fatalf("advisory restore gap: %+v", d)
	}
	// A restore experiment never substitutes for the rollback requirement.
	p.Gate.Mode = "strict"
	if d := p.Decide(passIn(domain.RecoveryRestoreTestedWithLoss)); d.Passed || d.Outcome != "RECOVERY_NOT_TESTED" {
		t.Fatalf("restore evidence waived the rollback requirement: %+v", d)
	}
}

// RL-FR-22: the pass reason states its scope, and an approved forward-only pass says rollback was not
// tested; a forward-only approval with rollback evidence present does not add that note.
func TestDecidePassReason(t *testing.T) {
	p := Builtin()
	p.Recovery.AllowForwardOnly = true
	in := passIn(domain.RecoveryForwardTested)
	in.ForwardOnlyOK = true
	d := p.Decide(in)
	if !d.Passed || !strings.Contains(d.Reason, "not a production guarantee") || !strings.Contains(d.Reason, "forward-only exception") {
		t.Fatalf("forward-only pass reason: %+v", d)
	}
	in = passIn(domain.RecoveryRollbackTested)
	in.ForwardOnlyOK = true
	if d := p.Decide(in); !d.Passed || strings.Contains(d.Reason, "forward-only") {
		t.Fatalf("rollback-tested pass must not claim a forward-only exception: %+v", d)
	}
	// A policy that does not require rollback passes without recovery evidence, still scoped.
	var lax Policy
	lax.Gate.Mode = "strict"
	if d := lax.Decide(passIn()); !d.Passed || d.ExitCode != ExitOK || strings.Contains(d.Reason, "forward-only") {
		t.Fatalf("no-recovery-requirement pass: %+v", d)
	}
}

// RL-FR-22: a scope mismatch with a valid signature is still INVALID_EVIDENCE (exit 2), before any verdict.
func TestDecideScopeMismatch(t *testing.T) {
	in := passIn(domain.RecoveryRollbackTested)
	in.ScopeMatches = false
	d := Builtin().Decide(in)
	if d.Passed || d.ExitCode != ExitPolicy || d.Outcome != "INVALID_EVIDENCE" {
		t.Fatalf("scope mismatch: %+v", d)
	}
}

// RL-FR-22, RL-FR-26: a stored blocking gate keeps its own strict code even for a COMPLETED campaign
// with verdict TESTED_PASS, and a cancelled campaign never passes.
func TestCampaignGateStoredBlockingWins(t *testing.T) {
	restore := Builtin()
	restore.Recovery.RequireRestoreTested = true
	blocked := restore.Decide(passIn(domain.RecoveryRollbackTested))
	if p, code := CampaignGate(domain.StateCompleted, domain.VerdictTestedPass, &blocked); p || code != ExitInconclusive {
		t.Fatalf("got (%v, %d)", p, code)
	}
	zero := GateDecision{}
	if p, code := CampaignGate(domain.StateCompleted, domain.VerdictTestedPass, &zero); p || code != ExitInconclusive {
		t.Fatalf("zero stored gate: got (%v, %d)", p, code)
	}
	for _, st := range []domain.CampaignState{domain.StateCancelled, domain.StateBudgetExhausted, domain.StateRetrying, domain.CampaignState("")} {
		if p, code := CampaignGate(st, domain.VerdictTestedPass, nil); p || code == ExitOK {
			t.Fatalf("%q without gate: got (%v, %d)", st, p, code)
		}
	}
}
