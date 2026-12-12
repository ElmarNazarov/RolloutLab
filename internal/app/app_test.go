package app

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

const project = "demo-order"

type fixture struct {
	a   *App
	ctx context.Context
}

func as(ctx context.Context, subject string) context.Context {
	return auth.WithPrincipal(ctx, &auth.Principal{Kind: "user", Subject: subject, Name: subject})
}

func newFixture(t *testing.T, roots ...string) *fixture {
	t.Helper()
	st, _ := storage.NewMemStore("")
	cas, err := storage.NewFSCAS(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	signer, err := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "k"))
	if err != nil {
		t.Fatal(err)
	}
	eng := &campaign.Engine{Store: st, CAS: cas, Signer: signer, Worker: "w", WorkDir: t.TempDir(), Version: "test"}
	if len(roots) == 0 {
		roots = []string{"../../examples"}
	}
	a := &App{Auth: &auth.Service{Store: st}, Engine: eng, Store: st, RegistryRoots: roots, Version: "test"}
	return &fixture{a: a, ctx: context.Background()}
}

func (f *fixture) project(t *testing.T, registry string) {
	t.Helper()
	if _, err := f.a.CreateProject(as(f.ctx, "owner"), project, "Demo", registry); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) releases(t *testing.T) []campaign.Release {
	t.Helper()
	rels, _, err := f.a.ListReleases(as(f.ctx, "owner"), project, "")
	if err != nil {
		t.Fatal(err)
	}
	return rels
}

// replayBundle builds a correctly signed bundle whose inputs/ tree is the example registry.
func replayBundle(t *testing.T, s *bundle.Signer) []byte {
	t.Helper()
	return replayBundleFor(t, s, project)
}

