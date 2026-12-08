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
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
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

// RL-FR-29, RL-T-25: a run without a gate decision never reports the pass exit code 0.
func TestRunStatusGateExitCodeWithoutDecision(t *testing.T) {
	cases := []struct {
		state   domain.CampaignState
		verdict domain.Verdict
		want    int
	}{
		{domain.StateFailed, domain.VerdictInfraError, 5},
		{domain.StatePolicyDenied, domain.VerdictUnsupported, 2},
		{domain.StateWaitingApproval, domain.VerdictPending, 4},
		{domain.StateRehearsing, domain.VerdictPending, 4},
		{domain.StateCancelled, domain.VerdictPending, 4},
		{domain.StateBudgetExhausted, domain.VerdictInconclusive, 4},
	}
	for _, tc := range cases {
		s := status(&campaign.Campaign{Project: "p", ID: "c", State: tc.state, Verdict: tc.verdict})
		if s.GateExitCode != tc.want || s.GateDecided || s.GatePassed {
			t.Fatalf("%s/%s: gate_exit_code %d decided=%v, want %d undecided", tc.state, tc.verdict, s.GateExitCode, s.GateDecided, tc.want)
		}
	}
	done := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, Summary: &campaign.Summary{}}
	done.Summary.Gate.ExitCode, done.Summary.Gate.Outcome, done.Summary.Gate.Passed, done.Summary.Gate.Mode = 0, "TESTED_PASS", true, "strict"
	if s := status(done); s.GateExitCode != 0 || !s.GateDecided || !s.GatePassed {
		t.Fatalf("decided gate: %+v", s)
	}
	// A summary stored before the gate ran (zero decision) fails closed.
	partial := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateCompleted, Verdict: domain.VerdictModelOnly, Summary: &campaign.Summary{}}
	if s := status(partial); s.GateExitCode != 4 || s.GateDecided {
		t.Fatalf("incomplete gate: %+v", s)
	}
	// An incomplete gate does not hide the state-derived code: a failed or denied run with a partial
	// summary keeps 5 / 2, never 4 or 0 (RL-FR-29, RL-T-25).
	for _, tc := range cases[:2] {
		c := &campaign.Campaign{Project: "p", ID: "c", State: tc.state, Verdict: tc.verdict, Summary: &campaign.Summary{}}
		if s := status(c); s.GateExitCode != tc.want || s.GateDecided || s.GateOutcome == "" {
			t.Fatalf("%s/%s with partial summary: %+v, want exit %d", tc.state, tc.verdict, s, tc.want)
		}
	}
}

// RL-FR-28, RL-FR-29, RL-T-25: a failed gate recorded in advisory mode (stored exit 0) is reported
// as not passed with the same strict exit code the CLI gate returns, never as exit 0.
func TestRunStatusAdvisoryGateNeverReportsPass(t *testing.T) {
	cases := []struct {
		outcome string
		want    int
	}{
		{"ADVISORY_OBSERVED_UNSAFE", 3},
		{"ADVISORY_MODEL_UNSAFE", 3},
		{"ADVISORY_RECOVERY_UNSAFE", 3},
		{"ADVISORY_INVALID_EVIDENCE", 2},
		{"ADVISORY_INFRA_ERROR", 5},
		{"ADVISORY_RECOVERY_UNKNOWN", 4},
		{"ADVISORY_INCONCLUSIVE", 4},
		{"ADVISORY_TESTED_PASS", 4}, // inconsistent record: never a pass
	}
	for _, tc := range cases {
		c := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateCompleted, Verdict: domain.VerdictObservedUnsafe, Summary: &campaign.Summary{}}
		c.Summary.Gate.Mode, c.Summary.Gate.Outcome, c.Summary.Gate.ExitCode, c.Summary.Gate.Passed = "advisory", tc.outcome, 0, false
		s := status(c)
		if s.GatePassed || s.GateExitCode != tc.want || !s.GateDecided || s.GateMode != "advisory" || s.GateOutcome != tc.outcome {
			t.Fatalf("%s: %+v, want exit %d not passed", tc.outcome, s, tc.want)
		}
	}
	// passed=true with a non-zero exit code is inconsistent and is not a pass either.
	odd := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, Summary: &campaign.Summary{}}
	odd.Summary.Gate.Mode, odd.Summary.Gate.Outcome, odd.Summary.Gate.ExitCode, odd.Summary.Gate.Passed = "strict", "TESTED_PASS", 4, true
	if s := status(odd); s.GatePassed || s.GateExitCode == 0 {
		t.Fatalf("inconsistent gate reported as pass: %+v", s)
	}
	pass := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, Summary: &campaign.Summary{}}
	pass.Summary.Gate.Mode, pass.Summary.Gate.Outcome, pass.Summary.Gate.ExitCode, pass.Summary.Gate.Passed = "advisory", "TESTED_PASS", 0, true
	if s := status(pass); !s.GatePassed || s.GateExitCode != 0 || !s.GateDecided {
		t.Fatalf("advisory pass: %+v", s)
	}
}

