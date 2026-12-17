package domain

import (
	"errors"
	"strings"
	"testing"
)

var allStates = []CampaignState{
	StateDraft, StateValidating, StateWaitingApproval, StateWaitingInput, StateQueued, StateModeling, StatePlanning,
	StateProvisioning, StateRehearsing, StateRecoveryTesting, StateVerifying, StatePackaging, StateCompleted,
	StateBudgetExhausted, StatePolicyDenied, StateFailed, StateCancelling, StateCancelled, StateRetrying,
}

// RL-NFR-17, RL-NFR-09: terminal states are immutable; no transition leaves them.
func TestTerminalStatesAreImmutable(t *testing.T) {
	terminal := map[CampaignState]bool{StateCompleted: true, StateBudgetExhausted: true, StatePolicyDenied: true, StateFailed: true, StateCancelled: true}
	for _, from := range allStates {
		if from.Terminal() != terminal[from] {
			t.Fatalf("%s.Terminal() = %v", from, from.Terminal())
		}
		if !terminal[from] {
			continue
		}
		for _, to := range allStates {
			if CanTransition(from, to) {
				t.Fatalf("terminal %s -> %s allowed", from, to)
			}
		}
	}
}

// RL-NFR-17: the campaign state machine (§7) as an explicit table of allowed and refused moves.
func TestCanTransitionTable(t *testing.T) {
	for _, tc := range []struct {
		from, to CampaignState
		ok       bool
	}{
		{StateDraft, StateValidating, true},
		{StateValidating, StateQueued, true},
		{StateQueued, StateModeling, true},
		{StateModeling, StatePlanning, true},
		{StatePlanning, StateVerifying, true}, // model-only skips lab stages
		{StateVerifying, StatePackaging, true},
		{StatePackaging, StateCompleted, true},
		{StatePlanning, StateModeling, false}, // backwards
		{StateCompleted, StateQueued, false},
		{StateQueued, StateQueued, false},
		{StateRehearsing, StateFailed, true},
		{StateRehearsing, StateBudgetExhausted, true},
		{StateRehearsing, StateCancelling, true},
		{StateCancelling, StateCancelling, false},
		{StateCancelling, StateCancelled, true},
		{StateRehearsing, StateCancelled, false}, // only via CANCELLING
		{StateValidating, StatePolicyDenied, true},
		{StateWaitingApproval, StatePolicyDenied, true},
		{StateQueued, StatePolicyDenied, true},
		{StatePlanning, StatePolicyDenied, false},
		{StateValidating, StateWaitingApproval, true},
		{StateValidating, StateWaitingInput, true},
		{StateQueued, StateWaitingApproval, false},
		{StateWaitingApproval, StateQueued, true},
		{StateWaitingApproval, StateValidating, true},
		{StateWaitingInput, StateModeling, false},
		{StateRehearsing, StateRetrying, true},
		{StateDraft, StateRetrying, false},
		{StateValidating, StateRetrying, false},
		{StateRetrying, StateQueued, true},
		{StateRetrying, StateModeling, false},
		{CampaignState("BOGUS"), StateQueued, false},
		{StateQueued, CampaignState("BOGUS"), false},
	} {
		if got := CanTransition(tc.from, tc.to); got != tc.ok {
			t.Errorf("CanTransition(%s, %s) = %v, want %v", tc.from, tc.to, got, tc.ok)
		}
	}
}

func TestErrorsAndCodes(t *testing.T) {
	e := E(CodeInvalidInput, "bad %s", "field")
	if e.Error() != "INVALID_INPUT: bad field" || CodeOf(e) != CodeInvalidInput {
		t.Fatalf("%v %s", e, CodeOf(e))
	}
	cause := errors.New("disk")
	w := Wrap(CodeInternal, cause, "store")
	if !errors.Is(w, cause) || !strings.Contains(w.Error(), "disk") || w.Unwrap() != cause {
		t.Fatalf("wrap: %v", w)
	}
	if CodeOf(errors.New("plain")) != CodeInternal || CodeOf(ErrNotFound) != CodeNotFound {
		t.Fatal("CodeOf fallback")
	}
}

func TestIDsAndDigests(t *testing.T) {
	id := NewID("cmp")
	if !strings.HasPrefix(id, "cmp_") || len(id) != 4+24 || !ValidID(id) {
		t.Fatalf("id %q", id)
	}
	for _, bad := range []string{"", "-x", "a b", strings.Repeat("a", 129)} {
		if ValidID(bad) {
			t.Fatalf("ValidID(%q)", bad)
		}
	}
	type s struct {
		B int `json:"b"`
		A int `json:"a"`
	}
	d1, err := Digest(s{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	d2, _ := Digest(map[string]int{"a": 2, "b": 1})
	if d1 != d2 || !strings.HasPrefix(d1, "sha256:") {
		t.Fatalf("canonical digest differs: %s %s", d1, d2)
	}
	if _, err := Digest(func() {}); err == nil {
		t.Fatal("unencodable value digested")
	}
	if Now().Location().String() != "UTC" {
		t.Fatal("Now not UTC")
	}
}
