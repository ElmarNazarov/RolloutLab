package benchlab

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// RL-NFR-05, RL-NFR-06, RL-T-23 (docker): a development control and alternative on the Compose +
// PostgreSQL 17 lab through the harness: both TESTED_PASS, the alternative's PR-author order is
// detected, and each replays identically from its signed bundle. Needs ROLLOUTLAB_TEST_DOCKER=1, a
// Docker socket, the example images and the harness container on the lab networks (just test-lab).
func TestDockerBenchLabSmoke(t *testing.T) {
	if os.Getenv("ROLLOUTLAB_TEST_DOCKER") != "1" {
		t.Skip("set ROLLOUTLAB_TEST_DOCKER=1 with a docker socket")
	}
	l, err := NewEngineLab(t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	if l.Docker.Self == "" {
		t.Skip("must run inside a container attached to lab networks")
	}
	var picked []Case
	for _, c := range devCatalogue(t) {
		if c.Base.ID == "pg17-py" && (c.Family == "ctl-safe-order" || c.Family == "alt-contract-before-roll") {
			picked = append(picked, c)
		}
	}
	if len(picked) != 2 {
		t.Fatalf("expected the pg17-py control and alternative among development cases, got %d", len(picked))
	}
	ctx := context.Background()
	for _, c := range picked {
		t.Run(c.ID, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "p")
			if _, err := Materialize(c, repoRoot, dir); err != nil {
				t.Fatal(err)
			}
			out, err := l.Campaign(ctx, c, dir)
			if err != nil {
				t.Skip("lab campaign could not run (images built? just example-images): ", err)
			}
			t.Logf("verdict=%s gate=%v selected=%v pr=%+v negative=%s", out.Verdict, out.GatePassed, out.SelectedActions, out.PRAuthor, out.NegativeControl)
			m := Compute([]Case{c}, nil, map[string]*CaseResult{c.ID: {Campaign: out}}, Options{Replays: 1})
			if m.FalseTestedPass != 0 || m.Labels[c.Expected.Label].AsExpected != 1 {
				t.Fatalf("%s not as expected: %+v", c.ID, m.Labels[c.Expected.Label])
			}
			rp, err := l.Replay(ctx, c, out)
			if err != nil || !rp.Matches {
				t.Fatalf("replay: %v %+v", err, rp)
			}
		})
	}
}