// replayBundleFor is replayBundle with the manifest bound to the given project.
func replayBundleFor(t *testing.T, s *bundle.Signer, proj string) []byte {
	t.Helper()
	files := map[string][]byte{"plan.yaml": []byte("steps: []\n")}
	root := "../../examples/warehouse"
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files["inputs/"+filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// The manifest must bind the digests the inputs really resolve to (RL-NFR-14, RL-T-02).
	reg, err := releases.LoadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	res, _, err := releases.Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	zero := "sha256:" + strings.Repeat("0", 64)
	b, _, err := bundle.Build(bundle.Manifest{Project: proj, CampaignID: "cmp_x", CandidateID: "c1", ReleaseSpecDigest: res.SpecDigest, IRDigest: zero,
		Verdict: "TESTED_PASS", Scope: map[string]any{"specFile": "release.yaml", "releaseDigest": res.Digest}, Engine: map[string]string{"planner": "test"}}, files, s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// RL-FR-27, RL-T-24, SD-11: a self-signed (valid but untrusted) bundle is refused before any
// side effect: no release record is stored, so nothing can later start it.
func TestReplayUntrustedBundleLeavesNoRelease(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	_ = f.a.SetMember(as(f.ctx, "owner"), project, "dev", auth.RoleDeveloper)
	attacker, err := bundle.LoadOrCreateSigner(filepath.Join(t.TempDir(), "attacker"))
	if err != nil {
		t.Fatal(err)
	}
	_, rep, err := f.a.Replay(as(f.ctx, "dev"), project, replayBundle(t, attacker))
	if domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("untrusted bundle: want POLICY_DENIED, got %v", err)
	}
	if rep == nil || !rep.Valid || rep.Trusted {
		t.Fatalf("report: %+v", rep)
	}
	if rels := f.releases(t); len(rels) != 0 {
		t.Fatalf("untrusted replay stored %d release(s)", len(rels))
	}
}

// RL-FR-27, RL-FR-29: a trusted replay imports a release that only the replay path may run; the
// ordinary campaign route refuses it, and validating it does not leak the deleted temp path.
func TestReplayReleaseIsNotStartableDirectly(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	_ = f.a.SetMember(as(f.ctx, "owner"), project, "dev", auth.RoleDeveloper)
	c, rep, err := f.a.Replay(as(f.ctx, "dev"), project, replayBundle(t, f.a.Engine.Signer))
	if err != nil || c == nil || !rep.Trusted {
		t.Fatalf("trusted replay: %v %+v", err, rep)
	}
	rels := f.releases(t)
	if len(rels) != 1 {
		t.Fatalf("want 1 replay release, got %d", len(rels))
	}
	if _, _, err := f.a.StartCampaign(as(f.ctx, "dev"), project, rels[0].ID, campaign.Options{Mode: "full"}); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("replay-imported release started through the normal route: %v", err)
	}
	v, err := f.a.ValidateRelease(as(f.ctx, "dev"), project, rels[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range v.Drift {
		if strings.Contains(d, string(filepath.Separator)) || strings.Contains(d, "rl-replay-") {
			t.Fatalf("drift leaks a server path: %q", d)
		}
	}
}

// RL-NFR-01: an unreadable source registry is reported without the server filesystem path.
func TestValidateReleaseDoesNotLeakPaths(t *testing.T) {
	root := t.TempDir()
	reg := filepath.Join(root, "warehouse")
	if err := os.CopyFS(reg, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t, root)
	f.project(t, reg)
	rel, err := f.a.CreateRelease(as(f.ctx, "owner"), project, "release.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(reg); err != nil {
		t.Fatal(err)
	}
	v, err := f.a.ValidateRelease(as(f.ctx, "owner"), project, rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(v.Drift) == 0 {
		t.Fatal("unreadable source not reported")
	}
	for _, d := range v.Drift {
		if strings.Contains(d, root) || strings.Contains(d, "warehouse") {
			t.Fatalf("drift leaks a server path: %q", d)
		}
	}
}

// RL-FR-01, RL-FR-35: admins cannot demote or remove owners; the last owner cannot leave.
func TestOwnerMembershipProtected(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	owner, admin := as(f.ctx, "owner"), as(f.ctx, "admin")
	if err := f.a.SetMember(owner, project, "admin", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := f.a.SetMember(admin, project, "owner", auth.RoleOperator); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("admin demoted the owner: %v", err)
	}
	if err := f.a.RemoveMember(admin, project, "owner"); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("admin removed the owner: %v", err)
	}
	if err := f.a.SetMember(admin, project, "admin", auth.RoleOwner); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("admin self-promoted to owner: %v", err)
	}
	if r, _ := f.a.Auth.RoleOf(f.ctx, project, "owner"); r != auth.RoleOwner {
		t.Fatalf("owner role changed to %q", r)
	}
	if err := f.a.SetMember(owner, project, "owner", auth.RoleAdmin); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("last owner demoted: %v", err)
	}
	if err := f.a.RemoveMember(owner, project, "owner"); domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("last owner removed: %v", err)
	}
	// With a second owner, owners may step down; admins still may not touch owners.
	if err := f.a.SetMember(owner, project, "co-owner", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}
	if err := f.a.RemoveMember(admin, project, "co-owner"); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("admin removed a co-owner: %v", err)
	}
	if err := f.a.SetMember(owner, project, "owner", auth.RoleReviewer); err != nil {
		t.Fatalf("owner stepping down with another owner present: %v", err)
	}
	// Admins still manage non-owner members.
	if err := f.a.SetMember(admin, project, "dev", auth.RoleDeveloper); err != nil {
		t.Fatal(err)
	}
	if err := f.a.RemoveMember(admin, project, "dev"); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-01, RL-T-01: service tokens are listed and revoked by member managers of their project
