package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/examples"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/boot"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

func run(t *testing.T, data string, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	root := NewRoot(&out)
	root.SetArgs(append([]string{"--data-dir", data, "--no-lab"}, args...))
	err := root.ExecuteContext(context.Background())
	code := 0
	if err != nil {
		code = CodeFor(err)
	}
	return code, out.String()
}

// RL-FR-29, RL-T-25, RL-T-26: documented exit codes; MODEL_ONLY never passes the strict gate.
func TestCLIModelOnlyFlow(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built")
	}
	data, dir := t.TempDir(), filepath.Join(t.TempDir(), "wh")
	if code, out := run(t, data, "init", dir); code != 0 {
		t.Fatalf("init %d %s", code, out)
	}
	if code, _ := run(t, data, "init", dir); code != ExitPolicy {
		t.Fatal("init over an existing registry must fail with 2")
	}
	code, out := run(t, data, "-o", "json", "release", "inspect", "--dir", dir, "--spec", "release.yaml")
	if code != ExitPolicy || !strings.Contains(out, "approvables") || !strings.Contains(out, "rolloutlab release pin") {
		t.Fatalf("inspect %d %s", code, out)
	}
	// Without --approve the campaign blocks on approvals: exit 2.
	code, out = run(t, data, "plan", "--dir", dir, "--spec", "release.yaml")
	if code != ExitPolicy || !strings.Contains(out, "WAITING_APPROVAL") {
		t.Fatalf("plan without approval: %d %s", code, out)
	}
	code, out = run(t, data, "-o", "json", "plan", "--dir", dir, "--spec", "release.yaml", "--approve")
	if code != ExitInconclusive {
		t.Fatalf("model-only plan must exit 4, got %d: %s", code, out)
	}
	var res struct {
		CampaignID string `json:"campaignId"`
		Verdict    string `json:"verdict"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil || res.Verdict != "MODEL_ONLY" {
		t.Fatalf("result: %v %s", err, out)
	}
	if code, out = run(t, data, "gate", res.CampaignID); code != ExitInconclusive || !strings.Contains(out, "BLOCK") {
		t.Fatalf("gate %d %s", code, out)
	}
	if code, out = run(t, data, "gate", "--policy", "advisory", res.CampaignID); code != 0 || strings.Contains(out, "PASS") {
		t.Fatalf("advisory gate must not block and must not say PASS: %d %s", code, out)
	}
	if code, out = run(t, data, "matrix", res.CampaignID); code != 0 || !strings.Contains(out, "pr-author") {
		t.Fatalf("matrix %d %s", code, out)
	}
	// RL-FR-29: on-demand recovery trials start from a candidate of the finished campaign. The
	// scaffold's images are not pinned, so the lab trial waits for input (exit 2); an unknown
	// candidate or an out-of-range checkpoint is refused.
	var full struct {
		Candidates []struct {
			ID string `json:"id"`
		} `json:"candidates"`
	}
	_ = json.Unmarshal([]byte(out0(t, data, res.CampaignID)), &full)
	if len(full.Candidates) == 0 {
		t.Fatal("no candidates in the model result")
	}
	if code, out = run(t, data, "recovery-trials", res.CampaignID, full.Candidates[0].ID, "--checkpoint", "1"); code != ExitPolicy || !strings.Contains(out, "WAITING_INPUT") {
		t.Fatalf("recovery-trials %d %s", code, out)
	}
	if code, out = run(t, data, "recovery-trials", res.CampaignID, "cand-missing"); code != ExitPolicy {
		t.Fatalf("recovery-trials unknown candidate %d %s", code, out)
	}
	if code, out = run(t, data, "recovery-trials", res.CampaignID, full.Candidates[0].ID, "--checkpoint", "999"); code != ExitPolicy {
		t.Fatalf("recovery-trials bad checkpoint %d %s", code, out)
	}
	if code, _ = run(t, data, "recover-check", res.CampaignID, "--checkpoint", "2"); code != ExitInconclusive {
		t.Fatalf("untested checkpoint must be UNKNOWN (4), got %d", code)
	}
	zip := filepath.Join(t.TempDir(), "b.zip")
	if code, out = run(t, data, "export", res.CampaignID, "-f", zip); code != 0 {
		t.Fatalf("export %d %s", code, out)
	}
	if code, out = run(t, data, "inspect", zip); code != 0 {
		t.Fatalf("inspect %d %s", code, out)
	}
	if code, _ = run(t, data, "gate", "--bundle", zip); code != ExitPolicy {
		t.Fatalf("bundle gate without a scope must fail closed with 2, got %d", code)
	}
	if code, _ = run(t, data, "gate", "--bundle", zip, "--expect-spec-digest", "sha256:"+strings.Repeat("0", 64)); code != ExitPolicy {
		t.Fatalf("scope mismatch must be 2, got %d", code)
	}
	// A bundle signed by an unknown key is not trusted (fresh data dir = different signer).
	if code, _ = run(t, t.TempDir(), "inspect", zip); code != ExitPolicy {
		t.Fatal("untrusted bundle accepted")
	}
	b, _ := os.ReadFile(zip)
	b[len(b)/2] ^= 0xff
	_ = os.WriteFile(zip, b, 0o644)
	if code, _ = run(t, data, "gate", "--bundle", zip); code != ExitPolicy {
		t.Fatalf("tampered bundle gate %d", code)
	}
	if code, out = run(t, data, "report", res.CampaignID); code != 0 || !strings.Contains(out, "Release spec digest") {
		t.Fatalf("report %d %s", code, out)
	}
	if code, _ = run(t, data, "status", "cmp_missing"); code != ExitPolicy {
		t.Fatalf("unknown campaign %d", code)
	}
	// RL-FR-34: hold, then delete artifacts; the matrix (result) is gone afterwards.
	if code, out = run(t, data, "artifacts", "hold", res.CampaignID, "--reason", "audit"); code != 0 || !strings.Contains(out, "legal hold since") {
		t.Fatalf("artifacts hold %d %s", code, out)
	}
	if code, out = run(t, data, "artifacts", "delete", res.CampaignID, "--reason", "cleanup"); code != ExitPolicy {
		t.Fatalf("artifacts delete under hold %d %s", code, out)
	}
	if code, out = run(t, data, "artifacts", "release", res.CampaignID, "--reason", "closed"); code != 0 {
		t.Fatalf("artifacts release %d %s", code, out)
	}
	if code, out = run(t, data, "artifacts", "delete", res.CampaignID, "--reason", "cleanup"); code != 0 || !strings.Contains(out, "artifacts deleted") {
		t.Fatalf("artifacts delete %d %s", code, out)
	}
	if code, _ = run(t, data, "matrix", res.CampaignID); code == 0 {
		t.Fatal("matrix after artifact deletion must fail")
	}
}

// RL-FR-28, RL-FR-22, RL-T-25: the CLI gate is never weaker than the gate the engine computed with
// the campaign's own policy, and no CLI input turns UNSAFE or UNKNOWN recovery into a pass.
func TestDecideGateNeverWeakerThanStoredPolicy(t *testing.T) {
	pass := &policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}
	rb := []domain.RecoveryVerdict{domain.RecoveryRollbackTested}
	cases := []struct {
		name    string
		mode    string
		ev      gateEvidence
		code    int
		outcome string
		passed  bool
	}{
		{"stored pass with tested rollback", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb, Stored: pass}, 0, "TESTED_PASS", true},
		{"project policy requires restore", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{Mode: "strict", ExitCode: 4, Outcome: "RESTORE_NOT_TESTED"}}, 4, "RESTORE_NOT_TESTED", false},
		{"stored advisory is not a strict pass", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{Mode: "advisory", ExitCode: 0, Outcome: "ADVISORY_RECOVERY_UNSAFE"}}, 3, "RECOVERY_UNSAFE", false},
		{"stored gate missing outcome", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{}}, 4, "NO_GATE_DECISION", false},
		{"stored pass flag without exit/outcome consistency", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{Passed: false, Mode: "strict", Outcome: "TESTED_PASS"}}, 4, "NO_GATE_DECISION", false},
		{"unsafe recovery never passes even if stored passed", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Recovery: []domain.RecoveryVerdict{domain.RecoveryUnsafe}, Stored: pass}, 3, "RECOVERY_UNSAFE", false},
		{"unknown recovery never passes even if stored passed", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Recovery: []domain.RecoveryVerdict{domain.RecoveryRollbackTested, domain.RecoveryUnknown}, Stored: pass}, 4, "RECOVERY_UNKNOWN", false},
		{"verdict is not a tested pass", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictModelOnly, Stored: pass}, 4, "MODEL_ONLY", false},
		// RL-FR-28: evidence without a recorded gate fails closed; it never falls back to looser builtin rules.
		{"no stored gate fails closed", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb}, 4, "NO_GATE_DECISION", false},
		// RL-FR-28: a project whose policy gate is advisory records Passed=true only when every check
		// passed, so that stored decision is a real pass for the strict CLI gate.
		{"stored advisory-mode pass is a pass", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{Passed: true, ExitCode: 0, Mode: "advisory", Outcome: "TESTED_PASS"}}, 0, "TESTED_PASS", true},
		{"stored pass with unknown mode is not a pass", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{Passed: true, ExitCode: 0, Mode: "lenient", Outcome: "TESTED_PASS"}}, 4, "NO_GATE_DECISION", false},
		{"scope problem", "strict", gateEvidence{SignatureValid: true, ScopeProblem: "no scope", Verdict: domain.VerdictTestedPass, Recovery: rb, Stored: pass}, 2, "INVALID_EVIDENCE", false},
		{"bad signature", "strict", gateEvidence{Verdict: domain.VerdictTestedPass, Recovery: rb, Stored: pass}, 2, "INVALID_EVIDENCE", false},
		{"advisory never blocks and never passes", "advisory", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb,
			Stored: &policy.GateDecision{Mode: "strict", ExitCode: 4, Outcome: "RESTORE_NOT_TESTED"}}, 0, "ADVISORY_RESTORE_NOT_TESTED", false},
		// RL-FR-22, RL-FR-28, §8.4: the stored gate may come from an author-supplied registry policy
		// (e.g. recovery.requireRollbackTested:false). The CLI floor keeps the builtin rollback
		// requirement; only a recorded, digest-bound forward-only approval under a policy that sets
		// allowForwardOnly (ForwardOnlyOK, never a flag) waives it.
		{"weak registry policy: forward-tested only is not a pass", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Recovery: []domain.RecoveryVerdict{domain.RecoveryForwardTested}, Stored: pass}, 4, "RECOVERY_NOT_TESTED", false},
		{"weak registry policy: no recovery verdict is not a pass", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Stored: pass}, 4, "RECOVERY_NOT_TESTED", false},
		{"weak registry policy under advisory CLI gate never reports pass", "advisory", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Stored: pass}, 0, "ADVISORY_RECOVERY_NOT_TESTED", false},
		{"recorded forward-only approval waives rollback", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Recovery: []domain.RecoveryVerdict{domain.RecoveryForwardTested}, ForwardOnlyOK: true, Stored: pass}, 0, "TESTED_PASS", true},
		{"recorded forward-only approval never waives unknown recovery", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			Recovery: []domain.RecoveryVerdict{domain.RecoveryUnknown}, ForwardOnlyOK: true, Stored: pass}, 4, "RECOVERY_UNKNOWN", false},
		{"recorded forward-only approval never overrides a stored block", "strict", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass,
			ForwardOnlyOK: true, Stored: &policy.GateDecision{Mode: "strict", ExitCode: 4, Outcome: "RECOVERY_NOT_TESTED"}}, 4, "RECOVERY_NOT_TESTED", false},
		{"unknown mode is a policy error", "lenient", gateEvidence{SignatureValid: true, Verdict: domain.VerdictTestedPass, Recovery: rb, Stored: pass}, 2, "INVALID_POLICY", false},
	}
	for _, c := range cases {
		d := decideGate(c.mode, c.ev)
		if d.ExitCode != c.code || d.Outcome != c.outcome || d.Passed != c.passed {
			t.Errorf("%s: got exit %d outcome %s passed %v, want %d %s %v", c.name, d.ExitCode, d.Outcome, d.Passed, c.code, c.outcome, c.passed)
		}
	}
}

// RL-FR-28, RL-FR-22: a bare CLI flag can never approve forward-only risk; the removed flag fails loudly.
func TestGateForwardOnlyFlagRejected(t *testing.T) {
	// Without the flag this campaign is NOT_FOUND (also exit 2), so the test asserts the specific
	// "removed" error to prove the flag itself is rejected before any evidence is read.
	var out bytes.Buffer
	root := NewRoot(&out)
	root.SetArgs([]string{"--data-dir", t.TempDir(), "--no-lab", "gate", "cmp_x", "--forward-only-approved"})
	err := root.ExecuteContext(context.Background())
	if err == nil || CodeFor(err) != ExitPolicy || !strings.Contains(err.Error(), "--forward-only-approved was removed") {
		t.Fatalf("--forward-only-approved must exit 2 with the 'removed' error, got %v %s", err, out.String())
	}
}

// RL-FR-27, RL-FR-28: in bundle mode the gate binds the release spec digest and project, and it
// honours the gate recorded in the signed result.json (computed with the campaign policy).
func TestGateBundleBindsScopeAndStoredPolicy(t *testing.T) {
	data := t.TempDir()
	signer, err := bundle.LoadOrCreateSigner(filepath.Join(data, "signing.key"))
	if err != nil {
		t.Fatal(err)
	}
	spec := "sha256:" + strings.Repeat("a", 64)
	mk := func(recovery string, gate policy.GateDecision) string {
		res, _ := json.Marshal(map[string]any{"verdict": "TESTED_PASS", "gate": gate})
		m := bundle.Manifest{Project: "wh", CampaignID: "cmp_1", CandidateID: "c1", ReleaseSpecDigest: spec,
			IRDigest: "sha256:" + strings.Repeat("b", 64), Verdict: "TESTED_PASS",
			Recovery: []bundle.RecoveryRef{{Checkpoint: 1, Action: "rollback", Verdict: recovery}}, Engine: map[string]string{"planner": "t"}}
		zb, _, err := bundle.Build(m, map[string][]byte{"result.json": res}, signer)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "b.zip")
		if err := os.WriteFile(p, zb, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	pass := policy.GateDecision{Passed: true, Mode: "strict", Outcome: "TESTED_PASS"}
	good := mk("ROLLBACK_TESTED", pass)
	if code, out := run(t, data, "gate", "--bundle", good, "--expect-spec-digest", spec); code != 0 {
		t.Fatalf("scoped passing bundle: %d %s", code, out)
	}
	if code, _ := run(t, data, "gate", "--bundle", good); code != ExitPolicy {
		t.Fatalf("bundle gate without --expect-spec-digest must fail closed with 2, got %d", code)
	}
	if code, _ := run(t, data, "--project", "other", "gate", "--bundle", good, "--expect-spec-digest", spec); code != ExitPolicy {
		t.Fatalf("project mismatch must be 2, got %d", code)
	}
	if code, _ := run(t, data, "--project", "wh", "gate", "--bundle", good, "--expect-spec-digest", spec); code != 0 {
		t.Fatalf("matching project must pass, got %d", code)
	}
	// A forward-only stored pass never turns a failed recovery experiment into a pass.
	if code, _ := run(t, data, "gate", "--bundle", mk("UNSAFE", pass), "--expect-spec-digest", spec); code != ExitUnsafe {
		t.Fatalf("UNSAFE recovery must exit 3, got %d", code)
	}
	// RL-FR-28: a trusted bundle without its recorded gate (no result.json) fails closed with 4;
	// it is never judged by the looser builtin rules.
	{
		m := bundle.Manifest{Project: "wh", CampaignID: "cmp_1", CandidateID: "c1", ReleaseSpecDigest: spec,
			IRDigest: "sha256:" + strings.Repeat("b", 64), Verdict: "TESTED_PASS",
			Recovery: []bundle.RecoveryRef{{Checkpoint: 1, Action: "rollback", Verdict: "ROLLBACK_TESTED"}}, Engine: map[string]string{"planner": "t"}}
		zb, _, err := bundle.Build(m, map[string][]byte{"report.md": []byte("x")}, signer)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join(t.TempDir(), "nores.zip")
		if err := os.WriteFile(p, zb, 0o600); err != nil {
			t.Fatal(err)
		}
		if code, out := run(t, data, "gate", "--bundle", p, "--expect-spec-digest", spec); code != ExitInconclusive {
			t.Fatalf("bundle without result.json must exit 4, got %d %s", code, out)
		}
	}
	// RL-FR-22, §8.4: a stored pass recorded under a registry policy with requireRollbackTested:false
	// does not let a forward-tested-only bundle pass; a bundle carries no recorded forward-only approval.
	if code, out := run(t, data, "gate", "--bundle", mk("FORWARD_TESTED", pass), "--expect-spec-digest", spec); code != ExitInconclusive || !strings.Contains(out, "RECOVERY_NOT_TESTED") {
		t.Fatalf("forward-tested-only bundle must exit 4 RECOVERY_NOT_TESTED, got %d %s", code, out)
	}
	strictRestore := policy.GateDecision{Mode: "strict", ExitCode: 4, Outcome: "RESTORE_NOT_TESTED"}
	if code, _ := run(t, data, "gate", "--bundle", mk("ROLLBACK_TESTED", strictRestore), "--expect-spec-digest", spec); code != ExitInconclusive {
		t.Fatalf("stored RESTORE_NOT_TESTED must exit 4, got %d", code)
	}
}

// RL-FR-28: `token create --server` creates the CI token in the server's store, not the local data dir.
func TestTokenCreateRemote(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth = r.Method+" "+r.URL.Path, r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"token":"rlt_secret","principal":{"id":"sp"}}`))
	}))
	defer srv.Close()
	code, out := run(t, t.TempDir(), "--server", srv.URL, "--token", "admin", "--project", "wh", "token", "create", "--name", "ci")
	if code != 0 || !strings.Contains(out, "rlt_secret") {
		t.Fatalf("remote token create %d %s", code, out)
	}
	if gotPath != "POST /v1/projects/wh/tokens" || !strings.Contains(gotAuth, "admin") || gotBody["name"] != "ci" {
		t.Fatalf("unexpected request %s %q %v", gotPath, gotAuth, gotBody)
	}
}

