// Package campaign is the durable rehearsal workflow (RL-FR-12..RL-FR-27, RL-NFR-09, RL-NFR-10): a persisted state machine
// with idempotent creation, worker leases, heartbeats, cancellation, retries, ordered events and an
// outbox. Job state and verdict are separate; there is no global "safe" result.
package campaign

import (
	"path/filepath"
	"strings"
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
	Source    string                  `json:"source"`   // registry directory it was imported from, or ReplaySourcePrefix+bundle id
	Snapshot  map[string]string       `json:"snapshot"` // path -> CAS digest
	Resolved  *releases.Resolved      `json:"resolved"`
	Missing   []releases.MissingInput `json:"missing,omitempty"`
	Images    map[string]string       `json:"images"` // image name -> digest reference
	CreatedBy string                  `json:"createdBy"`
	CreatedAt time.Time               `json:"createdAt"`
}

// ReplaySourcePrefix marks Release.Source of a release imported from a replay bundle. It is a stable,
// non-path marker (the extraction temp dir is deleted after import). It keeps the "rl-replay-" prefix so
// checks keyed on the old temp-dir base name keep recognising replay releases.
const ReplaySourcePrefix = "rl-replay-bundle:"

// IsReplay reports whether the release was imported from a replay bundle. Such releases are started only
// through the replay path (after the bundle signer was checked). Old records whose Source is the deleted
// rl-replay-* temp directory are recognised too.
func (r *Release) IsReplay() bool {
	if r == nil {
		return false
	}
	return strings.HasPrefix(r.Source, ReplaySourcePrefix) || strings.HasPrefix(filepath.Base(r.Source), "rl-replay-")
}

type Lease struct {
	Worker string    `json:"worker"`
	Until  time.Time `json:"until"`
	// Released marks a lease given up by a graceful worker shutdown (not a crash): requeueing it does
	// not count toward the poison cap (RL-NFR-10).
	Released bool `json:"released,omitempty"`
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
	// Trial makes the campaign an on-demand recovery-trials run (RL-FR-29); set by
	// Engine.StartRecoveryTrials only.
	Trial *TrialSpec `json:"trial,omitempty"`
	// attempt and retryOf are set only by Retry (never by API callers) and are written in the campaign's
	// first record, so no later write can race a worker's (worker, attempt) fence (RL-NFR-10).
	attempt int
	retryOf string
}

// TrialSpec describes on-demand recovery trials: re-run one candidate of a finished campaign and
// test recovery at the given checkpoints (Master §9 POST /candidates/{id}/recovery-trials). The
// candidate's actions are copied from the parent result so the trial can refuse a plan that no
// longer matches (RL-FR-29).
type TrialSpec struct {
	Parent      string   `json:"parent"`
	Candidate   string   `json:"candidate"`
	Checkpoints []int    `json:"checkpoints,omitempty"`
	Actions     []string `json:"actions,omitempty"`
}

// MaxTrialCheckpoints caps the checkpoints of one recovery-trials request.
const MaxTrialCheckpoints = 8

// ReplaySpec is what a replay must reproduce (taken from a verified bundle).
type ReplaySpec struct {
	Bundle   string   `json:"bundle"`
	Verdict  string   `json:"verdict"`
	IRDigest string   `json:"irDigest"`
	Actions  []string `json:"actions,omitempty"`
	// Digests the signed manifest binds the bundle to; the replayed release must reproduce them.
	ReleaseSpecDigest string `json:"releaseSpecDigest,omitempty"`
	ReleaseDigest     string `json:"releaseDigest,omitempty"`
	// KeyID is the bundle's signing key; Retry re-checks that it is still trusted (RL-NFR-14).
	KeyID string `json:"keyId,omitempty"`
}

