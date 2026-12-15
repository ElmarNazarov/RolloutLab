package campaign

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// evidenceCampaign stores a finished campaign with a result, a lab trace, a plan, a bundle, an
// evidence record and an event.
func evidenceCampaign(t *testing.T, e *Engine, rel *Release) (*Campaign, map[string]string) {
	t.Helper()
	ctx := context.Background()
	put := func(s string) string {
		d, err := storage.PutBytes(ctx, e.CAS, []byte(s))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	id := domain.NewID("cmp")
	refs := map[string]string{"trace": put(`{"labId":"` + id + `"}`), "plan": put(`{"plan":"` + id + `"}`), "zip": put("PK-bundle-" + id)}
	res := Result{ResultVersion: ResultVersion, CampaignID: id, Project: testProject, Release: rel.ID, State: domain.StateCompleted, Verdict: domain.VerdictTestedPass,
		Candidates: []CandidateResult{{ID: "c1", Runs: []Run{{Purpose: "primary", TraceRef: refs["trace"]}}}}}
	b, _ := json.Marshal(res)
	refs["result"] = put(string(b))
	c := putCampaign(t, e, &Campaign{ID: id, Release: rel.ID, State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, Mode: "full",
		ResultDigest: refs["result"], PlanDigest: refs["plan"], BundleID: "bdl_" + id})
	br := BundleRecord{ID: "bdl_" + id, Campaign: c.ID, Candidate: "c1", Digest: refs["zip"]}
	rec, _ := storage.NewRecord(storage.KindBundle, testProject, br.ID, br)
	rec.Parent, rec.Hash, rec.Key = c.ID, br.Digest, bundleKey(c.ID)
	if err := e.Store.Put(ctx, rec); err != nil {
		t.Fatal(err)
	}
	ev, _ := storage.NewRecord(storage.KindCandidateRun, testProject, "run_"+id, map[string]string{"x": "y"})
	ev.Parent = c.ID
	if err := e.Store.Put(ctx, ev); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Store.AppendEvent(ctx, testProject, c.ID, "invariant", map[string]string{"row": "customer@example.com"}); err != nil {
		t.Fatal(err)
	}
	return c, refs
}

// RL-FR-34: deleting a campaign's artifacts removes its evidence from CAS (result, lab traces,
// bundle archive), its evidence records and its event data, revokes its bundle and keeps the
// audited metadata (state, verdict, deletion record). It is idempotent, refused while the campaign
// runs or is under legal hold, and never touches the plan.
func TestDeleteCampaignArtifacts(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	c, refs := evidenceCampaign(t, e, rel)

	running := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateRehearsing, Mode: "full"})
	if _, err := e.DeleteArtifacts(ctx, testProject, running.ID, "owner", "test"); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("deleting a running campaign's artifacts: %v", err)
	}
	if _, err := e.SetLegalHold(ctx, testProject, c.ID, true, "owner", "litigation"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.DeleteArtifacts(ctx, testProject, c.ID, "owner", "test"); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("legal hold must block deletion: %v", err)
	}
	if _, err := e.SetLegalHold(ctx, testProject, c.ID, false, "owner", "released"); err != nil {
		t.Fatal(err)
	}
	got, err := e.DeleteArtifacts(ctx, testProject, c.ID, "owner", "customer request")
	if err != nil {
		t.Fatal(err)
	}
	if got.ArtifactsDeleted == nil || got.ArtifactsDeleted.By != "owner" || len(got.ArtifactsDeleted.Pending) != 0 || got.ResultDigest != "" ||
		got.State != domain.StateCompleted || got.Verdict != domain.VerdictTestedPass {
		t.Fatalf("campaign after deletion: %+v", got)
	}
	for _, k := range []string{"result", "trace", "zip"} {
		if ok, _ := e.CAS.Has(ctx, refs[k]); ok {
			t.Errorf("%s still in CAS", k)
		}
	}
	if ok, _ := e.CAS.Has(ctx, refs["plan"]); !ok {
		t.Error("the plan (derived from release inputs, no lab evidence) must be kept")
	}
	if _, _, err := e.Bundle(ctx, testProject, "bdl_"+c.ID); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("bundle of deleted artifacts must not be served: %v", err)
	}
	if _, err := e.Result(ctx, got); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("result after deletion: %v", err)
	}
	if recs, _, _ := e.Store.List(ctx, storage.KindCandidateRun, testProject, storage.ListQuery{Parent: c.ID, Limit: 10}); len(recs) != 0 {
		t.Fatalf("evidence records kept: %d", len(recs))
	}
	evs, _ := e.Store.Events(ctx, testProject, c.ID, 0, 100)
	for _, ev := range evs {
		if string(ev.Data) != string(storage.RedactedEvent) {
			t.Fatalf("event data kept: %s %s", ev.Type, ev.Data)
		}
	}
	if len(evs) == 0 {
		t.Fatal("events must stay (redacted), so followers keep their sequence")
	}
	if _, err := e.DeleteArtifacts(ctx, testProject, c.ID, "owner", "again"); err != nil {
		t.Fatalf("deletion must be idempotent: %v", err)
	}
	if _, err := e.SetLegalHold(ctx, testProject, c.ID, true, "owner", "late"); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("legal hold on deleted artifacts: %v", err)
	}
}

// RL-FR-34: the retention sweep deletes the evidence of finished campaigns whose retention expired,
// honours a campaign's own retainUntil, and skips campaigns under legal hold.
func TestRetentionSweep(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	old, oldRefs := evidenceCampaign(t, e, rel)
	held, _ := evidenceCampaign(t, e, rel)
	long, longRefs := evidenceCampaign(t, e, rel)
	if _, err := e.SetLegalHold(ctx, testProject, held.ID, true, "owner", "audit"); err != nil {
		t.Fatal(err)
	}
	now := domain.Now()
	if _, err := e.mutate(ctx, testProject, long.ID, func(x *Campaign) error { x.RetainUntil = now.Add(90 * 24 * time.Hour); return nil }); err != nil {
		t.Fatal(err)
	}
	if n, err := e.SweepRetention(ctx, now); err != nil || n != 0 {
		t.Fatalf("nothing has expired yet: %d %v", n, err)
	}
	n, err := e.SweepRetention(ctx, now.Add(40*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("sweep: %d %v", n, err)
	}
	if ok, _ := e.CAS.Has(ctx, oldRefs["result"]); ok {
		t.Error("expired evidence kept")
	}
	if ok, _ := e.CAS.Has(ctx, longRefs["result"]); !ok {
		t.Error("evidence within its own retention deleted")
	}
	h, _, _ := e.Get(ctx, testProject, held.ID)
	if h.ArtifactsDeleted != nil {
		t.Error("legal hold ignored by the sweep")
	}
	o, _, _ := e.Get(ctx, testProject, old.ID)
	if o.ArtifactsDeleted == nil || o.ArtifactsDeleted.By != "system:retention" {
		t.Fatalf("swept campaign: %+v", o.ArtifactsDeleted)
	}
}
