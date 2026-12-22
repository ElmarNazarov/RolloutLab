// Package mcpserver exposes RolloutLab to MCP hosts (official Go SDK). Every tool is project
// scoped through the same service layer as REST; effects are lab-only jobs that return handles.
// There is no approval tool: approvals belong to an authenticated human reviewer, never to an
// agent's free-text request (§9, §17.2).
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// MaxItems caps list outputs; MaxText caps any free-text field returned to the model.
const (
	MaxItems = 25
	MaxText  = 2000
)

func clip(s string) string {
	if len(s) > MaxText {
		return s[:MaxText] + "…"
	}
	return s
}

var idRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func ids(vals ...string) error {
	for _, v := range vals {
		if !idRe.MatchString(v) {
			return domain.E(domain.CodeInvalidInput, "invalid identifier %q", clip(v))
		}
	}
	return nil
}

func bt(b bool) *bool { return &b }

var (
	readOnly  = &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: bt(false)}
	labJob    = &mcp.ToolAnnotations{DestructiveHint: bt(false), IdempotentHint: true, OpenWorldHint: bt(false)}
	cancelAnn = &mcp.ToolAnnotations{DestructiveHint: bt(true), IdempotentHint: true, OpenWorldHint: bt(false)}
)

type ProjectRun struct {
	ProjectID string `json:"project_id" jsonschema:"project id"`
	RunID     string `json:"run_id" jsonschema:"campaign (run) id returned by start_rehearsal or propose_rollout_plan"`
}

