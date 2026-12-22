package mcpserver

import (
	"context"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// RL-FR-30 (§9, §17.2 optional MCP Apps): the evidence viewer is a read-only ui:// resource with a
// static HTML view; view_evidence is read-only, references it, and stays project scoped.
func TestEvidenceViewerApp(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewMemStore("")
	cas, _ := storage.NewFSCAS(t.TempDir())
	eng := &campaign.Engine{Store: st, CAS: cas, Worker: "w", WorkDir: t.TempDir()}
	a := &app.App{Auth: &auth.Service{Store: st}, Engine: eng, Store: st, RegistryRoots: []string{"../../examples"}}
	dev := &auth.Principal{Kind: "user", Subject: "dev"}
	if _, err := a.CreateProject(auth.WithPrincipal(ctx, dev), "demo-order", "demo", "../../examples/warehouse"); err != nil {
		t.Fatal(err)
	}
	ct, stt := mcp.NewInMemoryTransports()
	s := New(a, dev, "test")
	go func() { _ = s.Run(ctx, stt) }()
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()

	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var view *mcp.Tool
	for _, tl := range tools.Tools {
		if tl.Name == "view_evidence" {
			view = tl
		}
	}
	if view == nil || view.Annotations == nil || !view.Annotations.ReadOnlyHint {
		t.Fatalf("view_evidence missing or not read-only: %+v", view)
	}
	if ui, _ := view.Meta["ui"].(map[string]any); ui["resourceUri"] != EvidenceViewURI {
		t.Fatalf("tool _meta does not reference the view: %v", view.Meta)
	}

	res, err := sess.ListResources(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range res.Resources {
		found = found || (r.URI == EvidenceViewURI && r.MIMEType == EvidenceViewMIME)
	}
	if !found {
		t.Fatalf("ui resource not listed: %+v", res.Resources)
	}
	rr, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: EvidenceViewURI})
	if err != nil || len(rr.Contents) != 1 || rr.Contents[0].MIMEType != EvidenceViewMIME {
		t.Fatalf("%v %+v", err, rr)
	}
	html := rr.Contents[0].Text
	for _, banned := range []string{"innerHTML", "fetch(", "XMLHttpRequest", "WebSocket", "tools/call", "<script src", "<form", "eval("} {
		if strings.Contains(html, banned) {
			t.Errorf("viewer contains %q", banned)
		}
	}
	if !strings.Contains(html, "default-src 'none'") || !strings.Contains(html, "ui/notifications/tool-result") {
		t.Error("viewer must declare a deny-by-default CSP and render tool results")
	}
	if _, err := sess.ReadResource(ctx, &mcp.ReadResourceParams{URI: "ui://rolloutlab/../etc/passwd"}); err == nil {
		t.Error("unknown ui resource served")
	}

	for _, args := range []map[string]any{
		{"project_id": "demo-order", "run_id": "cmp_missing"},
		{"project_id": "other", "run_id": "cmp_1"},
		{"project_id": "../x", "run_id": "y"},
	} {
		r, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "view_evidence", Arguments: args})
		if err == nil && !r.IsError {
			t.Errorf("view_evidence %v succeeded", args)
		}
	}
}

// RL-FR-30: the evidence view is bounded, marks the selected candidate, keeps untested checkpoints
// out of the recovery list and never turns a missing result into a pass.
func TestEvidenceViewBounded(t *testing.T) {
	c := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateRehearsing, Verdict: domain.VerdictPending}
	v := evidence(c, nil)
	if v.ResultAvailable || v.Run.GatePassed || v.Run.GateExitCode == 0 || v.ViewURI != EvidenceViewURI {
		t.Fatalf("no-result view: %+v", v)
	}
	sel := "cand-01"
	r := &campaign.Result{SelectedCandidate: &sel, Digests: map[string]string{"ir": "sha256:x"},
		Coverage: campaign.Coverage{Model: "bounded", Statement: strings.Repeat("s", MaxText+10)}}
	for i := 0; i < MaxItems+5; i++ {
		id := "cand-x"
		if i == 0 {
			id = sel
		}
		r.Candidates = append(r.Candidates, campaign.CandidateResult{ID: id, Origin: "model", Actions: make([]string, MaxItems+3),
			Recovery: []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryRollbackTested}}})
	}
	v = evidence(c, r)
	if !v.ResultAvailable || v.Total != MaxItems+5 || len(v.Candidates) != MaxItems {
		t.Fatalf("candidates not bounded: total %d shown %d", v.Total, len(v.Candidates))
	}
	if !v.Candidates[0].Selected || v.Candidates[1].Selected {
		t.Fatal("selected candidate not marked")
	}
	if len(v.Candidates[0].Actions) != MaxItems+1 || !strings.HasPrefix(v.Candidates[0].Actions[MaxItems], "… ") {
		t.Fatalf("actions not bounded: %d", len(v.Candidates[0].Actions))
	}
	if len(v.Coverage.Statement) > MaxText+len("…") {
		t.Fatal("statement not clipped")
	}
}