// only; a revoked token loses bundle download at once, also on an already-resolved principal.
func TestServiceTokenRevocation(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	owner := as(f.ctx, "owner")
	_ = f.a.SetMember(owner, project, "dev", auth.RoleDeveloper)
	tok, sp, err := f.a.CreateServiceToken(owner, project, "ci", []string{"read"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	held, err := f.a.Auth.Authenticate(f.ctx, tok)
	if err != nil {
		t.Fatal(err)
	}
	ci := auth.WithPrincipal(f.ctx, held)
	if _, _, err := f.a.GetBundle(ci, project, "bdl_missing", true); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("download before revocation must reach the lookup: %v", err)
	}
	list, err := f.a.ListServiceTokens(owner, project)
	if err != nil || len(list) != 1 || list[0].ID != sp.ID || list[0].Revoked {
		t.Fatalf("list: %v %+v", err, list)
	}
	if _, err := f.a.ListServiceTokens(as(f.ctx, "stranger"), project); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("stranger listed tokens: %v", err)
	}
	if err := f.a.RevokeServiceToken(as(f.ctx, "dev"), project, sp.ID); domain.CodeOf(err) != domain.CodePolicyDenied {
		t.Fatalf("developer revoked a token: %v", err)
	}
	// A token of another project is invisible here.
	_, other, _ := f.a.Auth.CreatePrincipal(f.ctx, auth.Principal{Kind: "service", Name: "x", Project: "other", Scopes: []string{"read"}}, time.Hour)
	if err := f.a.RevokeServiceToken(owner, project, other.ID); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("revoked another project's token: %v", err)
	}
	if err := f.a.RevokeServiceToken(owner, project, sp.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.a.RevokeServiceToken(owner, project, sp.ID); err != nil {
		t.Fatalf("revocation must be idempotent: %v", err)
	}
	if _, _, err := f.a.GetBundle(ci, project, "bdl_missing", true); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked token still authorized for download: %v", err)
	}
	if _, err := f.a.Auth.Authenticate(f.ctx, tok); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked token authenticates: %v", err)
	}
	list, _ = f.a.ListServiceTokens(owner, project)
	if len(list) != 1 || !list[0].Revoked {
		t.Fatalf("revoked token not shown as revoked: %+v", list)
	}
	audit, _, _ := f.a.Audit(owner, project, "")
	found := false
	for _, ev := range audit {
		if ev["action"] == "token.revoke" {
			found = true
		}
	}
	if !found {
		t.Fatal("revocation not audited")
	}
}

// RL-FR-29, RL-FR-22: §9 policies and sources are readable per project (registry is the source
// of truth; edits go through the registry), and non-members cannot see them.
func TestPoliciesAndSources(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	owner := as(f.ctx, "owner")
	pols, err := f.a.ListPolicies(owner, project)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string]PolicyInfo{}
	for _, p := range pols {
		byID[p.ID] = p
	}
	// The example registry ships its own test-only-v1, which takes precedence over the builtin.
	if p, ok := byID["test-only-v1"]; !ok || p.Source != "registry" || p.Path != "policies/test-only-v1.yaml" || !strings.HasPrefix(p.Digest, "sha256:") {
		t.Fatalf("policies: %+v", pols)
	}
	srcs, err := f.a.ListSources(owner, project)
	if err != nil || len(srcs) == 0 || srcs[0].ID != "warehouse" {
		t.Fatalf("sources: %v %+v", err, srcs)
	}
	if _, err := f.a.ListPolicies(as(f.ctx, "stranger"), project); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("stranger read policies: %v", err)
	}
	if _, err := f.a.ListSources(as(f.ctx, "stranger"), project); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("stranger read sources: %v", err)
	}
}

// faultStore wraps a Store to inject membership faults: a one-shot Get error for one record id,
// and a barrier that holds owner-count List results until two callers have read (or a timeout).
type faultStore struct {
	storage.Store
	mu        sync.Mutex
	failGetID string
	barrier   bool
	arrived   int
	release   chan struct{}
}

func (s *faultStore) Get(ctx context.Context, kind storage.Kind, project, id string) (storage.Record, error) {
	s.mu.Lock()
	fail := kind == storage.KindMembership && id != "" && id == s.failGetID
	if fail {
		s.failGetID = ""
	}
	s.mu.Unlock()
	if fail {
		return storage.Record{}, domain.E(domain.CodeInternal, "injected store fault")
	}
	return s.Store.Get(ctx, kind, project, id)
}

