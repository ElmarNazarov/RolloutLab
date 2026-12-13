package policy

import (
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

func TestGateNeverPassesUnknown(t *testing.T) {
	p := Builtin()
	for _, v := range []domain.Verdict{domain.VerdictInconclusive, domain.VerdictModelOnly, domain.VerdictNoTestedPlan, domain.VerdictUnsupported, domain.VerdictPending} {
		d := p.Decide(GateInput{Verdict: v, SignatureValid: true, ScopeMatches: true})
		if d.Passed || d.ExitCode != ExitInconclusive {
			t.Fatalf("%s: %+v", v, d)
		}
	}
	if d := p.Decide(GateInput{Verdict: domain.VerdictObservedUnsafe, SignatureValid: true, ScopeMatches: true}); d.ExitCode != ExitUnsafe {
		t.Fatal(d)
	}
	if d := p.Decide(GateInput{Verdict: domain.VerdictInfraError, SignatureValid: true, ScopeMatches: true}); d.ExitCode != ExitInfra {
		t.Fatal(d)
	}
	if d := p.Decide(GateInput{Verdict: domain.VerdictTestedPass, SignatureValid: true, ScopeMatches: true}); d.Passed {
		t.Fatal("pass without rollback evidence under strict recovery policy")
	}
	d := p.Decide(GateInput{Verdict: domain.VerdictTestedPass, Recovery: []domain.RecoveryVerdict{domain.RecoveryRollbackTested}, SignatureValid: true, ScopeMatches: true})
	if !d.Passed || d.ExitCode != ExitOK {
		t.Fatal(d)
	}
	if d := p.Decide(GateInput{Verdict: domain.VerdictTestedPass, Recovery: []domain.RecoveryVerdict{domain.RecoveryRollbackTested}, SignatureValid: false, ScopeMatches: true}); d.Passed {
		t.Fatal("bad signature passed")
	}
}

func TestAdvisoryNeverReportsPass(t *testing.T) {
	p := Builtin()
	p.Gate.Mode = "advisory"
	d := p.Decide(GateInput{Verdict: domain.VerdictInconclusive, SignatureValid: true, ScopeMatches: true})
	if d.Passed || d.ExitCode != ExitOK || d.Outcome != "ADVISORY_INCONCLUSIVE" {
		t.Fatal(d)
	}
}

func TestEffectiveBudgetClamped(t *testing.T) {
	p := Builtin()
	b := p.Effective(Budget{MaxWallSeconds: 999999, ParallelLabs: 99, MaxStates: 9999999, MaxCandidateRuns: 99})
	if b.MaxWallSeconds != DefaultWallSeconds || b.ParallelLabs != DefaultParallelLabs || b.MaxStates != HardMaxStates || b.MaxCandidateRuns != DefaultCandidateRuns {
		t.Fatalf("%+v", b)
	}
}

func TestValidateRejectsEgress(t *testing.T) {
	p := Builtin()
	p.Network.Egress = "allow"
	if p.Validate() == nil {
		t.Fatal("egress allow accepted")
	}
}

func passIn(rec ...domain.RecoveryVerdict) GateInput {
	return GateInput{Verdict: domain.VerdictTestedPass, Recovery: rec, SignatureValid: true, ScopeMatches: true}
}

// RL-FR-22, RL-NFR-14 (§8.4 recovery): a forward-only exception needs the policy to permit it; a bare
// ForwardOnlyOK flag (release spec or CLI flag) never relaxes a policy that says allowForwardOnly:false.
func TestForwardOnlyRequiresPolicyPermission(t *testing.T) {
	p := Builtin() // allowForwardOnly: false, requireRollbackTested: true
	in := passIn(domain.RecoveryForwardTested)
	in.ForwardOnlyOK = true
	if d := p.Decide(in); d.Passed || d.ExitCode == ExitOK {
		t.Fatalf("forward-only accepted although the policy forbids it: %+v", d)
	}
	p.Recovery.AllowForwardOnly = true
	if d := p.Decide(in); !d.Passed || d.ExitCode != ExitOK {
		t.Fatalf("approved forward-only exception under a permitting policy should pass: %+v", d)
	}
}

// RL-FR-22, RL-T-09: even under an approved forward-only exception, UNSAFE and UNKNOWN recovery never pass.
func TestForwardOnlyNeverWaivesUnknownOrUnsafe(t *testing.T) {
	p := Builtin()
	p.Recovery.AllowForwardOnly = true
	for _, rv := range []domain.RecoveryVerdict{domain.RecoveryUnknown, domain.RecoveryUnsafe} {
		in := passIn(domain.RecoveryForwardTested, rv)
		in.ForwardOnlyOK = true
		d := p.Decide(in)
		if d.Passed || d.ExitCode == ExitOK {
			t.Fatalf("%s recovery passed under forward-only: %+v", rv, d)
		}
	}
}

// RL-FR-22 (§8.4 "Unknown tests block strict gate"): strict mode with unknownIsFailure:false is rejected,
// and Decide never passes an UNKNOWN checkpoint even if such a policy reaches it unvalidated.
func TestUnknownNeverPassesEvenWhenUnknownIsFailureFalse(t *testing.T) {
	p := Builtin()
	f := false
	p.Gate.UnknownIsFailure = &f
	if p.Validate() == nil {
		t.Fatal("strict gate with unknownIsFailure:false accepted")
	}
	d := p.Decide(passIn(domain.RecoveryRollbackTested, domain.RecoveryUnknown))
	if d.Passed || d.ExitCode != ExitInconclusive || d.Outcome != "RECOVERY_UNKNOWN" {
		t.Fatalf("UNKNOWN recovery passed: %+v", d)
	}
	p.Gate.Mode = "advisory"
	if p.Validate() != nil {
		t.Fatal("advisory policy with unknownIsFailure:false should stay valid")
	}
	if d := p.Decide(passIn(domain.RecoveryRollbackTested, domain.RecoveryUnknown)); d.Passed {
		t.Fatalf("advisory reported pass with UNKNOWN: %+v", d)
	}
}

// RL-FR-22: a zero or incomplete GateDecision (e.g. a result stored before the gate ran) fails closed.
func TestFailClosedZeroDecision(t *testing.T) {
	d := GateDecision{}.FailClosed()
	if d.Passed || d.ExitCode != ExitInconclusive {
		t.Fatalf("zero decision not blocking: %+v", d)
	}
	d = GateDecision{Passed: true, ExitCode: ExitOK, Mode: "strict"}.FailClosed()
	if d.Passed || d.ExitCode != ExitInconclusive {
		t.Fatalf("decision without outcome not blocking: %+v", d)
	}
	ok := Builtin().Decide(passIn(domain.RecoveryRollbackTested))
	if got := ok.FailClosed(); got != ok {
		t.Fatalf("complete decision changed: %+v", got)
	}
	adv := Builtin()
	adv.Gate.Mode = "advisory"
	a := adv.Decide(GateInput{Verdict: domain.VerdictInconclusive, SignatureValid: true, ScopeMatches: true})
	if got := a.FailClosed(); got != a {
		t.Fatalf("advisory decision changed: %+v", got)
	}
}

// RL-NFR-01: per-project concurrent campaign cap is clamped by the server hard cap and defaults when unset.
func TestConcurrentCampaignsClamped(t *testing.T) {
	p := Builtin()
	if p.ConcurrentCampaigns() != 2 {
		t.Fatal(p.ConcurrentCampaigns())
	}
	p.Limits.MaxConcurrentCampaigns = 999
	if p.ConcurrentCampaigns() != HardMaxConcurrentCampaigns {
		t.Fatal(p.ConcurrentCampaigns())
	}
	p.Limits.MaxConcurrentCampaigns = 0
	if p.ConcurrentCampaigns() != DefaultConcurrentCampaigns {
		t.Fatal(p.ConcurrentCampaigns())
	}
}

// RL-FR-22, RL-FR-35: one shared strict reading of a stored decision for every surface (CLI gate, MCP
// status, operator). Advisory decisions keep exit 0 inside the decision, but their strict exit code maps
// the outcome (ADVISORY_OBSERVED_UNSAFE is 3, not 0 and not 4); only a consistent TESTED_PASS passes.
func TestStrictResult(t *testing.T) {
	adv := Builtin()
	adv.Gate.Mode = "advisory"
	cases := []struct {
		name string
		d    GateDecision
		pass bool
		exit int
	}{
		{"strict-pass", Builtin().Decide(passIn(domain.RecoveryRollbackTested)), true, ExitOK},
		{"advisory-pass", adv.Decide(passIn(domain.RecoveryRollbackTested)), true, ExitOK},
		{"advisory-unsafe", adv.Decide(GateInput{Verdict: domain.VerdictObservedUnsafe, SignatureValid: true, ScopeMatches: true}), false, ExitUnsafe},
		{"advisory-infra", adv.Decide(GateInput{Verdict: domain.VerdictInfraError, SignatureValid: true, ScopeMatches: true}), false, ExitInfra},
		{"advisory-invalid", adv.Decide(GateInput{Verdict: domain.VerdictTestedPass}), false, ExitPolicy},
		{"advisory-inconclusive", adv.Decide(GateInput{Verdict: domain.VerdictInconclusive, SignatureValid: true, ScopeMatches: true}), false, ExitInconclusive},
		{"strict-unsafe", Builtin().Decide(GateInput{Verdict: domain.VerdictModelUnsafe, SignatureValid: true, ScopeMatches: true}), false, ExitUnsafe},
		{"zero", GateDecision{}, false, ExitInconclusive},
		{"pass-without-outcome", GateDecision{Passed: true, ExitCode: ExitOK, Mode: "strict"}, false, ExitInconclusive},
		{"inconsistent-pass", GateDecision{Passed: false, ExitCode: ExitOK, Mode: "strict", Outcome: "TESTED_PASS"}, false, ExitInconclusive},
		{"unknown-mode", GateDecision{Passed: true, ExitCode: ExitOK, Mode: "lenient", Outcome: "TESTED_PASS"}, false, ExitInconclusive},
		{"blocking-exit0", GateDecision{Passed: false, ExitCode: ExitOK, Mode: "strict", Outcome: "NO_TESTED_PLAN"}, false, ExitInconclusive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pass, exit := tc.d.StrictResult()
			if pass != tc.pass || exit != tc.exit {
				t.Fatalf("got (%v, %d), want (%v, %d) for %+v", pass, exit, tc.pass, tc.exit, tc.d)
			}
			if !pass && exit == ExitOK {
				t.Fatal("a non-passing decision reported strict exit 0")
			}
		})
	}
}

