package compiler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// MaxPlannerOutput caps planner stdout.
const MaxPlannerOutput = 64 << 20

type Guard struct {
	Kind    string   `json:"kind"`
	Service string   `json:"service,omitempty"`
	Version string   `json:"version,omitempty"`
	Feature string   `json:"feature,omitempty"`
	Channel string   `json:"channel,omitempty"`
	Allowed []string `json:"allowed,omitempty"`
	Reason  string   `json:"reason"`
}

type Violation struct {
	Invariant string `json:"invariant"`
	Kind      string `json:"kind"`
	Subject   string `json:"subject"`
	Detail    string `json:"detail"`
}

type StepPlan struct {
	Index                   int         `json:"index"`
	Action                  string      `json:"action"`
	Guards                  []Guard     `json:"guards"`
	StateHash               string      `json:"stateHash"`
	ModelRollbackSafe       bool        `json:"modelRollbackSafe"`
	ModelRollbackViolations []Violation `json:"modelRollbackViolations,omitempty"`
	AfterBarrier            bool        `json:"afterBarrier"`
}

type Score struct {
	BarrierTail       int    `json:"barrierTail"`
	RollbackExposure  int    `json:"rollbackExposure"`
	Downtime          int    `json:"downtime"`
	Complexity        int    `json:"complexity"`
	ExperimentalCostS int    `json:"experimentalCostS"`
	Tie               string `json:"tie"`
}

type PlannedCandidate struct {
	ID                     string     `json:"id"`
	Rank                   int        `json:"rank"`
	PathHash               string     `json:"pathHash"`
	Actions                []string   `json:"actions"`
	Steps                  []StepPlan `json:"steps"`
	Score                  Score      `json:"score"`
	FirstIrreversibleIndex *int       `json:"firstIrreversibleIndex"`
	ModelRecoveryBoundary  *int       `json:"modelRecoveryBoundary"`
	Coverage               string     `json:"coverage"`
	Unknowns               []string   `json:"unknowns,omitempty"`
}

type Counterexample struct {
	ID          string    `json:"id"`
	Actions     []string  `json:"actions"`
	Violation   Violation `json:"violation"`
	StateHash   string    `json:"stateHash"`
	Minimality  string    `json:"minimality"`
	OriginalLen int       `json:"originalLen"`
}

type SuppliedResult struct {
	ID             string          `json:"id"`
	Verdict        string          `json:"verdict"`
	Detail         string          `json:"detail"`
	FailingStep    *int            `json:"failingStep,omitempty"`
	Counterexample *Counterexample `json:"counterexample,omitempty"`
}

type CoverageGap struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Detail  string `json:"detail"`
}

type PruneEntry struct {
	Kind          string `json:"kind"`
	Count         int    `json:"count"`
	Justification string `json:"justification"`
}

type CodeChangeProposal struct {
	ID               string   `json:"id"`
	Status           string   `json:"status"`
	RequiresApproval bool     `json:"requiresApproval"`
	Blocking         string   `json:"blocking"`
	Proposal         string   `json:"proposal"`
	Evidence         []string `json:"evidence"`
}

type ProofScope struct {
	ExhaustiveWithinBounds bool     `json:"exhaustiveWithinBounds"`
	MaxStates              int      `json:"maxStates"`
	MaxTransitions         int      `json:"maxTransitions"`
	EncodedInvariants      []string `json:"encodedInvariants"`
	ReducerOnlyInvariants  []string `json:"reducerOnlyInvariants"`
	Statement              string   `json:"statement"`
}

type Stats struct {
	StatesExplored int  `json:"statesExplored"`
	Edges          int  `json:"edges"`
	UnsafeStates   int  `json:"unsafeStates"`
	UnknownStates  int  `json:"unknownStates"`
	GoalStates     int  `json:"goalStates"`
	PathExpansions int  `json:"pathExpansions"`
	Truncated      bool `json:"truncated"`
	ElapsedMs      int  `json:"elapsedMs"`
}

