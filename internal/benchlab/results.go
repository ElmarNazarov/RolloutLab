package benchlab

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Arm status values. NOT_RUN and ERROR are never a result and never count as pass.
const (
	StatusOK     = "OK"
	StatusNotRun = "NOT_RUN"
	StatusError  = "ERROR"
)

// CandidateOutcome is one candidate of a campaign result.
type CandidateOutcome struct {
	ID      string   `json:"id"`
	Origin  string   `json:"origin,omitempty"`
	Model   string   `json:"model"`
	Lab     string   `json:"lab"`
	Actions []string `json:"actions,omitempty"`
}

// CampaignOutcome is what the harness keeps of one campaign (the planner arm, model off).
type CampaignOutcome struct {
	Status          string             `json:"status"` // OK | ERROR
	Error           string             `json:"error,omitempty"`
	CampaignID      string             `json:"campaignId,omitempty"`
	BundleID        string             `json:"bundleId,omitempty"`
	Verdict         string             `json:"verdict,omitempty"`
	GatePassed      bool               `json:"gatePassed"`
	Selected        string             `json:"selected,omitempty"`
	SelectedActions []string           `json:"selectedActions,omitempty"`
	NegativeControl string             `json:"negativeControl,omitempty"`
	PRAuthor        *CandidateOutcome  `json:"prAuthor,omitempty"`
	Candidates      []CandidateOutcome `json:"candidates,omitempty"`
	StatesExplored  int                `json:"statesExplored,omitempty"`
	Exhaustive      bool               `json:"exhaustiveWithinBounds"`
	MaxStates       int                `json:"maxStates,omitempty"`
	CoverageGaps    int                `json:"coverageGaps"`
	LabRuntime      string             `json:"labRuntime,omitempty"`
	Cold            bool               `json:"cold"`
	StartedAt       time.Time          `json:"startedAt"`
	WallSeconds     float64            `json:"wallSeconds"`
}

// ReplayOutcome is one rerun of a campaign verdict from its signed bundle (RL-NFR-05).
type ReplayOutcome struct {
	Status      string    `json:"status"`
	Error       string    `json:"error,omitempty"`
	Verdict     string    `json:"verdict,omitempty"`
	Matches     bool      `json:"matches"`
	Differences []string  `json:"differences,omitempty"`
	StartedAt   time.Time `json:"startedAt"`
	WallSeconds float64   `json:"wallSeconds"`
}

// ArmOutcome is a comparison arm that may not run (model on; static linter).
type ArmOutcome struct {
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Tool     string   `json:"tool,omitempty"`
	Findings []string `json:"findings,omitempty"`
	// Flagged: the linter reported at least one finding beyond the generic timeout hygiene rules.
	Flagged bool `json:"flagged"`
	// Breaking: at least one finding is a compatibility rule (dropped/renamed column or table,
	// required or NOT NULL field, type change).
	Breaking bool `json:"breaking"`
}

// AIBudget records the model budget of the model-on arm (zero when no model is configured).
type AIBudget struct {
	Provider        string `json:"provider"`
	MaxInputTokens  int    `json:"maxInputTokens"`
	MaxOutputTokens int    `json:"maxOutputTokens"`
	UsedInput       int    `json:"usedInputTokens"`
	UsedOutput      int    `json:"usedOutputTokens"`
}

// CaseResult is the per-case results file (benchmarks/results/lab/cases/<id>.json). It is written
// after every phase, so a partial run loses at most the phase in progress.
type CaseResult struct {
	Benchmark string `json:"benchmark"`
	// LabMode is "docker" (lab campaigns) or "model" (model-only dry run: no lab evidence).
	LabMode          string           `json:"labMode"`
	ID               string           `json:"id"`
	Family           string           `json:"family"`
	Label            Label            `json:"label"`
	Holdout          bool             `json:"holdout"`
	DefinitionDigest string           `json:"definitionDigest"`
	InputDigest      string           `json:"inputDigest"`
	Expected         Expected         `json:"expected"`
	Campaign         *CampaignOutcome `json:"campaign,omitempty"`
	Replays          []ReplayOutcome  `json:"replays,omitempty"`
	ModelOn          ArmOutcome       `json:"modelOn"`
	AIBudget         AIBudget         `json:"aiBudget"`
	Linter           ArmOutcome       `json:"linter"`
	UpdatedAt        time.Time        `json:"updatedAt"`
}

// FileName is the results file name of a case id (slashes are not path separators here).
func FileName(id string) string { return strings.ReplaceAll(id, "/", "__") + ".json" }

// LoadResult reads a case result; a missing file is (nil, nil).
func LoadResult(dir, id string) (*CaseResult, error) {
	b, err := os.ReadFile(filepath.Join(dir, FileName(id)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r CaseResult
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// SaveResult writes a case result atomically (temporary file, then rename).
func SaveResult(dir string, r *CaseResult) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	p := filepath.Join(dir, FileName(r.ID))
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}
