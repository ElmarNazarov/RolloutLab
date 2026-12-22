package campaign

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/rehearsal/rehearsaltest"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

func wantCode(t *testing.T, err error, code domain.Code) {
	t.Helper()
	if domain.CodeOf(err) != code {
		t.Fatalf("error %v: code %q, want %q", err, domain.CodeOf(err), code)
	}
}

// RL-FR-02, RL-FR-26: a registry is imported only as the project it declares and only for a release
// spec it lists; a pinned image digest that differs from the local image is a missing input that
// blocks full campaigns but not model-only ones.
func TestImportReleaseRejectsAndFlagsInputs(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	if _, err := e.ImportRelease(ctx, "other-project", "../../examples/warehouse", "release.yaml", "dev", nil); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("foreign project: %v", err)
	}
	if _, err := e.ImportRelease(ctx, testProject, "../../examples/warehouse", "nope.yaml", "dev", nil); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("unlisted spec: %v", err)
	}
	if _, err := e.ImportRelease(ctx, testProject, filepath.Join(t.TempDir(), "absent"), "release.yaml", "dev", nil); err == nil {
		t.Fatal("missing directory imported")
	}
	if n := releaseCount(t, e); n != 0 {
		t.Fatalf("%d releases stored by rejected imports", n)
	}
	local := "sha256:" + strings.Repeat("f", 64)
	rel, err := e.ImportRelease(ctx, testProject, rehearsaltest.WarehouseDir(t, nil), "release.yaml", "dev", func(string) (string, bool) { return local, true })
	if err != nil {
		t.Fatal(err)
	}
	images := 0
	for _, m := range rel.Missing {
		if m.Kind == "image" && strings.Contains(m.Need, "re-run release pin") {
			images++
		}
	}
	if images == 0 {
		t.Fatalf("pin mismatch not flagged: %+v", rel.Missing)
	}
	full, _, err := e.Start(ctx, testProject, rel.ID, Options{}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if full.State != domain.StateWaitingInput {
		t.Fatalf("full campaign with a mismatched image pin: %s", full.State)
	}
	model, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if model.State == domain.StateWaitingInput {
		t.Fatalf("model-only campaign waits for images: %+v", model.WaitingFor)
	}
}

// RL-FR-26: approvals bind a sha256 digest; anything else is refused.
func TestApproveRequiresDigest(t *testing.T) {
	e := bareEngine(t)
	wantCode(t, e.Approve(context.Background(), testProject, "invariant:x", "latest", "reviewer@example.test", ""), domain.CodeInvalidInput)
}

// RL-NFR-09: a repeated idempotency key returns the same campaign, a key reused with other
// parameters is a conflict, and a campaign whose creating request crashed mid-validation is
// validated by the repeated request. An unknown release is NOT_FOUND.
func TestStartIdempotencyKey(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	c1, created, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "k1"}, "dev")
	if err != nil || !created {
		t.Fatalf("first start: created=%v err=%v", created, err)
	}
	c2, created, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "k1"}, "dev")
	if err != nil || created || c2.ID != c1.ID {
		t.Fatalf("repeat: id %s/%s created=%v err=%v", c1.ID, c2.ID, created, err)
	}
	_, _, err = e.Start(ctx, testProject, rel.ID, Options{IdempotencyKey: "k1"}, "dev")
	wantCode(t, err, domain.CodeConflict)
	_, _, err = e.Start(ctx, testProject, "rel_missing", Options{}, "dev")
	if !storage.IsNotFound(err) {
		t.Fatalf("unknown release: %v", err)
	}

	crashed := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateValidating, Mode: "model", IdempotencyKey: "k2"})
	e.LeaseTTL = time.Nanosecond
	time.Sleep(time.Millisecond)
	got, created, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model", IdempotencyKey: "k2"}, "dev")
	e.LeaseTTL = 30 * time.Second
	if err != nil || created || got.ID != crashed.ID || got.State == domain.StateValidating {
		t.Fatalf("crashed validation not resumed: %+v created=%v err=%v", got, created, err)
	}
}

