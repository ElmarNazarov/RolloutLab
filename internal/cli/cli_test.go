package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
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
	if code, _ = run(t, data, "gate", "--bundle", zip); code != ExitInconclusive {
		t.Fatalf("bundle gate %d", code)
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
}