// RL-NFR-20, RL-FR-11: `doctor --require-lab` fails when no lab runtime is reachable, so an
// install whose worker cannot reach Docker does not silently degrade to model-only.
func TestDoctorRequireLab(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built")
	}
	data := t.TempDir()
	if code, out := run(t, data, "doctor"); code != 0 {
		t.Fatalf("doctor without lab must only warn: %d %s", code, out)
	}
	if code, out := run(t, data, "doctor", "--require-lab"); code != ExitInfra {
		t.Fatalf("doctor --require-lab without a lab must exit 5, got %d %s", code, out)
	}
}

// RL-FR-01, RL-FR-28: service tokens can be listed (without secrets) and revoked from the CLI;
// revoke is idempotent.
func TestTokenListAndRevokeLocal(t *testing.T) {
	data := t.TempDir()
	{
		p, err := boot.Open(context.Background(), boot.Config{DataDir: data, NoLab: true})
		if p == nil {
			t.Fatal(err)
		}
		if err := p.EnsureLocalProject(context.Background(), "wh", t.TempDir()); err != nil {
			t.Fatal(err)
		}
		p.Close()
	}
	code, out := run(t, data, "-o", "json", "--project", "wh", "token", "create", "--name", "ci")
	if code != 0 {
		t.Fatalf("token create %d %s", code, out)
	}
	var created struct {
		Token     string `json:"token"`
		Principal struct {
			ID string `json:"id"`
		} `json:"principal"`
	}
	if err := json.Unmarshal([]byte(out), &created); err != nil || created.Token == "" || created.Principal.ID == "" {
		t.Fatalf("create output: %v %s", err, out)
	}
	list := func() []map[string]any {
		t.Helper()
		code, out := run(t, data, "-o", "json", "--project", "wh", "token", "list")
		if code != 0 {
			t.Fatalf("token list %d %s", code, out)
		}
		if strings.Contains(out, created.Token) {
			t.Fatalf("token list must never print the secret: %s", out)
		}
		var items []map[string]any
		if err := json.Unmarshal([]byte(out), &items); err != nil {
			t.Fatalf("list output: %v %s", err, out)
		}
		return items
	}
	items := list()
	if len(items) != 1 || items[0]["id"] != created.Principal.ID || items[0]["revoked"] != false {
		t.Fatalf("list before revoke: %v", items)
	}
	if code, out := run(t, data, "--project", "wh", "token", "list"); code != 0 || !strings.Contains(out, created.Principal.ID) || strings.Contains(out, created.Token) {
		t.Fatalf("text list %d %s", code, out)
	}
	for i := 0; i < 2; i++ { // the second revoke must also succeed (idempotent)
		if code, out := run(t, data, "--project", "wh", "token", "revoke", created.Principal.ID); code != 0 {
			t.Fatalf("revoke #%d: %d %s", i+1, code, out)
		}
	}
	items = list()
	if len(items) != 1 || items[0]["revoked"] != true {
		t.Fatalf("list after revoke: %v", items)
	}
	if code, _ := run(t, data, "--project", "wh", "token", "revoke"); code != ExitPolicy {
		t.Fatalf("revoke without a principal id must exit 2, got %d", code)
	}
	if code, _ := run(t, data, "--project", "wh", "token", "revoke", "sp_missing"); code != ExitPolicy {
		t.Fatalf("revoking an unknown principal must exit 2, got %d", code)
	}
}