// RL-FR-22: a campaign whose release record is gone fails permanently (NOT_FOUND, INCONCLUSIVE)
// instead of staying in VALIDATING for the reaper to retry forever.
func TestRevalidateMissingReleaseFails(t *testing.T) {
	e := bareEngine(t)
	c := putCampaign(t, e, &Campaign{Release: "rel_missing", State: domain.StateDraft, Mode: "model"})
	got, err := e.Revalidate(context.Background(), testProject, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != domain.StateFailed || got.Verdict != domain.VerdictInconclusive || got.Error == nil || got.Error.Code != domain.CodeNotFound {
		t.Fatalf("state %s verdict %s error %+v", got.State, got.Verdict, got.Error)
	}
}

// RL-NFR-11, RL-FR-22: a release snapshot that can no longer be read from the CAS fails the campaign;
// it is never queued on partial inputs.
func TestRevalidateUnreadableSnapshotFails(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	if err := e.CAS.Delete(ctx, rel.Snapshot["release.yaml"]); err != nil {
		t.Fatal(err)
	}
	c, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: "model"}, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if c.State != domain.StateFailed || c.Verdict == domain.VerdictTestedPass || c.Error == nil {
		t.Fatalf("state %s verdict %s error %+v", c.State, c.Verdict, c.Error)
	}
	if _, err := e.CampaignPolicy(ctx, c); err == nil {
		t.Fatal("policy of an unreadable release resolved")
	}
}

// RL-FR-16, RL-FR-25: a runtime the policy does not allow, and (for full campaigns) a runtime
// profile without a lab implementation, end the campaign POLICY_DENIED with UNSUPPORTED.
func TestRevalidateRuntimeDenials(t *testing.T) {
	ctx := context.Background()
	start := func(t *testing.T, runtimes, runtime, mode string) *Campaign {
		t.Helper()
		e := bareEngine(t)
		dir := rehearsaltest.WarehouseDir(t, func(dir string) {
			rehearsaltest.Replace(t, filepath.Join(dir, "release.yaml"), "runtime: compose-pg", "runtime: "+runtime)
			rehearsaltest.Replace(t, filepath.Join(dir, "policies", "test-only-v1.yaml"), "runtimes: [compose-pg]", "runtimes: "+runtimes)
		})
		rel, err := e.ImportRelease(ctx, testProject, dir, "release.yaml", "dev", nil)
		if err != nil {
			t.Fatal(err)
		}
		c, _, err := e.Start(ctx, testProject, rel.ID, Options{Mode: mode}, "dev")
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	t.Run("not allowed by policy", func(t *testing.T) {
		c := start(t, "[compose-pg]", "compose-pg-kafka", "full")
		if c.State != domain.StatePolicyDenied || c.Verdict != domain.VerdictUnsupported || c.Error == nil || !strings.Contains(c.Error.Message, "is not allowed by policy") {
			t.Fatalf("state %s verdict %s error %+v", c.State, c.Verdict, c.Error)
		}
	})
	t.Run("no lab implementation", func(t *testing.T) {
		c := start(t, "[compose-pg, kind-pg]", "kind-pg", "full")
		if c.State != domain.StatePolicyDenied || c.Verdict != domain.VerdictUnsupported || c.Error == nil || c.Error.Code != domain.CodeUnsupported {
			t.Fatalf("state %s verdict %s error %+v", c.State, c.Verdict, c.Error)
		}
	})
	t.Run("model only needs no lab", func(t *testing.T) {
		c := start(t, "[compose-pg, kind-pg]", "kind-pg", "model")
		if c.State.Terminal() {
			t.Fatalf("model-only campaign denied: %s %+v", c.State, c.Error)
		}
	})
}

// RL-FR-22: cancelling a finished campaign is a conflict; cancelling one that a live worker runs only
// requests it (CANCELLING) so the worker settles the campaign itself.
func TestCancelEdges(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	done := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateCompleted, Mode: "model"})
	_, err := e.Cancel(ctx, testProject, done.ID, "dev")
	wantCode(t, err, domain.CodeConflict)
	if _, err := e.Cancel(ctx, testProject, "cmp_missing", "dev"); err == nil {
		t.Fatal("cancel of a missing campaign")
	}
	running := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StatePlanning, Mode: "model",
		Lease: &Lease{Worker: "other-worker", Until: domain.Now().Add(time.Minute)}})
	got, err := e.Cancel(ctx, testProject, running.ID, "dev")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != domain.StateCancelling || !got.CancelRequested || got.Verdict == domain.VerdictTestedPass {
		t.Fatalf("state %s requested %v", got.State, got.CancelRequested)
	}
	// The worker then observes the request at its next stage boundary.
	if _, err := e.setStateF(ctx, got, domain.StateRehearsing, "next stage", fence{}); !errors.Is(err, errCancelled) {
		t.Fatalf("stage after cancel: %v", err)
	}
}

