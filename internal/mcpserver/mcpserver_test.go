package mcpserver

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

func TestParseURI(t *testing.T) {
	for _, bad := range []string{"rolloutlab://project/../run/x/summary", "file:///etc/passwd", "rolloutlab://project/a/run/b/raw", "rolloutlab://project/a/run/b/summary?x=1"} {
		if _, _, _, ok := ParseURI(bad); ok {
			t.Fatalf("accepted %s", bad)
		}
	}
	if p, r, k, ok := ParseURI("rolloutlab://project/demo/run/cmp_1/summary"); !ok || p != "demo" || r != "cmp_1" || k != "summary" {
		t.Fatal("valid uri rejected")
	}
}

// RL-FR-30, RL-T-01, RL-T-26: tools are scoped, bounded, return handles and cannot approve.
func TestMCPTools(t *testing.T) {
	bin, err := compiler.FindPlanner()
	if err != nil {
		t.Skip("planner binary not built")
	}
	ctx := context.Background()
	st, _ := storage.NewMemStore("")
	cas, _ := storage.NewFSCAS(t.TempDir())
	signer, _ := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "k"))
	eng := &campaign.Engine{Store: st, CAS: cas, Planner: &compiler.Planner{Binary: bin, Timeout: time.Minute}, Signer: signer, Worker: "w", WorkDir: t.TempDir()}
	a := &app.App{Auth: &auth.Service{Store: st}, Engine: eng, Store: st, RegistryRoots: []string{"../../examples"}}
	dev := &auth.Principal{Kind: "user", Subject: "dev"}
	if _, err := a.CreateProject(auth.WithPrincipal(ctx, dev), "demo-order", "demo", "../../examples/warehouse"); err != nil {
		t.Fatal(err)
	}
	rel, err := a.CreateRelease(auth.WithPrincipal(ctx, dev), "demo-order", "release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	ct, stt := mcp.NewInMemoryTransports()
	s := New(a, dev, "test")
	go func() { _ = s.Run(ctx, stt) }()
	cl := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil)
	sess, err := cl.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	tools, err := sess.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range tools.Tools {
		names[tl.Name] = true
		if strings.Contains(tl.Name, "approve") {
			t.Fatal("approval tool exposed")
		}
	}
	for _, want := range []string{"get_release_diff", "propose_rollout_plan", "start_rehearsal", "get_run_status", "list_candidates", "get_counterexample", "get_recovery_boundary", "export_verified_plan", "replay_plan", "cancel_rehearsal"} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}
	r, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "propose_rollout_plan", Arguments: map[string]any{"project_id": "demo-order", "release_id": rel.ID}})
	if err != nil || r.IsError {
		t.Fatalf("%v %+v", err, r)
	}
	sc := r.StructuredContent.(map[string]any)
	if sc["state"] != "WAITING_APPROVAL" || !strings.Contains(sc["note"].(string), "agents cannot approve") {
		t.Fatalf("%v", sc)
	}
	// Another project is invisible.
	r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "get_run_status", Arguments: map[string]any{"project_id": "other", "run_id": sc["run_id"]}})
	if err == nil && !r.IsError {
		t.Fatal("cross-project read allowed")
	}
	r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "get_run_status", Arguments: map[string]any{"project_id": "../x", "run_id": "y"}})
	if err == nil && !r.IsError {
		t.Fatal("invalid id accepted")
	}
}