// RL-FR-28: unknown token subcommands are a usage error (exit 2).
func TestTokenUnknownSubcommand(t *testing.T) {
	code, out := run(t, t.TempDir(), "--project", "wh", "token", "frobnicate")
	if code != ExitPolicy {
		t.Fatalf("unknown subcommand must exit 2, got %d %s", code, out)
	}
}

// RL-FR-01, RL-FR-28: in remote mode list and revoke go through the server's API.
func TestTokenListAndRevokeRemote(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "DELETE" {
			w.WriteHeader(204)
			return
		}
		_, _ = w.Write([]byte(`{"items":[{"id":"sp_1","kind":"service","name":"ci","scopes":["read"],"revoked":false}],"nextCursor":""}`))
	}))
	defer srv.Close()
	code, out := run(t, t.TempDir(), "--server", srv.URL, "--token", "admin", "--project", "wh", "token", "list")
	if code != 0 || !strings.Contains(out, "sp_1") {
		t.Fatalf("remote list %d %s", code, out)
	}
	if code, out = run(t, t.TempDir(), "--server", srv.URL, "--token", "admin", "--project", "wh", "token", "revoke", "sp_1"); code != 0 {
		t.Fatalf("remote revoke %d %s", code, out)
	}
	if len(calls) != 2 || calls[0] != "GET /v1/projects/wh/tokens" || calls[1] != "DELETE /v1/projects/wh/tokens/sp_1" {
		t.Fatalf("unexpected calls %v", calls)
	}
}