// RL-NFR-10: only failed, budget-exhausted or infra-error campaigns can be retried.
func TestRetryEdges(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	done := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateCompleted, Verdict: domain.VerdictTestedPass, Mode: "model"})
	_, err := e.Retry(ctx, testProject, done.ID, "dev")
	wantCode(t, err, domain.CodeConflict)
	if _, err := e.Retry(ctx, testProject, "cmp_missing", "dev"); err == nil {
		t.Fatal("retry of a missing campaign")
	}
}

// RL-FR-29: recovery trials start only from an original campaign, never from another trials run.
func TestRecoveryTrialsFromTrialRefused(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	tr := putCampaign(t, e, &Campaign{Release: rel.ID, State: domain.StateCompleted, Mode: "full", ResultDigest: "sha256:" + strings.Repeat("b", 64),
		Trial: &TrialSpec{Parent: "cmp_parent", Candidate: "cand-1"}})
	_, err := e.StartRecoveryTrials(ctx, testProject, tr.ID, "cand-1", nil, "", "dev")
	wantCode(t, err, domain.CodeInvalidInput)
	if _, err := e.StartRecoveryTrials(ctx, testProject, "cmp_missing", "cand-1", nil, "", "dev"); err == nil {
		t.Fatal("trials of a missing campaign")
	}
}

// RL-NFR-10: an unset lease TTL defaults to 60 s.
func TestLeaseTTLDefault(t *testing.T) {
	if got := (&Engine{}).leaseTTL(); got != time.Minute {
		t.Fatalf("default lease TTL %s", got)
	}
}

// RL-FR-27: MaterializeRelease rebuilds the registry of a stored release from its CAS snapshot.
func TestMaterializeRelease(t *testing.T) {
	e := bareEngine(t)
	rel := importWarehouse(t, e)
	e.WorkDir = ""
	reg, dir, err := e.MaterializeRelease(context.Background(), rel)
	if dir != "" {
		defer os.RemoveAll(dir)
	}
	if err != nil {
		t.Fatal(err)
	}
	if reg.Project.ID != testProject || len(reg.Releases) == 0 {
		t.Fatalf("registry %s releases %d", reg.Project.ID, len(reg.Releases))
	}
}

// RL-FR-22: afterRun leaves a campaign that is already terminal untouched (no override, no second
// ending), and a stage is not entered once the run's context has ended.
func TestAfterRunTerminalAndStageAfterDeadline(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	r := testRun(t, e, importWarehouse(t, e))
	failed, err := e.fail(ctx, r.c, errors.New("boom"))
	if err != nil {
		t.Fatal(err)
	}
	if failed.State != domain.StateFailed || failed.Verdict != domain.VerdictInfraError {
		t.Fatalf("state %s verdict %s", failed.State, failed.Verdict)
	}
	e.afterRun(ctx, ctx, r, context.DeadlineExceeded)
	got := get(t, e, r.c.ID)
	if got.State != domain.StateFailed || got.ResultDigest != "" {
		t.Fatalf("terminal campaign rewritten: %s result %q", got.State, got.ResultDigest)
	}

	r2 := testRun(t, e, importWarehouse(t, e))
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := r2.stage(cctx, domain.StatePackaging, "late"); !errors.Is(err, context.Canceled) {
		t.Fatalf("stage after cancel: %v", err)
	}
	if get(t, e, r2.c.ID).State != domain.StateVerifying {
		t.Fatal("stage entered after the context ended")
	}
}

// RL-FR-34: a policy without evidence retention keeps results for DefaultEvidenceDays.
func TestStoreResultDefaultRetention(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.pol.Retention.EvidenceDays = 0
	if err := r.storeResult(context.Background(), domain.StateCompleted); err != nil {
		t.Fatal(err)
	}
	want := domain.Now().Add(time.Duration(DefaultEvidenceDays) * 24 * time.Hour)
	if d := want.Sub(get(t, e, r.c.ID).RetainUntil); d < 0 || d > time.Minute {
		t.Fatalf("retain until off by %s", d)
	}
}