// RL-FR-22, RL-FR-26: a stored passing gate counts only for a COMPLETED campaign whose verdict is
// TESTED_PASS. A FAILED, CANCELLED or still running campaign with a leftover passing gate never passes.
func TestCampaignGate(t *testing.T) {
	pass := Builtin().Decide(passIn(domain.RecoveryRollbackTested))
	unsafe := Builtin().Decide(GateInput{Verdict: domain.VerdictObservedUnsafe, SignatureValid: true, ScopeMatches: true})
	cases := []struct {
		name    string
		state   domain.CampaignState
		verdict domain.Verdict
		gate    *GateDecision
		pass    bool
		exit    int
	}{
		{"completed-pass", domain.StateCompleted, domain.VerdictTestedPass, &pass, true, ExitOK},
		{"failed-infra-stale-pass", domain.StateFailed, domain.VerdictInfraError, &pass, false, ExitInfra},
		{"failed-inconclusive-stale-pass", domain.StateFailed, domain.VerdictInconclusive, &pass, false, ExitInfra},
		{"cancelled-stale-pass", domain.StateCancelled, domain.VerdictInconclusive, &pass, false, ExitInconclusive},
		{"packaging-pass", domain.StatePackaging, domain.VerdictPending, &pass, false, ExitInconclusive},
		{"queued-stale-pass", domain.StateQueued, domain.VerdictPending, &pass, false, ExitInconclusive},
		{"completed-verdict-mismatch", domain.StateCompleted, domain.VerdictInconclusive, &pass, false, ExitInconclusive},
		{"completed-infra-verdict", domain.StateCompleted, domain.VerdictInfraError, nil, false, ExitInfra},
		{"policy-denied", domain.StatePolicyDenied, domain.VerdictUnsupported, nil, false, ExitPolicy},
		{"completed-unsafe", domain.StateCompleted, domain.VerdictObservedUnsafe, &unsafe, false, ExitUnsafe},
		{"completed-no-gate", domain.StateCompleted, domain.VerdictTestedPass, nil, false, ExitInconclusive},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pass, exit := CampaignGate(tc.state, tc.verdict, tc.gate)
			if pass != tc.pass || exit != tc.exit {
				t.Fatalf("got (%v, %d), want (%v, %d)", pass, exit, tc.pass, tc.exit)
			}
		})
	}
}