// PlanResult mirrors the planner output contract (schemas/plan/plan-result.v1.schema.json).
type PlanResult struct {
	ResultVersion      string               `json:"resultVersion"`
	EngineVersion      string               `json:"engineVersion"`
	IRDigest           string               `json:"irDigest"`
	Seed               uint64               `json:"seed"`
	Verdict            string               `json:"verdict"`
	ValidationErrors   []string             `json:"validationErrors,omitempty"`
	Stats              Stats                `json:"stats"`
	Candidates         []PlannedCandidate   `json:"candidates"`
	Counterexamples    []Counterexample     `json:"counterexamples"`
	Supplied           []SuppliedResult     `json:"supplied"`
	CoverageGaps       []CoverageGap        `json:"coverageGaps"`
	PruningLog         []PruneEntry         `json:"pruningLog"`
	CodeChangeRequired []CodeChangeProposal `json:"codeChangeRequired"`
	Solver             json.RawMessage      `json:"solver"`
	ProofScope         ProofScope           `json:"proofScope"`
	StateGraph         json.RawMessage      `json:"stateGraph,omitempty"`
}

// Planner runs the Rust engine as an isolated subprocess.
type Planner struct {
	Binary  string
	Timeout time.Duration
	Z3      string // optional external solver binary
}

// FindPlanner locates the planner binary: $ROLLOUTLAB_PLANNER, next to the executable, ./bin, PATH.
func FindPlanner() (string, error) {
	if p := os.Getenv("ROLLOUTLAB_PLANNER"); p != "" {
		return p, nil
	}
	name := "rolloutlab-planner"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if exe, err := os.Executable(); err == nil {
		p := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(p); err == nil {
			return p, nil
		}
	}
	for _, p := range []string{filepath.Join("bin", name), filepath.Join("..", "..", "bin", name)} {
		if _, err := os.Stat(p); err == nil {
			return filepath.Abs(p)
		}
	}
	return exec.LookPath(name)
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if l.Len()+len(p) > l.limit {
		return 0, errors.New("planner output exceeds limit")
	}
	return l.Buffer.Write(p)
}

// Plan runs `rolloutlab-planner plan` with the IR on stdin.
func (p *Planner) Plan(ctx context.Context, ir *IR, withGraph bool) (*PlanResult, []byte, error) {
	in, err := json.Marshal(ir)
	if err != nil {
		return nil, nil, err
	}
	to := p.Timeout
	if to <= 0 {
		to = 60 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	args := []string{"plan"}
	if withGraph {
		args = append(args, "--graph")
	}
	if p.Z3 != "" {
		args = append(args, "--z3", p.Z3)
	}
	cmd := exec.CommandContext(ctx, p.Binary, args...)
	cmd.Env = []string{} // no inherited secrets
	cmd.Stdin = bytes.NewReader(in)
	out := &limitedBuffer{limit: MaxPlannerOutput}
	cmd.Stdout = out
	cmd.Stderr = io.Discard
	runErr := cmd.Run()
	if ctx.Err() == context.DeadlineExceeded {
		return nil, nil, domain.E(domain.CodeInconclusive, "planner exceeded %s deadline", to)
	}
	var res PlanResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		if runErr != nil {
			return nil, nil, domain.Wrap(domain.CodeInternal, runErr, "planner failed")
		}
		return nil, nil, domain.Wrap(domain.CodeInternal, err, "planner output is not a plan result")
	}
	if res.ResultVersion != "rolloutlab.io/plan-result/v1" {
		var e struct {
			Error struct{ Code, Message string } `json:"error"`
		}
		_ = json.Unmarshal(out.Bytes(), &e)
		if e.Error.Code != "" {
			return nil, nil, domain.E(domain.Code(e.Error.Code), "planner: %s", e.Error.Message)
		}
		return nil, nil, domain.E(domain.CodeInternal, "unexpected planner result version %q", res.ResultVersion)
	}
	if res.Verdict == "INVALID_INPUT" {
		return &res, out.Bytes(), domain.E(domain.CodeInvalidInput, "IR rejected by planner: %v", res.ValidationErrors)
	}
	return &res, out.Bytes(), nil
}

// Version runs `rolloutlab-planner version`.
func (p *Planner) Version(ctx context.Context) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, p.Binary, "version")
	cmd.Env = []string{}
	out := &limitedBuffer{limit: 1 << 16}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		return "", domain.Wrap(domain.CodeInternal, err, "planner version")
	}
	return string(bytes.TrimSpace(out.Bytes())), nil
}