// RL-FR-27: a replay without a selected plan does not match a bundle that has one, and the report
// names the difference; a missing release does not count as an input mismatch.
func TestCompareReplayWithoutPlan(t *testing.T) {
	e := bareEngine(t)
	r := testRun(t, e, importWarehouse(t, e))
	r.rel = nil
	r.c.Replay = &ReplaySpec{Bundle: "bdl_x", IRDigest: r.plan.IRDigest, Verdict: string(r.res.Verdict), Actions: []string{"deploy:api"}}
	rep := r.compareReplay()
	if rep.Matches || rep.PlanMatch || !rep.InputsMatch || !rep.IRDigestMatch || !rep.VerdictMatch || len(rep.Differences) != 1 ||
		!strings.Contains(rep.Differences[0], "selected plan [] != bundle plan [deploy:api]") {
		t.Fatalf("replay report %+v", rep)
	}
}

// SD-04: arrays and maps of a result are serialized as [] / {}, never null.
func TestNormalizeResultArraysEmpty(t *testing.T) {
	res := &Result{}
	normalizeResultArrays(res)
	b, err := json.Marshal(res)
	if err != nil {
		t.Fatal(err)
	}
	if res.Candidates == nil || res.Digests == nil || res.Coverage.Gaps == nil || strings.Contains(string(b), `"candidates":null`) {
		t.Fatalf("null arrays: %s", b)
	}
}

// RL-FR-26: a bundle that does not exist cannot be revoked or served, and a non-terminal campaign's
// bundle is never revoked as unlinked.
func TestBundleRevocationEdges(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	if err := e.revokeBundle(ctx, testProject, "bdl_missing", "x"); !storage.IsNotFound(err) {
		t.Fatalf("revoke missing: %v", err)
	}
	if _, _, err := e.Bundle(ctx, testProject, "bdl_missing"); !storage.IsNotFound(err) {
		t.Fatalf("serve missing: %v", err)
	}
	r := testRun(t, e, importWarehouse(t, e))
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	e.revokeUnlinkedBundle(ctx, r.c) // VERIFYING: not terminal
	if _, _, err := e.Bundle(ctx, testProject, r.c.BundleID); err != nil {
		t.Fatalf("bundle of a running campaign revoked: %v", err)
	}
	// Revoking twice is idempotent.
	for i := 0; i < 2; i++ {
		if err := e.revokeBundle(ctx, testProject, r.c.BundleID, "test"); err != nil {
			t.Fatal(err)
		}
	}
	assertRevoked(t, e, r.c.BundleID)
}

// RL-FR-26, RL-NFR-09: once a campaign's bundle was revoked, a later attempt never signs a second
// bundle for it, whatever its verdict.
func TestRevokedBundleIsNeverReplaced(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	r := testRun(t, e, importWarehouse(t, e))
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.revokeBundle(ctx, testProject, r.c.BundleID, "operator revoked"); err != nil {
		t.Fatal(err)
	}
	err := r.packageBundle(ctx)
	wantCode(t, err, domain.CodeConflict)
	if !strings.Contains(err.Error(), "was revoked") {
		t.Fatalf("error %v", err)
	}
	recs, _, lerr := e.Store.List(ctx, storage.KindBundle, testProject, storage.ListQuery{Parent: r.c.ID, Limit: 10})
	if lerr != nil || len(recs) != 1 {
		t.Fatalf("%d bundle records (%v)", len(recs), lerr)
	}
}

// racingBundleStore stores a competing attempt's bundle (same campaign key, other id) just before
// this attempt's bundle insert, as a second worker would.
type racingBundleStore struct {
	storage.Store
	raced bool
}

func (s *racingBundleStore) Put(ctx context.Context, r storage.Record) error {
	if r.Kind == storage.KindBundle && !s.raced {
		s.raced = true
		var br BundleRecord
		if err := r.Decode(&br); err != nil {
			return err
		}
		br.ID = domain.NewID("bdl")
		rival, err := storage.NewRecord(storage.KindBundle, r.Project, br.ID, br)
		if err != nil {
			return err
		}
		rival.Parent, rival.Hash, rival.Key = r.Parent, r.Hash, r.Key
		if err := s.Store.Put(ctx, rival); err != nil {
			return err
		}
	}
	return s.Store.Put(ctx, r)
}

// RL-NFR-09: when another attempt stored the campaign's bundle first (key conflict) and it records
// the same verdict, packaging links that bundle instead of signing a second one.
func TestPackageBundleKeyConflictReusesStoredBundle(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	r := testRun(t, e, importWarehouse(t, e))
	rs := &racingBundleStore{Store: e.Store}
	e.Store = rs
	if err := r.packageBundle(ctx); err != nil {
		t.Fatal(err)
	}
	recs, _, err := e.Store.List(ctx, storage.KindBundle, testProject, storage.ListQuery{Parent: r.c.ID, Limit: 10})
	if err != nil || !rs.raced || len(recs) != 1 || recs[0].ID != get(t, e, r.c.ID).BundleID {
		t.Fatalf("raced=%v records %d linked %s (%v)", rs.raced, len(recs), get(t, e, r.c.ID).BundleID, err)
	}
}