func (s *faultStore) List(ctx context.Context, kind storage.Kind, project string, q storage.ListQuery) ([]storage.Record, string, error) {
	recs, next, err := s.Store.List(ctx, kind, project, q)
	if kind == storage.KindMembership && q.Status == string(auth.RoleOwner) {
		s.mu.Lock()
		if s.barrier {
			s.arrived++
			if s.arrived == 2 {
				close(s.release)
			}
			ch := s.release
			s.mu.Unlock()
			select {
			case <-ch:
			case <-time.After(300 * time.Millisecond):
			}
		} else {
			s.mu.Unlock()
		}
	}
	return recs, next, err
}

func faultFixture(t *testing.T) (*fixture, *faultStore) {
	t.Helper()
	f := newFixture(t)
	fs := &faultStore{Store: f.a.Store, release: make(chan struct{})}
	f.a.Store, f.a.Auth.Store = fs, fs
	return f, fs
}

// RL-FR-35, RL-NFR-05: two owners demoting each other at the same time must not leave the project
// without an owner (the owner count check and the write are not a check-then-act race).
func TestConcurrentOwnerDemotionKeepsAnOwner(t *testing.T) {
	f, fs := faultFixture(t)
	f.project(t, "../../examples/warehouse")
	if err := f.a.SetMember(as(f.ctx, "owner"), project, "co-owner", auth.RoleOwner); err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	fs.barrier = true
	fs.mu.Unlock()
	var wg sync.WaitGroup
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errs[0] = f.a.SetMember(as(f.ctx, "owner"), project, "co-owner", auth.RoleAdmin)
	}()
	go func() {
		defer wg.Done()
		errs[1] = f.a.RemoveMember(as(f.ctx, "co-owner"), project, "owner")
	}()
	wg.Wait()
	owners, _, err := f.a.Store.List(f.ctx, storage.KindMembership, project, storage.ListQuery{Status: string(auth.RoleOwner), Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(owners) == 0 {
		t.Fatalf("project left without an owner (errors: %v, %v)", errs[0], errs[1])
	}
	if errs[0] == nil && errs[1] == nil {
		t.Fatal("both owner demotions succeeded")
	}
}

// RL-FR-35: a store error while reading the target's membership fails the change closed instead
// of being treated as "target is not an owner".
func TestOwnerGuardFailsClosedOnStoreError(t *testing.T) {
	f, fs := faultFixture(t)
	f.project(t, "../../examples/warehouse")
	admin := as(f.ctx, "admin")
	if err := f.a.SetMember(as(f.ctx, "owner"), project, "admin", auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	rec, err := f.a.Store.GetByKey(f.ctx, storage.KindMembership, project, "owner")
	if err != nil {
		t.Fatal(err)
	}
	fs.mu.Lock()
	fs.failGetID = rec.ID
	fs.mu.Unlock()
	if err := f.a.SetMember(admin, project, "owner", auth.RoleOperator); err == nil {
		t.Fatal("membership change succeeded although the target's role could not be read")
	}
	if r, _ := f.a.Auth.RoleOf(f.ctx, project, "owner"); r != auth.RoleOwner {
		t.Fatalf("owner demoted after a store fault: %q", r)
	}
}

// RL-FR-27, RL-FR-29: a replay-imported release (Source marker, not a directory) is recognised, and
// validation re-resolves its stored snapshot instead of reporting an unreadable source registry.
func TestReplayReleaseValidationUsesSnapshot(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	if _, _, err := f.a.Replay(as(f.ctx, "owner"), project, replayBundle(t, f.a.Engine.Signer)); err != nil {
		t.Fatal(err)
	}
	rels := f.releases(t)
	if len(rels) != 1 || !IsReplayRelease(&rels[0]) {
		t.Fatalf("replay release not recognised: %+v", rels)
	}
	for _, src := range []string{"bundle:bdl_1", campaign.ReplaySourcePrefix + "bdl_1", filepath.Join(os.TempDir(), "rl-replay-123")} {
		if !IsReplayRelease(&campaign.Release{Source: src}) {
			t.Fatalf("source %q not recognised as replay", src)
		}
	}
	if IsReplayRelease(&campaign.Release{Source: "../../examples/warehouse"}) {
		t.Fatal("registry release recognised as replay")
	}
	v, err := f.a.ValidateRelease(as(f.ctx, "owner"), project, rels[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range v.Drift {
		if strings.Contains(d, "unreadable") {
			t.Fatalf("replay release reported as unreadable source: %q", d)
		}
	}
	found := false
	for _, d := range v.Drift {
		found = found || strings.Contains(d, "replay bundle")
	}
	if !found {
		t.Fatalf("replay note missing: %v", v.Drift)
	}
}

// RL-FR-28: capabilities report the runtimes the engine accepts, so they cannot drift apart.
func TestCapabilitiesListEngineRuntimes(t *testing.T) {
	f := newFixture(t)
	got, ok := f.a.Capabilities(f.ctx)["runtimes"].([]string)
	if !ok || !slices.Equal(got, campaign.LabRuntimes) {
		t.Fatalf("runtimes %v, want %v", got, campaign.LabRuntimes)
	}
	// A copy: callers cannot mutate the engine's list through the capabilities document.
	if len(got) > 0 {
		got[0] = "mutated"
		if campaign.LabRuntimes[0] == "mutated" {
			t.Fatal("capabilities share the engine's runtime slice")
		}
	}
}

// RL-FR-26, RL-FR-27: a revoked bundle is not served; the error is a conflict that carries the
// revocation reason as a structured field, for metadata reads and downloads alike.
func TestRevokedBundleConflictCarriesReason(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	br := campaign.BundleRecord{ID: "bdl_revoked", Campaign: "cmp_x", Candidate: "c1", Digest: "sha256:" + strings.Repeat("0", 64),
		Manifest: bundle.Manifest{Verdict: "TESTED_PASS"}, Revoked: "campaign verdict changed to INCONCLUSIVE"}
	rec, err := storage.NewRecord(storage.KindBundle, project, br.ID, br)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Store.Put(f.ctx, rec); err != nil {
		t.Fatal(err)
	}
	for _, download := range []bool{false, true} {
		got, b, err := f.a.GetBundle(as(f.ctx, "owner"), project, br.ID, download)
		var de *domain.Error
		if got != nil || b != nil || !errors.As(err, &de) || de.Code != domain.CodeConflict {
			t.Fatalf("download=%v: revoked bundle served: %v %v", download, got, err)
		}
		if !strings.Contains(de.Message, "revoked") || !strings.Contains(de.Message, br.Revoked) || de.Fields["revoked"] != br.Revoked {
			t.Fatalf("download=%v: reason lost: %+v", download, de)
		}
	}
	// Strangers still see NOT_FOUND, never the revocation reason.
	if _, _, err := f.a.GetBundle(as(f.ctx, "stranger"), project, br.ID, false); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("stranger: %v", err)
	}
}

// RL-FR-26, RL-FR-27: revocation cannot be bypassed by re-uploading the bytes of a revoked bundle.
// Upload inspection reports it as neither valid nor trusted, and upload replay refuses it with a
// conflict that carries the reason, before any release record is stored.
func TestUploadedRevokedBundleIsRefused(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	data := replayBundle(t, f.a.Engine.Signer)
	pre := bundle.Inspect(data, f.a.trusted(), domain.Now())
	if !pre.Valid || !pre.Trusted || pre.Manifest == nil {
		t.Fatalf("fixture bundle: %+v", pre)
	}
	reason := "campaign verdict changed to INCONCLUSIVE"
	br := campaign.BundleRecord{ID: pre.Manifest.BundleID, Campaign: "cmp_x", Candidate: "c1", Digest: pre.Digest,
		Manifest: *pre.Manifest, Revoked: reason}
	rec, err := storage.NewRecord(storage.KindBundle, project, br.ID, br)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Store.Put(f.ctx, rec); err != nil {
		t.Fatal(err)
	}
	rep, err := f.a.InspectBundle(as(f.ctx, "owner"), project, data)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Valid || rep.Trusted || !slices.ContainsFunc(rep.Problems, func(p string) bool { return strings.Contains(p, "revoked") && strings.Contains(p, reason) }) {
		t.Fatalf("revoked upload inspected as usable: %+v", rep)
	}
	c, _, err := f.a.Replay(as(f.ctx, "owner"), project, data)
	var de *domain.Error
	if c != nil || !errors.As(err, &de) || de.Code != domain.CodeConflict || de.Fields["revoked"] != reason {
		t.Fatalf("revoked upload replayed: %v %v", c, err)
	}
	if rels := f.releases(t); len(rels) != 0 {
		t.Fatalf("revoked replay stored %d release(s)", len(rels))
	}
}

// flakyBundleStore fails every bundle lookup with a non-NotFound error (a store timeout, a dropped
// connection or a cancelled context) or returns an undecodable bundle record.
type flakyBundleStore struct {
	storage.Store
	corrupt bool
}

func (s flakyBundleStore) Get(ctx context.Context, kind storage.Kind, proj, id string) (storage.Record, error) {
	if kind == storage.KindBundle {
		if s.corrupt {
			return storage.Record{Kind: kind, Project: proj, ID: id, Doc: json.RawMessage("{not json")}, nil
		}
		return storage.Record{}, errors.New("store: connection reset")
	}
	return s.Store.Get(ctx, kind, proj, id)
}

// RL-FR-26, RL-FR-27: the revocation lookup fails closed. Only NotFound means "not revoked"; a store
// error or an undecodable record makes InspectBundle report the bundle as neither valid nor trusted,
// and Replay refuses it without storing a release.
func TestBundleRevocationLookupFailsClosed(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		f := newFixture(t)
		f.project(t, "../../examples/warehouse")
		f.a.Store = flakyBundleStore{Store: f.a.Store, corrupt: corrupt}
		data := replayBundle(t, f.a.Engine.Signer)
		rep, err := f.a.InspectBundle(as(f.ctx, "owner"), project, data)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Valid || rep.Trusted || !slices.ContainsFunc(rep.Problems, func(p string) bool { return strings.Contains(p, "revocation") }) {
			t.Fatalf("corrupt=%v: unchecked revocation inspected as usable: %+v", corrupt, rep)
		}
		c, _, err := f.a.Replay(as(f.ctx, "owner"), project, data)
		if c != nil || err == nil {
			t.Fatalf("corrupt=%v: replay accepted without a revocation check: %v %v", corrupt, c, err)
		}
		if rels := f.releases(t); len(rels) != 0 {
			t.Fatalf("corrupt=%v: stored %d release(s)", corrupt, len(rels))
		}
	}
}

// RL-FR-26, RL-FR-27: a bundle signed by this server for another project, revoked in that project,
// stays revoked when uploaded into a different project.
func TestUploadedRevokedBundleCrossProject(t *testing.T) {
	f := newFixture(t)
	f.project(t, "../../examples/warehouse")
	const other = "other-proj"
	data := replayBundleFor(t, f.a.Engine.Signer, other)
	pre := bundle.Inspect(data, f.a.trusted(), domain.Now())
	if !pre.Valid || !pre.Trusted || pre.Manifest == nil || pre.Manifest.Project != other {
		t.Fatalf("fixture bundle: %+v", pre)
	}
	// Not revoked anywhere yet: the upload is usable (the lookup in both projects is NotFound).
	if rep, err := f.a.InspectBundle(as(f.ctx, "owner"), project, data); err != nil || !rep.Valid || !rep.Trusted {
		t.Fatalf("unrevoked cross-project bundle: %+v %v", rep, err)
	}
	reason := "revoked in the source project"
	br := campaign.BundleRecord{ID: pre.Manifest.BundleID, Campaign: "cmp_x", Candidate: "c1", Digest: pre.Digest,
		Manifest: *pre.Manifest, Revoked: reason}
	rec, err := storage.NewRecord(storage.KindBundle, other, br.ID, br)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Store.Put(f.ctx, rec); err != nil {
		t.Fatal(err)
	}
	rep, err := f.a.InspectBundle(as(f.ctx, "owner"), project, data)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Valid || rep.Trusted || !slices.ContainsFunc(rep.Problems, func(p string) bool { return strings.Contains(p, reason) }) {
		t.Fatalf("cross-project revoked upload inspected as usable: %+v", rep)
	}
	c, _, err := f.a.Replay(as(f.ctx, "owner"), project, data)
	var de *domain.Error
	if c != nil || !errors.As(err, &de) || de.Code != domain.CodeConflict || de.Fields["revoked"] != reason {
		t.Fatalf("cross-project revoked upload replayed: %v %v", c, err)
	}
}

// RL-FR-22, RL-FR-26, RL-FR-28: the result every surface reads (API /results and /gate, CLI gate and
// report, MCP) carries the live campaign state and verdict, and a stored passing gate is reported as
// passing only for a COMPLETED TESTED_PASS campaign (policy.CampaignGate).
func TestResultGateRequiresCompletedTestedPass(t *testing.T) {
	cases := []struct {
		state   domain.CampaignState
		verdict domain.Verdict
		pass    bool
		code    int
	}{
		{domain.StatePackaging, domain.VerdictPending, false, 4},
		{domain.StatePackaging, domain.VerdictTestedPass, false, 4},
		{domain.StateCancelled, domain.VerdictTestedPass, false, 4},
		{domain.StateFailed, domain.VerdictInfraError, false, 5},
		{domain.StateCompleted, domain.VerdictInconclusive, false, 4},
		{domain.StateCompleted, domain.VerdictTestedPass, true, 0},
	}
	for i, tc := range cases {
		f := newFixture(t)
		f.project(t, "../../examples/warehouse")
		res := campaign.Result{ResultVersion: campaign.ResultVersion, CampaignID: "cmp_g", Project: project, State: domain.StateCompleted,
			Verdict: domain.VerdictTestedPass, Gate: policy.GateDecision{Passed: true, ExitCode: 0, Mode: "strict", Outcome: "TESTED_PASS"}}
		b, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		d, err := storage.PutBytes(f.ctx, f.a.Engine.CAS, b)
		if err != nil {
			t.Fatal(err)
		}
		c := campaign.Campaign{Project: project, ID: "cmp_g", State: tc.state, Verdict: tc.verdict, ResultDigest: d}
		rec, err := storage.NewRecord(storage.KindCampaign, project, c.ID, c)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.a.Store.Put(f.ctx, rec); err != nil {
			t.Fatal(err)
		}
		got, err := f.a.Result(as(f.ctx, "owner"), project, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.State != tc.state || got.Verdict != tc.verdict {
			t.Fatalf("%d: result state/verdict %s/%s, want live %s/%s", i, got.State, got.Verdict, tc.state, tc.verdict)
		}
		if got.Gate.Passed != tc.pass {
			t.Fatalf("%d: %s/%s gate %+v, want passed=%v", i, tc.state, tc.verdict, got.Gate, tc.pass)
		}
		if p, code := got.Gate.StrictResult(); p != tc.pass || code != tc.code {
			t.Fatalf("%d: %s/%s strict (%v,%d), want (%v,%d)", i, tc.state, tc.verdict, p, code, tc.pass, tc.code)
		}
		g, err := f.a.Gate(as(f.ctx, "owner"), project, c.ID)
		if err != nil || g.Passed != tc.pass || g.ExitCode != tc.code || g.State != tc.state {
			t.Fatalf("%d: gate %+v %v, want passed=%v exit %d", i, g, err, tc.pass, tc.code)
		}
	}
}

// TestUserTokenRevocation: user (global) tokens such as the bootstrap admin token have a
// revocation surface. A user revokes its own tokens; only an installation admin (bootstrap
// principal) lists and revokes the tokens of other users; service tokens stay project-scoped
// (RL-FR-01).
func TestUserTokenRevocation(t *testing.T) {
	f := newFixture(t)
	adminTok, admin, err := f.a.Auth.CreatePrincipal(f.ctx, auth.Principal{Kind: "user", Subject: "admin", Name: "admin", Bootstrap: true}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	aliceTok, alice, _ := f.a.Auth.CreatePrincipal(f.ctx, auth.Principal{Kind: "user", Subject: "alice", Name: "alice"}, time.Hour)
	_, bob, _ := f.a.Auth.CreatePrincipal(f.ctx, auth.Principal{Kind: "user", Subject: "bob", Name: "bob"}, time.Hour)
	_, svc, _ := f.a.Auth.CreatePrincipal(f.ctx, auth.Principal{Kind: "service", Name: "ci", Project: project, Scopes: []string{"read"}}, time.Hour)
	held := func(tok string) context.Context {
		p, err := f.a.Auth.Authenticate(f.ctx, tok)
		if err != nil {
			t.Fatal(err)
		}
		return auth.WithPrincipal(f.ctx, p)
	}
	adminCtx, aliceCtx := held(adminTok), held(aliceTok)

	mine, err := f.a.ListUserTokens(aliceCtx)
	if err != nil || len(mine) != 1 || mine[0].ID != alice.ID {
		t.Fatalf("alice sees only her own tokens: %v %+v", err, mine)
	}
	all, err := f.a.ListUserTokens(adminCtx)
	if err != nil || len(all) != 3 {
		t.Fatalf("admin lists every user token (no service tokens): %v %+v", err, all)
	}
	if err := f.a.RevokeUserToken(aliceCtx, bob.ID); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("a user revoked another user's token: %v", err)
	}
	if err := f.a.RevokeUserToken(adminCtx, svc.ID); domain.CodeOf(err) != domain.CodeNotFound {
		t.Fatalf("service tokens are revoked per project, not here: %v", err)
	}
	if err := f.a.RevokeUserToken(f.ctx, bob.ID); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("anonymous revocation: %v", err)
	}
	if err := f.a.RevokeUserToken(adminCtx, bob.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.a.RevokeUserToken(adminCtx, bob.ID); err != nil {
		t.Fatalf("revocation must be idempotent: %v", err)
	}
	// Self-revocation applies on the next authorization of the held principal.
	if err := f.a.RevokeUserToken(aliceCtx, alice.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.ListUserTokens(aliceCtx); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked user token still authorized: %v", err)
	}
	if _, err := f.a.Auth.Authenticate(f.ctx, aliceTok); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked user token authenticates: %v", err)
	}
	// The bootstrap admin can revoke its own token too (the server issues a fresh one on restart).
	if err := f.a.RevokeUserToken(adminCtx, admin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.Auth.Authenticate(f.ctx, adminTok); domain.CodeOf(err) != domain.CodeUnauthenticated {
		t.Fatalf("revoked admin token authenticates: %v", err)
	}
	recs, _, _ := f.a.Store.List(f.ctx, storage.KindAudit, storage.GlobalProject, storage.ListQuery{Limit: 50})
	n := 0
	for _, r := range recs {
		if strings.Contains(string(r.Doc), `"user-token.revoke"`) {
			n++
		}
	}
	if n != 4 {
		t.Fatalf("each user-token revocation is audited: %d", n)
	}
}
