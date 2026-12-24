package campaign

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
	"github.com/rolloutlab/rolloutlab/internal/policy"
)

// RL-NFR-08 load shedding beyond the per-project 429: when the campaigns waiting for a worker across
// all projects reach the global limit, a submission to any project is refused with RESOURCE_LIMIT
// scoped to the server (HTTP 503 at the API) with the global queue status and a retry hint. It is
// counted as shed, and nothing is stored.
func TestAdmissionRefusedWhenGlobalBacklogFull(t *testing.T) {
	e := bareEngine(t)
	reg := metrics.NewRegistry()
	e.Metrics = metrics.NewCampaign(reg, 0)
	rel := importWarehouse(t, e)
	addProject(t, e, "other") // testProject exists already
	for range 3 {
		putCampaignIn(t, e, "other", &Campaign{State: domain.StateQueued, Mode: "model"}, time.Time{})
	}
	ctx := context.Background()
	e.MaxQueuedGlobal = 10
	if _, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev"); err != nil {
		t.Fatalf("under the global limit: %v", err)
	}
	before := campaignCount(t, e)
	e.MaxQueuedGlobal = 3
	_, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
	if domain.CodeOf(err) != domain.CodeResourceLimit {
		t.Fatalf("over the global limit: %v, want RESOURCE_LIMIT", err)
	}
	var de *domain.Error
	if !asDomainError(err, &de) || de.Fields["scope"] != "server" || de.Fields["globalQueueLimit"] != "3" ||
		de.Fields["queuedGlobal"] == "" || de.Fields["retryAfterSeconds"] == "" {
		t.Fatalf("problem fields %+v", de)
	}
	if campaignCount(t, e) != before {
		t.Fatal("a refused submission stored a campaign")
	}
	got := metricsText(t, reg)
	for _, want := range []string{
		`rolloutlab_requests_shed_total{reason="global_queue_full"} 1`,
		`rolloutlab_admission_rejected_total{project="demo-order",reason="global_queue_full"} 1`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("missing %s in:\n%s", want, got)
		}
	}
}

// The global limit has a default and a hard ceiling; a project's own limit is checked first.
func TestGlobalQueueLimit(t *testing.T) {
	e := &Engine{}
	if e.GlobalQueueLimit() != policy.DefaultQueuedCampaignsGlobal {
		t.Fatalf("default %d", e.GlobalQueueLimit())
	}
	e.MaxQueuedGlobal = 1 << 30
	if e.GlobalQueueLimit() != policy.HardMaxQueuedCampaignsGlobal {
		t.Fatalf("ceiling %d", e.GlobalQueueLimit())
	}
	e.MaxQueuedGlobal = 7
	if e.GlobalQueueLimit() != 7 {
		t.Fatalf("configured %d", e.GlobalQueueLimit())
	}
	if policy.DefaultQueuedCampaignsGlobal < policy.DefaultQueuedCampaigns {
		t.Fatal("the global default must not be below one project's default")
	}
}