// RL-NFR-20, RL-T-30: doctor reports which metadata store the plane uses, so the compose smoke
// can assert that team mode really runs on PostgreSQL.
func TestDoctorReportsMetadataStore(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	_, out := run(t, t.TempDir(), "-o", "json", "doctor")
	var res struct {
		Checks []struct {
			Name   string `json:"name"`
			OK     bool   `json:"ok"`
			Detail string `json:"detail"`
		} `json:"checks"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("doctor json: %v %s", err, out)
	}
	for _, c := range res.Checks {
		if c.Name == "metadata-store" {
			if !c.OK || !strings.HasPrefix(c.Detail, "file") {
				t.Fatalf("metadata-store check: %+v", c)
			}
			return
		}
	}
	t.Fatalf("doctor has no metadata-store check: %s", out)
}

// RL-NFR-10, RL-FR-34: a local campaign (personal mode, no separate worker) runs the lab reaper
// next to its in-process engine, and after a cancel or timeout runs one bounded reap pass.
func TestLocalCampaignRunsReaper(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built")
	}
	var started, reaped int
	oldStart, oldReap := startLocalReaper, reapLocalOnce
	startLocalReaper = func(ctx context.Context, _ *boot.Plane) { started++ }
	reapLocalOnce = func(ctx context.Context, _ *boot.Plane) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("the final reap pass must be bounded")
		}
		reaped++
		return nil
	}
	defer func() { startLocalReaper, reapLocalOnce = oldStart, oldReap }()
	data, dir := t.TempDir(), filepath.Join(t.TempDir(), "wh")
	if code, out := run(t, data, "init", dir); code != 0 {
		t.Fatalf("init %d %s", code, out)
	}
	if code, out := run(t, data, "plan", "--dir", dir, "--spec", "release.yaml", "--approve"); code != ExitInconclusive {
		t.Fatalf("model-only plan must exit 4, got %d %s", code, out)
	}
	if started != 1 || reaped != 0 {
		t.Fatalf("completed local campaign: reaper started %d times, final reap %d times", started, reaped)
	}
	// The cancel path (Ctrl-C or --timeout) runs one bounded reap pass and exits 130 with an
	// accurate message. It is exercised directly: a cancelled RunToCompletion is not reliable to
	// provoke from a unit test.
	p, err := boot.Open(context.Background(), boot.Config{DataDir: data, NoLab: true})
	if p == nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx, cancel := context.WithCancel(auth.WithPrincipal(context.Background(), boot.LocalPrincipal()))
	cancel()
	err = cancelLocal(ctx, p, "wh", "cmp_missing")
	if CodeFor(err) != ExitCancelled || strings.Contains(err.Error(), "worker") {
		t.Fatalf("cancelLocal: %v", err)
	}
	if reaped != 1 {
		t.Fatalf("cancelled local campaign: final reap ran %d times", reaped)
	}
	reapLocalOnce = func(context.Context, *boot.Plane) error { return context.DeadlineExceeded }
	if err = cancelLocal(ctx, p, "wh", ""); CodeFor(err) != ExitCancelled || !strings.Contains(err.Error(), "failed") {
		t.Fatalf("a failed reap pass must be reported: %v", err)
	}
}

// copyExample copies an example registry into a fresh directory.
func copyExample(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "reg")
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		out := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(out, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(out, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// RL-FR-22, RL-FR-28, §8.4: the local-mode CLI gate reads the forward-only exception from the local
// store (policy allowForwardOnly AND a recorded approval bound to the release spec digest), never from
// the stored gate or the policy flag alone. A registry policy with requireRollbackTested:false and a
// stored pass with only FORWARD_TESTED recovery blocks (exit 4) until the approval is recorded.
func TestGateLocalForwardOnlyNeedsRecordedApproval(t *testing.T) {
	dir := copyExample(t, "../../examples/warehouse")
	pol := filepath.Join(dir, "policies", "test-only-v1.yaml")
	b, err := os.ReadFile(pol)
	if err != nil {
		t.Fatal(err)
	}
	weak := strings.Replace(string(b), "recovery: {requireRollbackTested: true, allowForwardOnly: false}",
		"recovery: {requireRollbackTested: false, allowForwardOnly: true}", 1)
	if weak == string(b) {
		t.Fatal("fixture policy line not found")
	}
	if err := os.WriteFile(pol, []byte(weak), 0o644); err != nil {
		t.Fatal(err)
	}
	data := t.TempDir()
	const proj, cid = "demo-order", "cmp_fwd"
	withPlane := func(fn func(ctx context.Context, p *boot.Plane)) {
		t.Helper()
		p, err := boot.Open(context.Background(), boot.Config{DataDir: data, NoLab: true, PlannerPath: "/nonexistent"})
		if p == nil {
			t.Fatal(err)
		}
		defer p.Close()
		fn(auth.WithPrincipal(context.Background(), boot.LocalPrincipal()), p)
	}
	var specDigest, policyDigest string
	withPlane(func(ctx context.Context, p *boot.Plane) {
		if err := p.EnsureLocalProject(ctx, proj, dir); err != nil {
			t.Fatal(err)
		}
		rel, err := p.App.CreateRelease(ctx, proj, "release.yaml")
		if err != nil {
			t.Fatal(err)
		}
		specDigest, policyDigest = rel.Resolved.SpecDigest, rel.Resolved.Inputs.Policy
		sel := "c1"
		res := campaign.Result{ResultVersion: campaign.ResultVersion, CampaignID: cid, Project: proj, Release: rel.ID,
			State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, SelectedCandidate: &sel,
			Candidates: []campaign.CandidateResult{{ID: sel, Recovery: []rehearsal.Recovery{{AfterSteps: 1, Verdict: domain.RecoveryForwardTested}}}},
			Gate:       policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"},
			Digests:    map[string]string{"releaseSpec": specDigest}}
		rb, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		d, err := storage.PutBytes(ctx, p.Engine.CAS, rb)
		if err != nil {
			t.Fatal(err)
		}
		c := campaign.Campaign{ID: cid, Project: proj, Release: rel.ID, State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, ResultDigest: d}
		rec, err := storage.NewRecord(storage.KindCampaign, proj, cid, c)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Store.Put(ctx, rec); err != nil {
			t.Fatal(err)
		}
	})
	if code, out := run(t, data, "gate", cid); code != ExitInconclusive || !strings.Contains(out, "RECOVERY_NOT_TESTED") {
		t.Fatalf("forward-only without a recorded approval: %d %s", code, out)
	}
	withPlane(func(ctx context.Context, p *boot.Plane) {
		if err := p.Engine.Approve(ctx, proj, campaign.ForwardOnlyResource, specDigest, "owner", "accepted forward-only risk"); err != nil {
			t.Fatal(err)
		}
	})
	// RL-FR-26: the relaxed registry policy itself is not approved yet, so allowForwardOnly does
	// not apply (builtin floor) and the forward-only approval alone does not pass.
	if code, out := run(t, data, "gate", cid); code != ExitInconclusive || !strings.Contains(out, "RECOVERY_NOT_TESTED") {
		t.Fatalf("forward-only under an unapproved relaxed policy: %d %s", code, out)
	}
	withPlane(func(ctx context.Context, p *boot.Plane) {
		if err := p.Engine.Approve(ctx, proj, campaign.PolicyResource("test-only-v1"), policyDigest, "owner", "relaxed policy reviewed"); err != nil {
			t.Fatal(err)
		}
	})
	if code, out := run(t, data, "gate", cid); code != 0 || !strings.Contains(out, "PASS") {
		t.Fatalf("forward-only with a recorded approval under an approved allowForwardOnly policy: %d %s", code, out)
	}
}

// RL-FR-01: user (global) tokens such as the bootstrap admin token are listed and revoked with
// token list|revoke --user; the local OS user on the data dir is the installation admin.
func TestTokenUserRevokeLocal(t *testing.T) {
	data := t.TempDir()
	var tok string
	{
		p, err := boot.Open(context.Background(), boot.Config{DataDir: data, NoLab: true})
		if p == nil {
			t.Fatal(err)
		}
		tok, _, err = p.BootstrapToken(context.Background(), "admin")
		if err != nil {
			t.Fatal(err)
		}
		p.Close()
	}
	code, out := run(t, data, "-o", "json", "token", "list", "--user")
	if code != 0 || strings.Contains(out, tok) {
		t.Fatalf("token list --user %d %s", code, out)
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(out), &items); err != nil || len(items) != 1 || items[0]["bootstrap"] != true {
		t.Fatalf("user tokens: %v %s", err, out)
	}
	id := items[0]["id"].(string)
	if code, out := run(t, data, "token", "revoke", "--user", id); code != 0 || !strings.Contains(out, "user token "+id+" revoked") {
		t.Fatalf("revoke --user %d %s", code, out)
	}
	code, out = run(t, data, "-o", "json", "token", "list", "--user")
	if code != 0 || !strings.Contains(out, `"revoked": true`) {
		t.Fatalf("list after revoke %d %s", code, out)
	}
	if code, _ := run(t, data, "token", "revoke", "--user"); code != ExitPolicy {
		t.Fatalf("revoke --user without an id must exit 2, got %d", code)
	}
	if code, _ := run(t, data, "token", "revoke", "--user", "prn_missing"); code != ExitPolicy {
		t.Fatalf("revoking an unknown user token must exit 2, got %d", code)
	}
}

// out0 returns the JSON result of a campaign (matrix -o json).
func out0(t *testing.T, data, id string) string {
	t.Helper()
	_, out := run(t, data, "-o", "json", "matrix", id)
	return out
}

// RL-FR-12, RL-FR-29: init offers every embedded reference project (--example), restores nested Go
// modules and lockfiles, prints the build commands of the images the registry declares, and
// refuses an unknown example or an existing registry with exit 2.
func TestInitExamples(t *testing.T) {
	data := t.TempDir()
	for _, name := range examples.Names() {
		dir := filepath.Join(t.TempDir(), name)
		code, out := run(t, data, "-o", "json", "init", "--example", name, dir)
		if code != 0 {
			t.Fatalf("init %s: %d %s", name, code, out)
		}
		if !strings.Contains(out, `"example": "`+name+`"`) && !strings.Contains(out, `"example":"`+name+`"`) {
			t.Fatalf("init %s output: %s", name, out)
		}
		if _, err := releases.LoadDir(dir); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		switch name {
		case "warehouse-go", "warehouse-go-kafka":
			for _, f := range []string{"app/v1/go.mod", "app/v2/go.sum", "worker/v1/go.mod", "worker/v2/go.sum"} {
				if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
					t.Fatalf("%s: %v", name, err)
				}
			}
			if !strings.Contains(out, "docker build -t rolloutlab-example/"+name+"-worker:v1") && !strings.Contains(out, "warehouse-go-kafka-worker:v1") {
				t.Fatalf("%s: worker build hint missing: %s", name, out)
			}
		case "warehouse-nestjs-worker":
			if _, err := os.Stat(filepath.Join(dir, "worker/v2/package-lock.json")); err != nil {
				t.Fatal(err)
			}
		case "grpc-orders":
			if _, err := os.Stat(filepath.Join(dir, "grpc/app/go.mod")); err != nil || !strings.Contains(out, "--build-arg VERSION=v2") {
				t.Fatalf("grpc-orders: %v %s", err, out)
			}
		}
		if code, _ := run(t, data, "init", "--example", name, dir); code != ExitPolicy {
			t.Fatalf("%s: init over an existing registry must exit 2", name)
		}
	}
	if code, out := run(t, data, "init", "--example", "nope", filepath.Join(t.TempDir(), "x")); code != ExitPolicy {
		t.Fatalf("unknown example: %d %s", code, out)
	}
}