// RL-FR-22, RL-FR-26, RL-FR-29: a stored passing gate is a pass only for a COMPLETED campaign with
// verdict TESTED_PASS (policy.CampaignGate). Read during PACKAGING, or left on a FAILED, CANCELLED,
// requeued or downgraded campaign, it never reports gate_passed=true or exit 0, and the bundle export
// is never verified.
func TestRunStatusStoredPassNeedsCompletedTestedPass(t *testing.T) {
	cases := []struct {
		state   domain.CampaignState
		verdict domain.Verdict
		want    int
	}{
		{domain.StatePackaging, domain.VerdictTestedPass, 4},
		{domain.StatePackaging, domain.VerdictPending, 4},
		{domain.StateQueued, domain.VerdictPending, 4},
		{domain.StateCancelled, domain.VerdictTestedPass, 4},
		{domain.StateFailed, domain.VerdictInfraError, 5},
		{domain.StateCompleted, domain.VerdictInconclusive, 4},
		{domain.StateCompleted, domain.VerdictModelOnly, 4},
	}
	for _, tc := range cases {
		c := &campaign.Campaign{Project: "p", ID: "c", State: tc.state, Verdict: tc.verdict, Summary: &campaign.Summary{}}
		c.Summary.Gate = policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}
		s := status(c)
		if s.GatePassed || s.GateExitCode != tc.want {
			t.Fatalf("%s/%s with stored pass: %+v, want not passed exit %d", tc.state, tc.verdict, s, tc.want)
		}
		if campaignGatePassed(c) {
			t.Fatalf("%s/%s: export would be verified", tc.state, tc.verdict)
		}
	}
	ok := &campaign.Campaign{Project: "p", ID: "c", State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, Summary: &campaign.Summary{}}
	ok.Summary.Gate = policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}
	if s := status(ok); !s.GatePassed || s.GateExitCode != 0 || !campaignGatePassed(ok) {
		t.Fatalf("completed pass: %+v", s)
	}
	if campaignGatePassed(&campaign.Campaign{State: domain.StateCompleted, Verdict: domain.VerdictTestedPass}) {
		t.Fatal("campaign without a summary verified")
	}
}