// RL-FR-26: an unapproved registry policy cannot relax the builtin gate and recovery rules; it
// can only make them stricter.
func TestFloorNeverRelaxes(t *testing.T) {
	base := Builtin()
	lax := Builtin()
	lax.ID = "lax"
	lax.Gate.Mode = "advisory"
	f := false
	lax.Gate.UnknownIsFailure = &f
	lax.Recovery.RequireRollbackTested = false
	lax.Recovery.AllowForwardOnly = true
	lax.RequiredApprovals = []string{"contracts"}
	lax.Limits.MaxCandidateRuns = 1
	got := lax.Floor(base)
	if got.ID != "lax" || got.Gate.Mode != "strict" || got.Gate.UnknownIsFailure == nil || !*got.Gate.UnknownIsFailure ||
		!got.Recovery.RequireRollbackTested || got.Recovery.AllowForwardOnly {
		t.Fatalf("floor relaxed the gate: %+v", got)
	}
	for _, c := range []string{"recipes", "invariants", "contracts"} {
		if !got.RequiresApproval(c) {
			t.Errorf("floor dropped required approval %s: %v", c, got.RequiredApprovals)
		}
	}
	if got.Limits.MaxCandidateRuns != 1 {
		t.Fatalf("a stricter limit is kept: %d", got.Limits.MaxCandidateRuns)
	}
	strict := Builtin()
	strict.Recovery.RequireRestoreTested = true
	if g := strict.Floor(base); !g.Recovery.RequireRestoreTested {
		t.Fatal("a stricter policy must stay stricter")
	}
}