// resign rebuilds a bundle produced by e with mutated manifest or files and signs it with e's key,
// so the engine's own checks (not the signature) decide.
func resign(t *testing.T, e *Engine, zipb []byte, mutate func(m *bundle.Manifest, files map[string][]byte)) []byte {
	t.Helper()
	rep := bundle.Inspect(zipb, []string{bundle.KeyID(e.Signer.Pub)}, domain.Now())
	if !rep.Valid || rep.Manifest == nil {
		t.Fatalf("source bundle invalid: %v", rep.Problems)
	}
	files := map[string][]byte{}
	for k, v := range rep.Files {
		if k != "manifest.json" && k != "signature.json" && k != "checksums.sha256" {
			files[k] = v
		}
	}
	m := *rep.Manifest
	m.BundleID, m.CreatedAt, m.Files = "", "", nil
	m.Scope = map[string]any{}
	for k, v := range rep.Manifest.Scope {
		m.Scope[k] = v
	}
	mutate(&m, files)
	b, _, err := bundle.Build(m, files, e.Signer)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RL-NFR-14, RL-T-02, RL-FR-27: a validly signed bundle is still refused for replay when it belongs
// to another project, does not bind its release, has no readable plan, carries an invalid or
// escaping input path map, or its inputs resolve to another release digest. Nothing is imported.
func TestReplayImportRejectsInconsistentBundles(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	src := packagedBundle(t, e, nil)
	key := []string{bundle.KeyID(e.Signer.Pub)}
	cases := []struct {
		name, want string
		mutate     func(m *bundle.Manifest, files map[string][]byte)
	}{
		{"other project", "bundle belongs to project other-project", func(m *bundle.Manifest, _ map[string][]byte) { m.Project = "other-project" }},
		{"no spec file", "bundle scope has no specFile", func(m *bundle.Manifest, _ map[string][]byte) { m.Scope["specFile"] = "" }},
		{"no release digest", "does not bind a release spec digest and release digest", func(m *bundle.Manifest, _ map[string][]byte) { m.Scope["releaseDigest"] = "" }},
		{"no plan", "bundle has no plan.yaml", func(_ *bundle.Manifest, f map[string][]byte) { delete(f, "plan.yaml") }},
		{"invalid plan", "bundle plan.yaml is invalid", func(_ *bundle.Manifest, f map[string][]byte) { f["plan.yaml"] = []byte("steps: {") }},
		{"invalid input map", "bundle inputs-map.json is invalid", func(_ *bundle.Manifest, f map[string][]byte) { f[inputsMapFile] = []byte("{") }},
		{"map names unknown entry", "names unknown entry \"inputs-x/000999\"", func(_ *bundle.Manifest, f map[string][]byte) {
			f[inputsMapFile] = []byte(`{"inputs-x/000999": "app/x.txt"}`)
		}},
		{"map names plain entry", "names unknown entry \"plan.yaml\"", func(_ *bundle.Manifest, f map[string][]byte) {
			f[inputsMapFile] = []byte(`{"plan.yaml": "app/x.txt"}`)
		}},
		{"map escapes", "../escape.txt", func(_ *bundle.Manifest, f map[string][]byte) {
			f["inputs-x/000001"] = []byte("x")
			f[inputsMapFile] = []byte(`{"inputs-x/000001": "../escape.txt"}`)
		}},
		{"release digest mismatch", "but the signed manifest claims sha256:0000", func(m *bundle.Manifest, _ map[string][]byte) {
			m.Scope["releaseDigest"] = "sha256:" + strings.Repeat("0", 64)
		}},
	}
	before := releaseCount(t, e)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, _, _, err := e.ImportBundleForReplay(ctx, testProject, resign(t, e, src, tc.mutate), key, "dev")
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
			if releaseCount(t, e) != before {
				t.Fatal("a refused bundle created a release")
			}
		})
	}
	// The untouched bundle imports, also with the system temp directory as work dir.
	e.WorkDir = ""
	if _, _, _, err := e.ImportBundleForReplay(ctx, testProject, src, key, "dev"); err != nil {
		t.Fatal(err)
	}
	_ = compiler.PlanResult{}
	_ = policy.Builtin
}