// RL-FR-22, RL-FR-30: export_verified_plan reports verified=false for a TESTED_PASS bundle whose
// campaign is not COMPLETED with TESTED_PASS, even though a passing gate is stored.
func TestExportNotVerifiedBeforeCompletion(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewMemStore("")
	cas, _ := storage.NewFSCAS(t.TempDir())
	eng := &campaign.Engine{Store: st, CAS: cas, Worker: "w", WorkDir: t.TempDir()}
	a := &app.App{Auth: &auth.Service{Store: st}, Engine: eng, Store: st, RegistryRoots: []string{"../../examples"}}
	dev := &auth.Principal{Kind: "user", Subject: "dev"}
	if _, err := a.CreateProject(auth.WithPrincipal(ctx, dev), "demo-order", "demo", "../../examples/warehouse"); err != nil {
		t.Fatal(err)
	}
	bdig, err := storage.PutBytes(ctx, cas, []byte("bundle bytes"))
	if err != nil {
		t.Fatal(err)
	}
	br := campaign.BundleRecord{ID: "bdl_pkg", Campaign: "cmp_p", Candidate: "c1", Digest: bdig,
		Manifest: bundle.Manifest{Verdict: "TESTED_PASS"}}
	c := campaign.Campaign{Project: "demo-order", ID: "cmp_p", State: domain.StatePackaging, Verdict: domain.VerdictTestedPass, BundleID: br.ID,
		Summary: &campaign.Summary{}}
	c.Summary.Gate = policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}
	for _, r := range []struct {
		kind storage.Kind
		id   string
		doc  any
	}{{storage.KindBundle, br.ID, br}, {storage.KindCampaign, c.ID, c}} {
		rec, err := storage.NewRecord(r.kind, "demo-order", r.id, r.doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Put(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	ct, stt := mcp.NewInMemoryTransports()
	s := New(a, dev, "test")
	go func() { _ = s.Run(ctx, stt) }()
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	r, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "export_verified_plan", Arguments: map[string]any{"project_id": "demo-order", "run_id": c.ID}})
	if err != nil || r.IsError {
		t.Fatalf("%v %s", err, toolText(r))
	}
	sc := r.StructuredContent.(map[string]any)
	if sc["verified"] != false {
		t.Fatalf("packaging run exported as verified: %v", sc)
	}
	r, err = sess.CallTool(ctx, &mcp.CallToolParams{Name: "get_run_status", Arguments: map[string]any{"project_id": "demo-order", "run_id": c.ID}})
	if err != nil || r.IsError {
		t.Fatalf("%v %+v", err, r)
	}
	sc = r.StructuredContent.(map[string]any)
	if sc["gate_passed"] != false || sc["gate_exit_code"] == float64(0) {
		t.Fatalf("packaging run status reported pass: %v", sc)
	}
}

// RL-FR-26, RL-FR-27, RL-FR-30: export_verified_plan says explicitly that a run's bundle is revoked
// (with the reason), never reports it verified, and offers no download path for it.
func TestExportRevokedBundle(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewMemStore("")
	cas, _ := storage.NewFSCAS(t.TempDir())
	eng := &campaign.Engine{Store: st, CAS: cas, Worker: "w", WorkDir: t.TempDir()}
	a := &app.App{Auth: &auth.Service{Store: st}, Engine: eng, Store: st, RegistryRoots: []string{"../../examples"}}
	dev := &auth.Principal{Kind: "user", Subject: "dev"}
	if _, err := a.CreateProject(auth.WithPrincipal(ctx, dev), "demo-order", "demo", "../../examples/warehouse"); err != nil {
		t.Fatal(err)
	}
	const reason = "campaign verdict changed to INCONCLUSIVE"
	br := campaign.BundleRecord{ID: "bdl_revoked", Campaign: "cmp_x", Candidate: "c1", Digest: "sha256:" + strings.Repeat("0", 64),
		Manifest: bundle.Manifest{Verdict: "TESTED_PASS"}, Revoked: reason}
	c := campaign.Campaign{Project: "demo-order", ID: "cmp_x", State: domain.StateCompleted, Verdict: domain.VerdictInconclusive, BundleID: br.ID}
	for _, r := range []struct {
		kind storage.Kind
		id   string
		doc  any
	}{{storage.KindBundle, br.ID, br}, {storage.KindCampaign, c.ID, c}} {
		rec, err := storage.NewRecord(r.kind, "demo-order", r.id, r.doc)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Put(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
	ct, stt := mcp.NewInMemoryTransports()
	s := New(a, dev, "test")
	go func() { _ = s.Run(ctx, stt) }()
	sess, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close()
	r, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "export_verified_plan", Arguments: map[string]any{"project_id": "demo-order", "run_id": c.ID}})
	if err != nil || r.IsError {
		t.Fatalf("%v %+v", err, r)
	}
	sc := r.StructuredContent.(map[string]any)
	if sc["revoked"] != reason || sc["verified"] != false || sc["bundle_id"] != br.ID || sc["download_api"] != "" ||
		!strings.Contains(sc["note"].(string), "revoked") || !strings.Contains(sc["note"].(string), reason) {
		t.Fatalf("revoked bundle not surfaced: %v", sc)
	}
}

// toolText returns the text content of a tool result, for failure messages.
func toolText(r *mcp.CallToolResult) string {
	if r == nil {
		return "<nil result>"
	}
	var b strings.Builder
	for _, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}
