package campaign

import (
	"context"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// replayPath is one curated path of the replay series: a fixture (overlay + supplied order) that is
// run as a campaign, packaged, imported back from its signed bundle only and replayed.
type replayPath struct {
	id, variant string
	order       []string
}

func replayPaths() []replayPath {
	ps := []replayPath{
		{"R01", "", orderPR},
		{"R02", "", orderPlanned},
		{"R03", "", []string{aE, aD, aB, aD, aC}},
		{"R04", "", []string{aD, aD, aE, aB, aC}},
	}
	for i, v := range []string{"rename-contract", "drop-table-contract", "v2-reads-old-column", "expand-notnull-no-default",
		"expand-set-notnull-old-nulls", "contract-drops-shared", "contract-unparsed", "v2-db-contract-requires-dropped",
		"event-schema-break", "event-new-writer-old-reader", "event-new-reader-old-writer", "v2-dynamic-sql", "expand-renames-shared"} {
		o := orderPR
		if i%2 == 1 {
			o = orderPlanned
		}
		ps = append(ps, replayPath{"R" + twoDigits(5+i), v, o})
	}
	return ps
}

// RL-NFR-05, RL-FR-27, RL-T-24: replay series over curated paths at model level. Each path runs a
// model-mode campaign; its signed bundle is imported for replay (inputs only, nothing executed) and
// replayed in a fresh campaign. The replay must reproduce IR digest, selected plan, verdict and input
// digests; the agreement rate over the series must be >= 95 %. Lab-level replay (lab verdict and
// conditions reproduced by fresh labs) is TestFullCampaignAndReplay (ROLLOUTLAB_TEST_DOCKER=1).
func TestReplaySeriesModel(t *testing.T) {
	e := engine(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	paths := replayPaths()
	matched, total := 0, 0
	for _, p := range paths {
		dir := negFixture(t, p.variant, negRelease(negMigrations, "", p.order))
		rel, err := e.ImportRelease(ctx, testProject, dir, "release.yaml", "dev", nil)
		if err != nil {
			t.Logf("%s (%s): input refused, not a replayable path: %v", p.id, p.variant, err)
			continue
		}
		c, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
		if err != nil {
			t.Fatal(err)
		}
		c = approveAll(t, e, c)
		if c, err = e.RunToCompletion(ctx, c.Project, c.ID); err != nil {
			t.Fatal(err)
		}
		if c.State != domain.StateCompleted || c.BundleID == "" {
			t.Logf("%s (%s): campaign %s verdict %s without bundle (err %+v): not a replayable path", p.id, p.variant, c.State, c.Verdict, c.Error)
			continue
		}
		total++
		br, zipb, err := e.Bundle(ctx, c.Project, c.BundleID)
		if err != nil {
			t.Fatal(err)
		}
		rrel, spec, _, err := e.ImportBundleForReplay(ctx, testProject, zipb, []string{br.KeyID}, "dev")
		if err != nil {
			t.Errorf("%s: bundle import for replay failed: %v", p.id, err)
			continue
		}
		rc, _, err := e.Start(ctx, testProject, rrel.ID, Options{Mode: "model", Replay: spec}, "dev")
		if err != nil {
			t.Fatal(err)
		}
		rc = approveAll(t, e, rc)
		if rc, err = e.RunToCompletion(ctx, rc.Project, rc.ID); err != nil {
			t.Fatal(err)
		}
		rres, err := e.Result(ctx, rc)
		if err != nil || rres.Replay == nil {
			t.Errorf("%s: replay result missing: %v", p.id, err)
			continue
		}
		if rres.Replay.Matches {
			matched++
		} else {
			t.Logf("%s (%s): replay differs: %v", p.id, p.variant, rres.Replay.Differences)
		}
		t.Logf("%s (%s) verdict=%s replay=%s match=%v", p.id, p.variant, c.Verdict, rc.Verdict, rres.Replay.Matches)
	}
	if total < 15 {
		t.Fatalf("replay series too small: %d replayable paths of %d", total, len(paths))
	}
	rate := float64(matched) / float64(total)
	t.Logf("RL-NFR-05 model-level replay agreement: %d/%d = %.1f%%", matched, total, 100*rate)
	if rate < 0.95 {
		t.Fatalf("replay agreement %.1f%% < 95%%", 100*rate)
	}
}
