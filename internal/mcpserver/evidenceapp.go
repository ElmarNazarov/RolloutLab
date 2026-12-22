package mcpserver

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
)

// Optional MCP App (§9, §17.2): a read-only evidence view. The view_evidence tool returns bounded
// structured evidence (also sent as text, the fallback for hosts without MCP Apps) and references
// a static HTML resource that renders it. The resource makes no network requests, calls no tools
// and offers no write actions.
const (
	EvidenceViewURI  = "ui://rolloutlab/evidence-viewer.html"
	EvidenceViewMIME = "text/html;profile=mcp-app"
)

//go:embed evidence-viewer.html
var evidenceViewerHTML string

type EvidenceCandidate struct {
	ID                    string       `json:"id"`
	Origin                string       `json:"origin"`
	Rank                  int          `json:"rank,omitempty"`
	Selected              bool         `json:"selected"`
	ModelVerdict          string       `json:"model_verdict"`
	LabVerdict            string       `json:"lab_verdict,omitempty"`
	Actions               []string     `json:"actions"`
	FirstIrreversibleStep *int         `json:"first_irreversible_step,omitempty"`
	Recovery              []Checkpoint `json:"recovery"`
	LabFailure            string       `json:"lab_failure,omitempty"`
}

type EvidenceCoverage struct {
	Model       string   `json:"model"`
	Statement   string   `json:"statement"`
	Gaps        int      `json:"gaps"`
	Untested    []string `json:"untested,omitempty"`
	Unsupported []string `json:"unsupported,omitempty"`
}

type EvidenceView struct {
	Run             RunStatus           `json:"run"`
	ResultAvailable bool                `json:"result_available"`
	Coverage        *EvidenceCoverage   `json:"coverage,omitempty"`
	Candidates      []EvidenceCandidate `json:"candidates"`
	Total           int                 `json:"total"`
	Digests         map[string]string   `json:"digests,omitempty"`
	LabRuntime      string              `json:"lab_runtime,omitempty"`
	ViewURI         string              `json:"view_uri"`
	Note            string              `json:"note"`
}

func clipAll(in []string) []string {
	out := []string{}
	for i, s := range in {
		if i == MaxItems {
			out = append(out, fmt.Sprintf("… %d more", len(in)-MaxItems))
			break
		}
		out = append(out, clip(s))
	}
	return out
}

// evidence builds the bounded view of a campaign and, when it has one, its result.
func evidence(c *campaign.Campaign, r *campaign.Result) EvidenceView {
	v := EvidenceView{Run: status(c), Candidates: []EvidenceCandidate{}, ViewURI: EvidenceViewURI}
	if r == nil {
		v.Note = "no result yet; poll get_run_status and call view_evidence again when the run is terminal"
		return v
	}
	v.ResultAvailable, v.Total, v.Digests, v.LabRuntime = true, len(r.Candidates), r.Digests, r.LabRuntime
	v.Coverage = &EvidenceCoverage{Model: r.Coverage.Model, Statement: clip(r.Coverage.Statement), Gaps: len(r.Coverage.Gaps),
		Untested: clipAll(r.Coverage.Untested), Unsupported: clipAll(r.Coverage.Unsupported)}
	for i := 0; i < len(r.Candidates) && i < MaxItems; i++ {
		cr := r.Candidates[i]
		ec := EvidenceCandidate{ID: cr.ID, Origin: cr.Origin, Rank: cr.Rank, ModelVerdict: cr.ModelVerdict, LabVerdict: cr.LabVerdict,
			Actions: clipAll(cr.Actions), FirstIrreversibleStep: cr.FirstIrreversibleIdx, Recovery: checkpoints(cr.Recovery),
			Selected: r.SelectedCandidate != nil && *r.SelectedCandidate == cr.ID}
		for _, run := range cr.Runs {
			if run.FirstFail != nil {
				ec.LabFailure = clip(fmt.Sprintf("after %d steps (%s): %s — %s", run.FirstFail.AfterSteps, run.FirstFail.Phase, run.FirstFail.Invariant, run.FirstFail.Detail))
				break
			}
		}
		v.Candidates = append(v.Candidates, ec)
	}
	v.Note = "read-only evidence; checkpoints not listed were not tested and are UNKNOWN; only TESTED_PASS with gate_passed is a pass for the tested scope"
	return v
}

func addEvidenceApp(s *mcp.Server, a *app.App, ctxP func(context.Context) context.Context) {
	s.AddResource(&mcp.Resource{URI: EvidenceViewURI, Name: "evidence-viewer", Title: "RolloutLab evidence viewer", MIMEType: EvidenceViewMIME,
		Description: "Read-only HTML view of a run's evidence (MCP App); it renders the view_evidence result and has no actions.",
		Meta:        mcp.Meta{"ui": map[string]any{"prefersBorder": true, "csp": map[string]any{"connectDomains": []string{}, "resourceDomains": []string{}}}}},
		func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
			if req.Params.URI != EvidenceViewURI {
				return nil, mcp.ResourceNotFoundError(req.Params.URI)
			}
			return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: EvidenceViewURI, MIMEType: EvidenceViewMIME, Text: evidenceViewerHTML}}}, nil
		})

	mcp.AddTool(s, &mcp.Tool{Name: "view_evidence", Annotations: readOnly,
		Description: "Read-only. Bounded evidence of a run (state, verdict, gate, coverage, candidates, recovery checkpoints, digests), shown in the RolloutLab evidence viewer on hosts that support MCP Apps.",
		Meta:        mcp.Meta{"ui": map[string]any{"resourceUri": EvidenceViewURI}, "ui/resourceUri": EvidenceViewURI}},
		func(ctx context.Context, _ *mcp.CallToolRequest, in ProjectRun) (*mcp.CallToolResult, EvidenceView, error) {
			if err := ids(in.ProjectID, in.RunID); err != nil {
				return nil, EvidenceView{}, err
			}
			ctx = ctxP(ctx)
			c, err := a.GetCampaign(ctx, in.ProjectID, in.RunID)
			if err != nil {
				return nil, EvidenceView{}, err
			}
			if c.ResultDigest == "" {
				return nil, evidence(c, nil), nil
			}
			r, err := a.Result(ctx, in.ProjectID, in.RunID)
			if err != nil {
				return nil, EvidenceView{}, err
			}
			return nil, evidence(c, r), nil
		})
}
