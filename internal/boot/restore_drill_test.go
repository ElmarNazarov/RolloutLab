package boot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// drillState is what the seed phase records for the verify phase of the restore drill.
type drillState struct {
	Project, Campaign, Bundle, Verdict, ResultDigest, BundleDigest string
	SeededAt                                                       time.Time
}

// TestRestoreDrill is the timed backup/restore drill of the persistent profile (RL-NFR-11,
// RL-FR-34). scripts/drills/restore-drill.sh runs it twice around a real pg_dump/pg_restore and a
// data-dir snapshot: phase "seed" creates a project and a finished campaign with a signed bundle in
// PostgreSQL + $ROLLOUTLAB_HOME; phase "verify" runs against the restored database and data dir and
// checks that the campaign, its result and its bundle survived and that the bundle is still trusted
// (the signing key was restored).
func TestRestoreDrill(t *testing.T) {
	phase, dsn, home := os.Getenv("ROLLOUTLAB_DRILL_PHASE"), os.Getenv("ROLLOUTLAB_TEST_PG_DSN"), os.Getenv("ROLLOUTLAB_DRILL_HOME")
	if phase == "" || dsn == "" || home == "" {
		t.Skip("run by scripts/drills/restore-drill.sh")
	}
	ctx := context.Background()
	p, err := Open(ctx, Config{DataDir: home, DatabaseURL: dsn, NoLab: true, PlannerPath: os.Getenv("ROLLOUTLAB_PLANNER")})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx = auth.WithPrincipal(ctx, LocalPrincipal())
	statePath := filepath.Join(home, "..", "drill-state.json")
	switch phase {
	case "seed":
		reg := filepath.Join(t.TempDir(), "warehouse")
		copyTree(t, "../../examples/warehouse", reg)
		if err := p.EnsureLocalProject(ctx, "demo-order", reg); err != nil {
			t.Fatal(err)
		}
		rel, err := p.App.CreateRelease(ctx, "demo-order", "release.yaml")
		if err != nil {
			t.Fatal(err)
		}
		c, _, err := p.App.StartCampaign(ctx, "demo-order", rel.ID, campaign.Options{Mode: "model"})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range c.PendingApproval {
			if c, err = p.App.Approve(ctx, "demo-order", c.ID, a.Resource, a.Digest, "drill"); err != nil {
				t.Fatal(err)
			}
		}
		if c, err = p.Engine.RunToCompletion(ctx, "demo-order", c.ID); err != nil {
			t.Fatal(err)
		}
		br, data, err := p.App.GetBundle(ctx, "demo-order", c.BundleID, true)
		if err != nil {
			t.Fatal(err)
		}
		st := drillState{Project: "demo-order", Campaign: c.ID, Bundle: br.ID, Verdict: string(c.Verdict), ResultDigest: c.ResultDigest,
			BundleDigest: "sha256:" + bundleSum(data), SeededAt: time.Now().UTC()}
		b, _ := json.MarshalIndent(st, "", "  ")
		if err := os.WriteFile(statePath, b, 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("seeded campaign %s verdict %s bundle %s", c.ID, c.Verdict, br.ID)
	case "verify":
		b, err := os.ReadFile(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var st drillState
		if err := json.Unmarshal(b, &st); err != nil {
			t.Fatal(err)
		}
		c, err := p.App.GetCampaign(ctx, st.Project, st.Campaign)
		if err != nil {
			t.Fatalf("campaign lost: %v", err)
		}
		if string(c.Verdict) != st.Verdict || c.ResultDigest != st.ResultDigest || c.State != domain.StateCompleted {
			t.Fatalf("campaign changed: %s %s %s", c.State, c.Verdict, c.ResultDigest)
		}
		if _, err := p.App.Result(ctx, st.Project, st.Campaign); err != nil {
			t.Fatalf("result lost: %v", err)
		}
		_, data, err := p.App.GetBundle(ctx, st.Project, st.Bundle, true)
		if err != nil {
			t.Fatalf("bundle lost: %v", err)
		}
		if got := "sha256:" + bundleSum(data); got != st.BundleDigest {
			t.Fatalf("bundle bytes changed: %s", got)
		}
		rep, err := p.App.InspectBundle(ctx, st.Project, data)
		if err != nil || !rep.Valid || !rep.Trusted {
			t.Fatalf("restored bundle not trusted (signing key lost?): %v %+v", err, rep)
		}
		t.Logf("restored campaign %s verdict %s; bundle trusted=%v", c.ID, c.Verdict, rep.Trusted)
	default:
		t.Fatalf("unknown phase %q", phase)
	}
}

func bundleSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.Walk(src, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if fi.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
