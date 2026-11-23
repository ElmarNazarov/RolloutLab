// Package domain holds the shared vocabulary of RolloutLab: identifiers, job states, verdicts and
// stable error codes. Job state and verdict are deliberately separate types (§7, §17.1).
package domain

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// CampaignState is the durable job state of a rehearsal campaign.
type CampaignState string

const (
	StateDraft           CampaignState = "DRAFT"
	StateValidating      CampaignState = "VALIDATING"
	StateWaitingApproval CampaignState = "WAITING_APPROVAL"
	StateWaitingInput    CampaignState = "WAITING_INPUT"
	StateQueued          CampaignState = "QUEUED"
	StateModeling        CampaignState = "MODELING"
	StatePlanning        CampaignState = "PLANNING"
	StateProvisioning    CampaignState = "PROVISIONING"
	StateRehearsing      CampaignState = "REHEARSING"
	StateRecoveryTesting CampaignState = "RECOVERY_TESTING"
	StateVerifying       CampaignState = "VERIFYING"
	StatePackaging       CampaignState = "PACKAGING"
	StateCompleted       CampaignState = "COMPLETED"
	StateBudgetExhausted CampaignState = "BUDGET_EXHAUSTED"
	StatePolicyDenied    CampaignState = "POLICY_DENIED"
	StateFailed          CampaignState = "FAILED"
	StateCancelling      CampaignState = "CANCELLING"
	StateCancelled       CampaignState = "CANCELLED"
	StateRetrying        CampaignState = "RETRYING"
)

// Terminal reports whether the state is immutable.
func (s CampaignState) Terminal() bool {
	switch s {
	case StateCompleted, StateBudgetExhausted, StatePolicyDenied, StateFailed, StateCancelled:
		return true
	}
	return false
}

// pipeline is the forward order of the main path.
var pipeline = []CampaignState{
	StateDraft, StateValidating, StateQueued, StateModeling, StatePlanning, StateProvisioning,
	StateRehearsing, StateRecoveryTesting, StateVerifying, StatePackaging, StateCompleted,
}

// CanTransition encodes the campaign state machine (§7 "Campaign process").
func CanTransition(from, to CampaignState) bool {
	if from.Terminal() {
		return false
	}
	switch to {
	case StateFailed, StateBudgetExhausted:
		return true
	case StateCancelling:
		return from != StateCancelling
	case StateCancelled:
		return from == StateCancelling
	case StatePolicyDenied:
		return from == StateValidating || from == StateWaitingApproval || from == StateQueued
	case StateWaitingApproval, StateWaitingInput:
		return from == StateValidating
	case StateRetrying:
		return from != StateDraft && from != StateValidating
	}
	if from == StateWaitingApproval || from == StateWaitingInput {
		return to == StateValidating || to == StateQueued
	}
	if from == StateRetrying {
		return to == StateQueued
	}
	fi, ti := index(from), index(to)
	if fi < 0 || ti < 0 {
		return false
	}
	// Forward moves only; stages may be skipped (e.g. MODEL_ONLY campaigns skip lab stages).
	return ti > fi
}

func index(s CampaignState) int {
	for i, p := range pipeline {
		if p == s {
			return i
		}
	}
	return -1
}

// Verdict is the qualified campaign/candidate outcome. There is no global "safe".
type Verdict string

const (
	VerdictPending        Verdict = "PENDING"
	VerdictModelUnsafe    Verdict = "MODEL_UNSAFE"
	VerdictObservedUnsafe Verdict = "OBSERVED_UNSAFE"
	VerdictTestedPass     Verdict = "TESTED_PASS"
	VerdictInconclusive   Verdict = "INCONCLUSIVE"
	VerdictUnsupported    Verdict = "UNSUPPORTED"
	VerdictModelOnly      Verdict = "MODEL_ONLY"
	VerdictNoTestedPlan   Verdict = "NO_TESTED_PLAN"
	VerdictInfraError     Verdict = "INFRA_ERROR"
)

// RecoveryVerdict qualifies one recovery experiment at one checkpoint.
type RecoveryVerdict string

const (
	RecoveryRollbackTested         RecoveryVerdict = "ROLLBACK_TESTED"
	RecoveryForwardTested          RecoveryVerdict = "FORWARD_TESTED"
	RecoveryRestoreTestedWithLoss  RecoveryVerdict = "RESTORE_TESTED_WITH_DECLARED_LOSS"
	RecoveryUnsafe                 RecoveryVerdict = "UNSAFE"
	RecoveryUnknown                RecoveryVerdict = "UNKNOWN"
)

// EvidenceKind distinguishes how an edge or fact is known (RL-FR-10).
type EvidenceKind string

const (
	EvidenceDeclared     EvidenceKind = "declared"
	EvidenceStatic       EvidenceKind = "static"
	EvidenceObserved     EvidenceKind = "observed"
	EvidenceHypothesized EvidenceKind = "hypothesized"
)

// Provenance references the source, model or test that supports a fact.
type Provenance struct {
	Kind      EvidenceKind `json:"kind"`
	Reference string       `json:"reference"`
}

// Code is a stable machine error code (§17.1). Human messages are never used as verdicts.
type Code string

const (
	CodeInvalidInput     Code = "INVALID_INPUT"
	CodePolicyDenied     Code = "POLICY_DENIED"
	CodeApprovalRequired Code = "APPROVAL_REQUIRED"
	CodeConflict         Code = "CONFLICT"
	CodeResourceLimit    Code = "RESOURCE_LIMIT"
	CodeUnsupported      Code = "UNSUPPORTED"
	CodeInconclusive     Code = "INCONCLUSIVE"
	CodeInternal         Code = "INTERNAL_ERROR"
	CodeNotFound         Code = "NOT_FOUND"
	CodeUnauthenticated  Code = "UNAUTHENTICATED"
)

// Error is a typed error carrying a stable code and optional field errors.
type Error struct {
	Code    Code              `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
	Err     error             `json:"-"`
}

func (e *Error) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s: %s: %v", e.Code, e.Message, e.Err)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

func (e *Error) Unwrap() error { return e.Err }

// E constructs a typed error.
func E(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

// Wrap attaches a cause.
func Wrap(code Code, err error, format string, args ...any) *Error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Err: err}
}

// CodeOf extracts the stable code of an error (INTERNAL_ERROR if untyped).
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return CodeInternal
}

// ErrNotFound is returned for unknown *and* unauthorized objects alike (404-as-policy).
var ErrNotFound = &Error{Code: CodeNotFound, Message: "not found"}

// NewID returns a prefixed random identifier, e.g. "cmp_3f9a...".
func NewID(prefix string) string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return prefix + "_" + hex.EncodeToString(b[:])
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

// ValidID checks the identifier grammar shared by all schemas.
func ValidID(s string) bool { return idRe.MatchString(s) }

// SHA256 returns "sha256:<hex>" of b.
func SHA256(b []byte) string {
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:])
}

// CanonicalJSON encodes v with sorted object keys (encoding/json sorts map keys; structs are
// round-tripped through a generic value so field order does not matter).
func CanonicalJSON(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var g any
	if err := json.Unmarshal(b, &g); err != nil {
		return nil, err
	}
	return json.Marshal(g)
}

// Digest returns the sha256 digest of v's canonical JSON.
func Digest(v any) (string, error) {
	b, err := CanonicalJSON(v)
	if err != nil {
		return "", err
	}
	return SHA256(b), nil
}

// Now is overridable in tests.
var Now = func() time.Time { return time.Now().UTC() }
