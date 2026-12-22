package cli

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
)

// RL-T-29, RL-NFR-10: retry refuses a campaign that did not fail (a completed MODEL_ONLY campaign is
// not retried; terminal records never change) and an unknown campaign, and is local only.
func TestRetryOnlyFailedCampaigns(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built")
	}
	data, dir := t.TempDir(), filepath.Join(t.TempDir(), "wh")
	if code, out := run(t, data, "init", dir); code != 0 {
		t.Fatalf("init %d %s", code, out)
	}
	code, out := run(t, data, "-o", "json", "plan", "--dir", dir, "--spec", "release.yaml", "--approve")
	if code != ExitInconclusive {
		t.Fatalf("plan %d %s", code, out)
	}
	var res struct {
		CampaignID string `json:"campaignId"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if code, out := run(t, data, "retry", res.CampaignID); code != ExitPolicy || strings.Contains(out, "TESTED_PASS") {
		t.Fatalf("retry of a completed MODEL_ONLY campaign: %d %s", code, out)
	}
	if code, _ := run(t, data, "retry", "cmp_missing"); code != ExitPolicy {
		t.Fatalf("retry of an unknown campaign: %d", code)
	}
}
