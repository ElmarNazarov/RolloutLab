// Package campaign is the durable rehearsal workflow (RL-FR-12..RL-FR-27, RL-NFR-09, RL-NFR-10): a persisted state machine
// with idempotent creation, worker leases, heartbeats, cancellation, retries, ordered events and an
// outbox. Job state and verdict are separate; there is no global "safe" result.
package campaign

import (
	"time"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const ResultVersion = "rolloutlab.io/campaign-result/v1"

// Release is an immutable, resolved release bound to a snapshot of its inputs.
type Release struct {
	ID        string                  `json:"id"`
	Project   string                  `json:"project"`
	SpecFile  string                  `json:"specFile"`
	Source    string                  `json:"source"`   // registry directory it was imported from
	Snapshot  map[string]string       `json:"snapshot"` // path -> CAS digest
	Resolved  *releases.Resolved      `json:"resolved"`
	Missing   []releases.MissingInput `json:"missing,omitempty"`
	Images    map[string]string       `json:"images"` // image name -> digest reference
	CreatedBy string                  `json:"createdBy"`
	CreatedAt time.Time               `json:"createdAt"`
}

type Lease struct {
	Worker string    `json:"worker"`
	Until  time.Time `json:"until"`
}

type Transition struct {
	From   domain.CampaignState `json:"from"`
	To     domain.CampaignState `json:"to"`
	At     time.Time            `json:"at"`
	Reason string               `json:"reason,omitempty"`
}

type ErrorInfo struct {
	Code    domain.Code `json:"code"`
	Message string      `json:"message"`
}

// Options for starting a campaign.
type Options struct {
	Mode           string      `json:"mode"` // full | model
	IdempotencyKey string      `json:"idempotencyKey,omitempty"`
	Replay         *ReplaySpec `json:"replay,omitempty"`
}

// ReplaySpec is what a replay must reproduce (taken from a verified bundle).
type ReplaySpec struct {
	Bundle   string   `json:"bundle"`
	Verdict  string   `json:"verdict"`
	IRDigest string   `json:"irDigest"`
	Actions  []string `json:"actions,omitempty"`
}

// ReplayReport compares a fresh replay with the bundle it came from.
type ReplayReport struct {
	Bundle        string   `json:"bundle"`
	IRDigestMatch bool     `json:"irDigestMatch"`
	PlanMatch     bool     `json:"planMatch"`
	VerdictMatch  bool     `json:"verdictMatch"`
	Matches       bool     `json:"matches"`
	Differences   []string `json:"differences,omitempty"`
}

type Campaign struct {
	ID              string                  `json:"id"`
	Project         string                  `json:"project"`
	Release         string                  `json:"release"`
	State           domain.CampaignState    `json:"state"`
	Verdict         domain.Verdict          `json:"verdict"`
	Mode            string                  `json:"mode"`
	IdempotencyKey  string                  `json:"idempotencyKey,omitempty"`
	Replay          *ReplaySpec             `json:"replay,omitempty"`
	CreatedBy       string                  `json:"createdBy"`
	Attempt         int                     `json:"attempt"`
	Budget          policy.Budget           `json:"budget"`
	PolicyID        string                  `json:"policyId"`
	Lease           *Lease                  `json:"lease,omitempty"`
	CancelRequested bool                    `json:"cancelRequested,omitempty"`
	Error           *ErrorInfo              `json:"error,omitempty"`
	WaitingFor      []releases.MissingInput `json:"waitingFor,omitempty"`
	PendingApproval []releases.Approvable   `json:"pendingApproval,omitempty"`
	ResultDigest    string                  `json:"resultDigest,omitempty"`
	PlanDigest      string                  `json:"planDigest,omitempty"`
	GraphDigest     string                  `json:"graphDigest,omitempty"`
	BundleID        string                  `json:"bundleId,omitempty"`
	Summary         *Summary                `json:"summary,omitempty"`
	History         []Transition            `json:"history"`
	CreatedAt       time.Time               `json:"createdAt"`
	UpdatedAt       time.Time               `json:"updatedAt"`
}

// Summary is the small denormalised view shown in lists.
type Summary struct {
	SelectedCandidate string              `json:"selectedCandidate,omitempty"`
	Candidates        int                 `json:"candidates"`
	Counterexamples   int                 `json:"counterexamples"`
	Gate              policy.GateDecision `json:"gate"`
}

// Run summarises one lab execution of a candidate.
type Run struct {
	Purpose   string `json:"purpose"` // primary|confirm|negative-control|supplied
	Lab       string `json:"lab"`
	Status    string `json:"status"`
	Failure   string `json:"failure,omitempty"`
	Infra     string `json:"infraError,omitempty"`
	TraceRef  string `json:"traceRef,omitempty"` // CAS digest of the trace
	Actions   int    `json:"actions"`
	FirstFail *Fail  `json:"firstFailure,omitempty"`
}

type Fail struct {
	AfterSteps int    `json:"afterSteps"`
	Phase      string `json:"phase"`
	Invariant  string `json:"invariant"`
	Detail     string `json:"detail"`
}

type CandidateResult struct {
	ID                    string                   `json:"id"`
	Origin                string                   `json:"origin"` // model|supplied
	Rank                  int                      `json:"rank,omitempty"`
	Actions               []string                 `json:"actions"`
	Steps                 []compiler.StepPlan      `json:"steps,omitempty"`
	ModelVerdict          string                   `json:"modelVerdict"`
	LabVerdict            string                   `json:"labVerdict"`
	Coverage              string                   `json:"coverage,omitempty"`
	FirstIrreversibleIdx  *int                     `json:"firstIrreversibleIndex,omitempty"`
	ModelRecoveryBoundary *int                     `json:"modelRecoveryBoundary,omitempty"`
	Score                 *compiler.Score          `json:"score,omitempty"`
	Runs                  []Run                    `json:"runs,omitempty"`
	Recovery              []rehearsal.Recovery     `json:"recovery,omitempty"`
	Counterexample        *compiler.Counterexample `json:"counterexample,omitempty"`
	Notes                 []string                 `json:"notes,omitempty"`
}

type Coverage struct {
	Model       string                  `json:"model"`
	ProofScope  compiler.ProofScope     `json:"proofScope"`
	Gaps        []compiler.CoverageGap  `json:"gaps"`
	ModelGaps   []string                `json:"inventoryGaps,omitempty"`
	Excluded    []releases.MissingInput `json:"excluded,omitempty"`
	Unsupported []string                `json:"unsupported,omitempty"`
	Untested    []string                `json:"untested,omitempty"`
	Statement   string                  `json:"statement"`
}

// Result is the campaign result document (schemas/result/campaign-result.v1).
type Result struct {
	ResultVersion      string                        `json:"resultVersion"`
	CampaignID         string                        `json:"campaignId"`
	Project            string                        `json:"project"`
	Release            string                        `json:"release"`
	State              domain.CampaignState          `json:"state"`
	Verdict            domain.Verdict                `json:"verdict"`
	SelectedCandidate  *string                       `json:"selectedCandidate"`
	Candidates         []CandidateResult             `json:"candidates"`
	Coverage           Coverage                      `json:"coverage"`
	Counterexamples    []compiler.Counterexample     `json:"counterexamples"`
	CodeChangeRequired []compiler.CodeChangeProposal `json:"codeChangeRequired"`
	NegativeControl    string                        `json:"negativeControl"`
	Gate               policy.GateDecision           `json:"gate"`
	Digests            map[string]string             `json:"digests"`
	Budget             policy.Budget                 `json:"budget"`
	Seed               int64                         `json:"seed"`
	StartedAt          time.Time                     `json:"startedAt"`
	FinishedAt         time.Time                     `json:"finishedAt"`
	Engine             map[string]string             `json:"engine"`
	Replay             *ReplayReport                 `json:"replay,omitempty"`
}
