package campaign

import (
	"context"
	"errors"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// opFaultStore fails the store operations fail selects ("List:campaigns", "RedactEvents", ...).
type opFaultStore struct {
	storage.Store
	fail map[string]error
}

func (s *opFaultStore) err(op string, kind storage.Kind) error {
	if err := s.fail[op+":"+string(kind)]; err != nil {
		return err
	}
	return s.fail[op]
}

func (s *opFaultStore) List(ctx context.Context, kind storage.Kind, project string, q storage.ListQuery) ([]storage.Record, string, error) {
	if err := s.err("List", kind); err != nil {
		return nil, "", err
	}
	return s.Store.List(ctx, kind, project, q)
}

func (s *opFaultStore) Delete(ctx context.Context, kind storage.Kind, project, id string) error {
	if err := s.err("Delete", kind); err != nil {
		return err
	}
	return s.Store.Delete(ctx, kind, project, id)
}

func (s *opFaultStore) RedactEvents(ctx context.Context, project, campaign string) (int, error) {
	if err := s.err("RedactEvents", ""); err != nil {
		return 0, err
	}
	return s.Store.RedactEvents(ctx, project, campaign)
}

func (s *opFaultStore) ListAllProjects(ctx context.Context) ([]storage.Record, error) {
	if err := s.err("ListAllProjects", ""); err != nil {
		return nil, err
	}
	return s.Store.ListAllProjects(ctx)
}

// RL-FR-34, RL-NFR-17: store failures during artifact deletion and the retention sweep are returned,
// never reported as a completed deletion; the unlinked campaign keeps its blobs pending and a later
// sweep finishes the deletion.
func TestRetentionStoreFailures(t *testing.T) {
	e := bareEngine(t)
	ctx := context.Background()
	rel := importWarehouse(t, e)
	c, refs := evidenceCampaign(t, e, rel)
	fs := &opFaultStore{Store: e.Store, fail: map[string]error{}}
	e.Store = fs
	boom := errors.New("store unavailable")

	for _, op := range []string{"ListAllProjects", "List:" + string(storage.KindCampaign)} {
		fs.fail = map[string]error{op: boom}
		if _, err := e.SweepRetention(ctx, domain.Now().AddDate(1, 0, 0)); !errors.Is(err, boom) {
			t.Fatalf("%s: %v", op, err)
		}
	}

	for i, op := range []string{"List:" + string(storage.KindBundle), "Delete", "RedactEvents"} {
		fs.fail = map[string]error{op: boom}
		if _, err := e.DeleteArtifacts(ctx, testProject, c.ID, "owner", "gdpr"); !errors.Is(err, boom) {
			t.Fatalf("%s: %v", op, err)
		}
		got, _, err := e.Get(ctx, testProject, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			// Listing the evidence failed before anything was unlinked: the campaign is unchanged.
			if got.ArtifactsDeleted != nil || got.ResultDigest == "" {
				t.Fatalf("%s: campaign changed %+v", op, got.ArtifactsDeleted)
			}
			continue
		}
		if got.ArtifactsDeleted == nil || len(got.ArtifactsDeleted.Pending) == 0 || got.ResultDigest != "" {
			t.Fatalf("%s: unlinked campaign %+v", op, got.ArtifactsDeleted)
		}
	}
	if ok, _ := e.CAS.Has(ctx, refs["result"]); !ok {
		t.Fatal("blob deleted although the deletion failed before it")
	}

	fs.fail = map[string]error{}
	if n, err := e.SweepRetention(ctx, domain.Now().AddDate(1, 0, 0)); err != nil || n != 0 {
		t.Fatalf("sweep retry: %d %v", n, err)
	}
	got, _, _ := e.Get(ctx, testProject, c.ID)
	if len(got.ArtifactsDeleted.Pending) != 0 {
		t.Fatalf("pending after the retry: %v", got.ArtifactsDeleted.Pending)
	}
	if ok, _ := e.CAS.Has(ctx, refs["result"]); ok {
		t.Fatal("evidence kept after the retried deletion")
	}
}
