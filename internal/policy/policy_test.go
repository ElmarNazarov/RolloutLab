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