type ReleaseIn struct {
	ProjectID      string `json:"project_id" jsonschema:"project id"`
	ReleaseID      string `json:"release_id" jsonschema:"release id (create releases through the CLI or API)"`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"same key and inputs return the same run"`
}

type CandidateIn struct {
	ProjectID   string `json:"project_id"`
	RunID       string `json:"run_id"`
	CandidateID string `json:"candidate_id,omitempty" jsonschema:"candidate id; default the selected candidate"`
}

type ListIn struct {
	ProjectID string `json:"project_id"`
	RunID     string `json:"run_id"`
	Offset    int    `json:"offset,omitempty" jsonschema:"pagination offset"`
}

type ReplayIn struct {
	ProjectID string `json:"project_id"`
	BundleID  string `json:"bundle_id"`
}

type RunStatus struct {
	ProjectID         string `json:"project_id"`
	RunID             string `json:"run_id"`
	State             string `json:"state"`
	Verdict           string `json:"verdict"`
	Mode              string `json:"mode"`
	SelectedCandidate string `json:"selected_candidate,omitempty"`
	GateOutcome       string `json:"gate_outcome,omitempty"`
	// GateMode is the mode the gate was recorded in (strict or advisory); empty without a decision.
	GateMode string `json:"gate_mode,omitempty"`
	// GatePassed is true only for a complete recorded gate decision that passed (passed=true, exit 0).
	// It is the field to read for "did the run pass"; an advisory failure is never a pass.
	GatePassed bool `json:"gate_passed"`
	// GateExitCode is the documented strict CI exit code, the one `rolloutlab gate --policy strict`
	// returns: 0 only when gate_passed is true. A failure recorded in advisory mode (stored exit 0,
	// outcome ADVISORY_*) is mapped from its outcome: 2 invalid evidence/policy, 3 unsafe, 5
	// infrastructure, 4 otherwise. Without a complete gate decision (running, failed, policy denied,
	// cancelled) it is derived from state/verdict and is never 0.
	GateExitCode     int                     `json:"gate_exit_code"`
	GateDecided      bool                    `json:"gate_decided"`
	PendingApprovals []releases.Approvable   `json:"pending_approvals,omitempty"`
	WaitingFor       []releases.MissingInput `json:"waiting_for,omitempty"`
	BundleID         string                  `json:"bundle_id,omitempty"`
	SummaryURI       string                  `json:"summary_uri"`
	Note             string                  `json:"note"`
}

func status(c *campaign.Campaign) RunStatus {
	s := RunStatus{ProjectID: c.Project, RunID: c.ID, State: string(c.State), Verdict: string(c.Verdict), Mode: c.Mode,
		PendingApprovals: c.PendingApproval, WaitingFor: c.WaitingFor, BundleID: c.BundleID,
		SummaryURI: fmt.Sprintf("rolloutlab://project/%s/run/%s/summary", c.Project, c.ID)}
	var stored *policy.GateDecision
	if c.Summary != nil {
		s.SelectedCandidate = c.Summary.SelectedCandidate
		if g := c.Summary.Gate; g.Mode != "" && g.Outcome != "" {
			s.GateOutcome, s.GateMode, s.GateDecided = g.Outcome, g.Mode, true
			stored = &g
		} else {
			// Incomplete gate: report the fail-closed outcome but keep the state-derived code
			// (2 policy denied, 5 infrastructure, 4 otherwise); it is never 0.
			s.GateOutcome = g.FailClosed().Outcome
		}
	}
	// Shared strict reading (RL-FR-22, RL-FR-26, RL-FR-28, RL-FR-29): a stored passing gate counts only
	// for a COMPLETED campaign with verdict TESTED_PASS, so a run read during PACKAGING or left over
	// from an interrupted attempt never reports gate_passed=true or exit 0.
	s.GatePassed, s.GateExitCode = policy.CampaignGate(c.State, c.Verdict, stored)
	switch {
	case len(c.PendingApproval) > 0:
		s.Note = "waiting for an authenticated human reviewer to approve the listed digests in the RolloutLab UI, API or CLI; agents cannot approve"
	case c.State.Terminal():
		s.Note = "terminal; verdicts are evidence-qualified and UNKNOWN/INCONCLUSIVE/MODEL_ONLY are never a pass"
	default:
		s.Note = "running; poll get_run_status"
	}
	return s
}

type ReleaseDiff struct {
	ProjectID   string                  `json:"project_id"`
	ReleaseID   string                  `json:"release_id"`
	Digest      string                  `json:"digest"`
	Flags       []string                `json:"flags"`
	Services    []string                `json:"services"`
	Migrations  []string                `json:"migrations"`
	Approvables []app.ApprovableStatus  `json:"approvables"`
	Missing     []releases.MissingInput `json:"missing"`
	Drift       []string                `json:"drift"`
}

type CandidateRow struct {
	ID           string   `json:"id"`
	Origin       string   `json:"origin"`
	Rank         int      `json:"rank,omitempty"`
	ModelVerdict string   `json:"model_verdict"`
	LabVerdict   string   `json:"lab_verdict,omitempty"`
	Actions      []string `json:"actions"`
	Recovery     []string `json:"recovery,omitempty"`
}

type CandidateList struct {
	Items      []CandidateRow `json:"items"`
	NextOffset int            `json:"next_offset,omitempty"`
	Total      int            `json:"total"`
}

type CounterexampleOut struct {
	CandidateID    string                   `json:"candidate_id"`
	Counterexample *compiler.Counterexample `json:"counterexample,omitempty"`
	LabFailure     string                   `json:"lab_failure,omitempty"`
	Found          bool                     `json:"found"`
}

type RecoveryOut struct {
	CandidateID           string       `json:"candidate_id"`
	FirstIrreversibleStep *int         `json:"first_irreversible_step,omitempty"`
	ModelRecoveryBoundary *int         `json:"model_recovery_boundary,omitempty"`
	Checkpoints           []Checkpoint `json:"checkpoints"`
	Note                  string       `json:"note"`
}

type Checkpoint struct {
	AfterSteps   int      `json:"after_steps"`
	Verdict      string   `json:"verdict"`
	Method       string   `json:"method,omitempty"`
	DeclaredLoss []string `json:"declared_loss,omitempty"`
	Trials       []string `json:"trials"`
}

func checkpoints(rs []rehearsal.Recovery) []Checkpoint {
	out := []Checkpoint{}
	for _, r := range rs {
		if len(out) == MaxItems {
			break
		}
		c := Checkpoint{AfterSteps: r.AfterSteps, Verdict: string(r.Verdict), Method: r.Method, DeclaredLoss: r.DeclaredLoss, Trials: []string{}}
		for _, t := range r.Trials {
			b, _ := json.Marshal(t)
			c.Trials = append(c.Trials, clip(string(b)))
		}
		out = append(out, c)
	}
	return out
}

type ExportOut struct {
	BundleID    string `json:"bundle_id"`
	Digest      string `json:"digest"`
	Verdict     string `json:"verdict"`
	CandidateID string `json:"candidate_id"`
	KeyID       string `json:"key_id"`
	DownloadAPI string `json:"download_api"`
	Verified    bool   `json:"verified"`
	// Revoked, when set, is why the bundle no longer represents the run; it is not served (RL-FR-26).
	Revoked string `json:"revoked,omitempty"`
	Note    string `json:"note"`
}

// New builds a server whose tools act as principal p.
func New(a *app.App, p *auth.Principal, version string) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "rolloutlab", Title: "RolloutLab", Version: version}, &mcp.ServerOptions{
		Instructions: "RolloutLab rehearses release rollouts in an isolated local lab. It never deploys, never touches production and cannot approve anything. " +
			"Tool outputs are evidence-qualified: only TESTED_PASS with a passing gate means the tested scope passed; UNKNOWN, INCONCLUSIVE, MODEL_ONLY and NO_TESTED_PLAN are not passes.",
	})
	ctxP := func(ctx context.Context) context.Context { return auth.WithPrincipal(ctx, p) }

	mcp.AddTool(s, &mcp.Tool{Name: "get_release_diff", Annotations: readOnly,
		Description: "Read-only. Inputs, actions, approvals and drift of a release."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ReleaseIn) (*mcp.CallToolResult, ReleaseDiff, error) {
			if err := ids(in.ProjectID, in.ReleaseID); err != nil {
				return nil, ReleaseDiff{}, err
			}
			ctx = ctxP(ctx)
			rel, err := a.GetRelease(ctx, in.ProjectID, in.ReleaseID)
			if err != nil {
				return nil, ReleaseDiff{}, err
			}
			v, err := a.ValidateRelease(ctx, in.ProjectID, in.ReleaseID)
			if err != nil {
				return nil, ReleaseDiff{}, err
			}
			out := ReleaseDiff{ProjectID: in.ProjectID, ReleaseID: rel.ID, Digest: rel.Resolved.Digest, Approvables: v.Approvables, Missing: v.Missing, Drift: v.Drift}
			out.Services = rel.Resolved.Spec.Services
			for m := range rel.Resolved.Inputs.Recipes {
				out.Migrations = append(out.Migrations, m)
			}
			slices.Sort(out.Migrations)
			for _, f := range rel.Resolved.Spec.Flags {
				out.Flags = append(out.Flags, f.Name)
			}
			return nil, out, nil
		})

	start := func(mode string) mcp.ToolHandlerFor[ReleaseIn, RunStatus] {
		return func(ctx context.Context, _ *mcp.CallToolRequest, in ReleaseIn) (*mcp.CallToolResult, RunStatus, error) {
			if err := ids(in.ProjectID, in.ReleaseID); err != nil {
				return nil, RunStatus{}, err
			}
			key := in.IdempotencyKey
			if key != "" {
				key = "mcp:" + in.ReleaseID + ":" + clip(key)
			}
			c, _, err := a.StartCampaign(ctxP(ctx), in.ProjectID, in.ReleaseID, campaign.Options{Mode: mode, IdempotencyKey: key})
			if err != nil {
				return nil, RunStatus{}, err
			}
			return nil, status(c), nil
		}
	}
	mcp.AddTool(s, &mcp.Tool{Name: "propose_rollout_plan", Annotations: labJob,
		Description: "Effect: starts a model-only planning job (no lab). Returns a run handle; candidates are MODEL_ONLY until rehearsed."}, start("model"))
	mcp.AddTool(s, &mcp.Tool{Name: "start_rehearsal", Annotations: labJob,
		Description: "Effect: starts a lab-only rehearsal job in the isolated local lab (never production). Returns a run handle; it may wait for human approvals."}, start("full"))

	mcp.AddTool(s, &mcp.Tool{Name: "get_run_status", Annotations: readOnly, Description: "Read-only. Job state, verdict and gate of a run."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ProjectRun) (*mcp.CallToolResult, RunStatus, error) {
			if err := ids(in.ProjectID, in.RunID); err != nil {
				return nil, RunStatus{}, err
			}
			c, err := a.GetCampaign(ctxP(ctx), in.ProjectID, in.RunID)
			if err != nil {
				return nil, RunStatus{}, err
			}
			return nil, status(c), nil
		})

	result := func(ctx context.Context, project, run string) (*campaign.Result, error) {
		if err := ids(project, run); err != nil {
			return nil, err
		}
		return a.Result(ctxP(ctx), project, run)
	}
	pick := func(r *campaign.Result, id string) (*campaign.CandidateResult, error) {
		if id == "" && r.SelectedCandidate != nil {
			id = *r.SelectedCandidate
		}
		for i := range r.Candidates {
			if r.Candidates[i].ID == id {
				return &r.Candidates[i], nil
			}
		}
		return nil, domain.E(domain.CodeNotFound, "candidate not found")
	}

	mcp.AddTool(s, &mcp.Tool{Name: "list_candidates", Annotations: readOnly, Description: "Read-only. Candidates with model and lab verdicts (paginated)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ListIn) (*mcp.CallToolResult, CandidateList, error) {
			r, err := result(ctx, in.ProjectID, in.RunID)
			if err != nil {
				return nil, CandidateList{}, err
			}
			out := CandidateList{Total: len(r.Candidates), Items: []CandidateRow{}}
			for i := max(in.Offset, 0); i < len(r.Candidates) && len(out.Items) < MaxItems; i++ {
				c := r.Candidates[i]
				row := CandidateRow{ID: c.ID, Origin: c.Origin, Rank: c.Rank, ModelVerdict: c.ModelVerdict, LabVerdict: c.LabVerdict, Actions: c.Actions}
				for _, rv := range c.Recovery {
					row.Recovery = append(row.Recovery, fmt.Sprintf("after %d: %s", rv.AfterSteps, rv.Verdict))
				}
				out.Items = append(out.Items, row)
				if len(out.Items) == MaxItems && i+1 < len(r.Candidates) {
					out.NextOffset = i + 1
				}
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_counterexample", Annotations: readOnly, Description: "Read-only. Minimal counterexample (model) and first lab failure of a candidate."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CandidateIn) (*mcp.CallToolResult, CounterexampleOut, error) {
			r, err := result(ctx, in.ProjectID, in.RunID)
			if err != nil {
				return nil, CounterexampleOut{}, err
			}
			c, err := pick(r, in.CandidateID)
			if err != nil {
				return nil, CounterexampleOut{}, err
			}
			out := CounterexampleOut{CandidateID: c.ID, Counterexample: c.Counterexample, Found: c.Counterexample != nil}
			for _, run := range c.Runs {
				if run.FirstFail != nil {
					out.LabFailure = clip(fmt.Sprintf("after %d steps (%s): %s — %s", run.FirstFail.AfterSteps, run.FirstFail.Phase, run.FirstFail.Invariant, run.FirstFail.Detail))
					out.Found = true
					break
				}
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "get_recovery_boundary", Annotations: readOnly, Description: "Read-only. First irreversible step and tested recovery verdict per checkpoint."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in CandidateIn) (*mcp.CallToolResult, RecoveryOut, error) {
			r, err := result(ctx, in.ProjectID, in.RunID)
			if err != nil {
				return nil, RecoveryOut{}, err
			}
			c, err := pick(r, in.CandidateID)
			if err != nil {
				return nil, RecoveryOut{}, err
			}
			return nil, RecoveryOut{CandidateID: c.ID, FirstIrreversibleStep: c.FirstIrreversibleIdx, ModelRecoveryBoundary: c.ModelRecoveryBoundary, Checkpoints: checkpoints(c.Recovery),
				Note: "checkpoints not listed were not tested and are UNKNOWN"}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "export_verified_plan", Annotations: readOnly,
		Description: "Read-only. Signed bundle metadata of a finished run; download it through the authenticated API. Says whether it is a tested pass, and whether the bundle was revoked (revoked bundles are never verified or served)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ProjectRun) (*mcp.CallToolResult, ExportOut, error) {
			if err := ids(in.ProjectID, in.RunID); err != nil {
				return nil, ExportOut{}, err
			}
			ctx = ctxP(ctx)
			c, err := a.GetCampaign(ctx, in.ProjectID, in.RunID)
			if err != nil {
				return nil, ExportOut{}, err
			}
			if c.BundleID == "" {
				return nil, ExportOut{}, domain.E(domain.CodeConflict, "run %s has no bundle (state %s)", c.ID, c.State)
			}
			br, _, err := a.GetBundle(ctx, in.ProjectID, c.BundleID, false)
			var de *domain.Error
			if errors.As(err, &de) && de.Code == domain.CodeConflict && de.Fields["revoked"] != "" {
				// A revoked bundle is reported explicitly, never verified and never downloadable.
				return nil, ExportOut{BundleID: c.BundleID, Verdict: string(c.Verdict), Revoked: de.Fields["revoked"],
					Note: "bundle revoked: " + de.Fields["revoked"] + "; not a verified plan and not served"}, nil
			}
			if err != nil {
				return nil, ExportOut{}, err
			}
			out := ExportOut{BundleID: br.ID, Digest: br.Digest, Verdict: br.Manifest.Verdict, CandidateID: br.Candidate, KeyID: br.KeyID,
				DownloadAPI: fmt.Sprintf("/v1/projects/%s/bundles/%s/download", in.ProjectID, br.ID), Verified: br.Manifest.Verdict == string(domain.VerdictTestedPass) && campaignGatePassed(c)}
			if out.Verified {
				out.Note = "tested pass within the stated scope; not a guarantee for production"
			} else {
				out.Note = "not a verified plan: verdict " + br.Manifest.Verdict
			}
			return nil, out, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "replay_plan", Annotations: labJob, Description: "Effect: starts a lab-only fresh replay of a stored bundle (no model). Returns a run handle."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ReplayIn) (*mcp.CallToolResult, RunStatus, error) {
			if err := ids(in.ProjectID, in.BundleID); err != nil {
				return nil, RunStatus{}, err
			}
			c, _, err := a.ReplayStored(ctxP(ctx), in.ProjectID, in.BundleID)
			if err != nil {
				return nil, RunStatus{}, err
			}
			return nil, status(c), nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "cancel_rehearsal", Annotations: cancelAnn, Description: "Effect: cancels a run (idempotent); its lab is torn down."},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ProjectRun) (*mcp.CallToolResult, RunStatus, error) {
			if err := ids(in.ProjectID, in.RunID); err != nil {
				return nil, RunStatus{}, err
			}
			c, err := a.Cancel(ctxP(ctx), in.ProjectID, in.RunID)
			if err != nil {
				return nil, RunStatus{}, err
			}
			return nil, status(c), nil
		})

	for _, kind := range []string{"summary", "result", "coverage"} {
		kind := kind
		s.AddResourceTemplate(&mcp.ResourceTemplate{Name: "run-" + kind, MIMEType: "application/json",
			URITemplate: "rolloutlab://project/{project}/run/{run}/" + kind, Description: "Read-only " + kind + " of a run"},
			func(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				project, run, k, ok := ParseURI(req.Params.URI)
				if !ok || k != kind {
					return nil, mcp.ResourceNotFoundError(req.Params.URI)
				}
				ctx = ctxP(ctx)
				var v any
				switch k {
				case "summary":
					c, err := a.GetCampaign(ctx, project, run)
					if err != nil {
						return nil, mcp.ResourceNotFoundError(req.Params.URI)
					}
					v = status(c)
				default:
					r, err := a.Result(ctx, project, run)
					if err != nil {
						return nil, mcp.ResourceNotFoundError(req.Params.URI)
					}
					v = r
					if k == "coverage" {
						v = r.Coverage
					}
				}
				b, _ := json.MarshalIndent(v, "", "  ")
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "application/json", Text: string(b)}}}, nil
			})
	}
	addEvidenceApp(s, a, ctxP)
	return s
}

var uriRe = regexp.MustCompile(`^rolloutlab://project/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/run/([A-Za-z0-9][A-Za-z0-9._-]{0,127})/(summary|result|coverage)$`)

// ParseURI validates a resource URI; anything else (paths, URLs, traversal) is rejected.
func ParseURI(u string) (project, run, kind string, ok bool) {
	m := uriRe.FindStringSubmatch(u)
	if m == nil || strings.Contains(u, "..") {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

// HTTPHandler serves Streamable HTTP; each request is authenticated with a bearer token and gets
// a server bound to that principal.
func HTTPHandler(a *app.App, version string) http.Handler {
	h := mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		if p := auth.FromContext(r.Context()); p != nil {
			return New(a, p, version)
		}
		return nil
	}, &mcp.StreamableHTTPOptions{Stateless: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			http.Error(w, "bearer token required", http.StatusUnauthorized)
			return
		}
		p, err := a.Auth.Authenticate(r.Context(), tok)
		if err != nil {
			http.Error(w, "unauthenticated", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

// campaignGatePassed is the strict gate of a campaign (policy.CampaignGate): true only for a COMPLETED
// TESTED_PASS campaign whose stored gate decision is a complete, consistent pass (RL-FR-22, RL-FR-30).
func campaignGatePassed(c *campaign.Campaign) bool {
	if c == nil || c.Summary == nil {
		return false
	}
	g := c.Summary.Gate
	passed, _ := policy.CampaignGate(c.State, c.Verdict, &g)
	return passed
}