// ReplayReport compares a fresh replay with the bundle it came from.
type ReplayReport struct {
	Bundle        string   `json:"bundle"`
	IRDigestMatch bool     `json:"irDigestMatch"`
	PlanMatch     bool     `json:"planMatch"`
	VerdictMatch  bool     `json:"verdictMatch"`
	InputsMatch   bool     `json:"inputsMatch"`
	Matches       bool     `json:"matches"`
	Differences   []string `json:"differences,omitempty"`
}

type Campaign struct {
	ID             string               `json:"id"`
	Project        string               `json:"project"`
	Release        string               `json:"release"`
	State          domain.CampaignState `json:"state"`
	Verdict        domain.Verdict       `json:"verdict"`
	Mode           string               `json:"mode"`
	IdempotencyKey string               `json:"idempotencyKey,omitempty"`
	Replay         *ReplaySpec          `json:"replay,omitempty"`
	Trial          *TrialSpec           `json:"trial,omitempty"`
	CreatedBy      string               `json:"createdBy"`
	Attempt        int                  `json:"attempt"`
	RetryOf        string               `json:"retryOf,omitempty"`
	// Crashes counts lease expiries (worker lost without releasing the lease); MaxAttempts caps it.
	Crashes int `json:"crashes,omitempty"`
	// ConcurrencyLimit is the policy's effective per-project maxConcurrentCampaigns (0 = not set).
	ConcurrencyLimit int                     `json:"concurrencyLimit,omitempty"`
	Budget           policy.Budget           `json:"budget"`
	PolicyID         string                  `json:"policyId"`
	Lease            *Lease                  `json:"lease,omitempty"`
	CancelRequested  bool                    `json:"cancelRequested,omitempty"`
	Error            *ErrorInfo              `json:"error,omitempty"`
	WaitingFor       []releases.MissingInput `json:"waitingFor,omitempty"`
	PendingApproval  []releases.Approvable   `json:"pendingApproval,omitempty"`
	ResultDigest     string                  `json:"resultDigest,omitempty"`
	PlanDigest       string                  `json:"planDigest,omitempty"`
	GraphDigest      string                  `json:"graphDigest,omitempty"`
	BundleID         string                  `json:"bundleId,omitempty"`
	Summary          *Summary                `json:"summary,omitempty"`
	// RetainUntil is when the sanitized evidence of a finished campaign expires (policy
	// retention.evidenceDays, RL-FR-34). Zero means the default retention from UpdatedAt.
	RetainUntil time.Time `json:"retainUntil,omitzero"`
	// LegalHold blocks artifact deletion and the retention sweep while set (RL-FR-34).
	LegalHold *Hold `json:"legalHold,omitempty"`
	// ArtifactsDeleted records the deletion of this campaign's evidence; state, verdict, summary
	// and history stay as audited metadata (RL-FR-34).
	ArtifactsDeleted *ArtifactDeletion `json:"artifactsDeleted,omitempty"`
	History          []Transition      `json:"history"`
	CreatedAt        time.Time         `json:"createdAt"`
	UpdatedAt        time.Time         `json:"updatedAt"`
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
	// LabRuntime names the lab runtime implementation that ran the rehearsals ("docker", "kube" or
	// a runtime-adapter plugin); empty when no lab ran (RL-FR-35, RL-FR-27).
	LabRuntime string        `json:"labRuntime,omitempty"`
	Replay     *ReplayReport `json:"replay,omitempty"`
	// Trial is set on on-demand recovery-trials results; such results never select a candidate
	// and never gate as pass (RL-FR-29).
	Trial *TrialSpec `json:"trial,omitempty"`
}

// Hold is a legal hold on a campaign's artifacts.
type Hold struct {
	By     string    `json:"by"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
}

// ArtifactDeletion records who deleted a campaign's evidence and what is still to be removed.
type ArtifactDeletion struct {
	By     string    `json:"by"`
	Reason string    `json:"reason"`
	At     time.Time `json:"at"`
	// Pending lists CAS digests not removed yet; a repeated deletion or the retention sweep retries them.
	Pending []string `json:"pending,omitempty"`
}
