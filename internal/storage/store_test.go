package storage

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// conformance runs the same contract against every Store implementation.
func conformance(t *testing.T, s Store) {
	ctx := context.Background()
	for _, p := range []string{"p1", "p2"} {
		r, _ := NewRecord(KindProject, p, p, map[string]string{"id": p})
		if err := s.Put(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := NewRecord(KindCampaign, "p1", "c1", map[string]int{"a": 1})
	r.Key = "idem-1"
	r.Status = "QUEUED"
	if err := s.Put(ctx, r); err != nil {
		t.Fatal(err)
	}
	// duplicate id and duplicate key are conflicts
	if err := s.Put(ctx, r); !IsConflict(err) {
		t.Fatalf("want conflict, got %v", err)
	}
	r2, _ := NewRecord(KindCampaign, "p1", "c2", map[string]int{"a": 2})
	r2.Key = "idem-1"
	if err := s.Put(ctx, r2); !IsConflict(err) {
		t.Fatalf("want key conflict, got %v", err)
	}
	// same key in another project is fine (scope + key)
	r3, _ := NewRecord(KindCampaign, "p2", "c3", map[string]int{"a": 3})
	r3.Key = "idem-1"
	if err := s.Put(ctx, r3); err != nil {
		t.Fatal(err)
	}
	// cross-project read is not found (RL-T-01 at storage level)
	if _, err := s.Get(ctx, KindCampaign, "p2", "c1"); !IsNotFound(err) {
		t.Fatalf("cross-project get must be not found, got %v", err)
	}
	got, err := s.GetByKey(ctx, KindCampaign, "p1", "idem-1")
	if err != nil || got.ID != "c1" {
		t.Fatalf("by key: %v %v", got.ID, err)
	}
	// CAS update
	got.Status = "MODELING"
	upd, err := s.Update(ctx, got, got.Version)
	if err != nil {
		t.Fatal(err)
	}
	if upd.Version != got.Version+1 {
		t.Fatalf("version not bumped")
	}
	if _, err := s.Update(ctx, got, got.Version); !IsConflict(err) {
		t.Fatalf("stale update must conflict, got %v", err)
	}
	// list + pagination + filter
	for i := 0; i < 5; i++ {
		x, _ := NewRecord(KindAudit, "p1", domain.NewID("aud"), map[string]int{"i": i})
		x.CreatedAt = domain.Now().Add(time.Duration(i) * time.Millisecond)
		if err := s.Put(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	page, next, err := s.List(ctx, KindAudit, "p1", ListQuery{Limit: 3})
	if err != nil || len(page) != 3 || next == "" {
		t.Fatalf("page1 %d %q %v", len(page), next, err)
	}
	page2, next2, err := s.List(ctx, KindAudit, "p1", ListQuery{Limit: 3, Cursor: next})
	if err != nil || len(page2) != 2 || next2 != "" {
		t.Fatalf("page2 %d %q %v", len(page2), next2, err)
	}
	if page2[0].ID == page[2].ID {
		t.Fatal("cursor overlap")
	}
	if l, _, _ := s.List(ctx, KindCampaign, "p1", ListQuery{Status: "MODELING"}); len(l) != 1 {
		t.Fatalf("status filter: %d", len(l))
	}
	// events ordered per campaign
	for i := 0; i < 3; i++ {
		if _, err := s.AppendEvent(ctx, "p1", "c1", "state", map[string]int{"i": i}); err != nil {
			t.Fatal(err)
		}
	}
	ev, err := s.Events(ctx, "p1", "c1", 1, 10)
	if err != nil || len(ev) != 2 || ev[0].Seq != 2 {
		t.Fatalf("events %v %v", ev, err)
	}
	if ev, _ := s.Events(ctx, "p2", "c1", 0, 10); len(ev) != 0 {
		t.Fatal("events leaked across projects")
	}
	if err := s.Delete(ctx, KindCampaign, "p2", "c1"); !IsNotFound(err) {
		t.Fatal("cross-project delete must fail")
	}
}

func TestMemStoreConformance(t *testing.T) {
	s, _ := NewMemStore("")
	conformance(t, s)
}

func TestMemStorePersistence(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	s, err := NewMemStore(p)
	if err != nil {
		t.Fatal(err)
	}
	conformance(t, s)
	s2, err := NewMemStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s2.Get(context.Background(), KindCampaign, "p1", "c1"); err != nil {
		t.Fatalf("not persisted: %v", err)
	}
}

func TestPGStoreConformance(t *testing.T) {
	dsn := os.Getenv("ROLLOUTLAB_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("ROLLOUTLAB_TEST_PG_DSN not set")
	}
	ctx := context.Background()
	s, err := NewPGStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, _ = s.pool.Exec(ctx, "TRUNCATE campaign_events, campaigns, audit_events CASCADE; DELETE FROM projects WHERE id IN ('p1','p2')")
	conformance(t, s)
	// FK: record for a non-existent project is rejected
	r, _ := NewRecord(KindCampaign, "nope", "cx", map[string]int{})
	if err := s.Put(ctx, r); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("want FK rejection, got %v", err)
	}
}

func TestFSCAS(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	c, err := NewFSCAS(dir)
	if err != nil {
		t.Fatal(err)
	}
	d, n, err := c.Put(ctx, bytes.NewReader([]byte("evidence")))
	if err != nil || n != 8 || !ValidDigest(d) {
		t.Fatal(d, n, err)
	}
	d2, _, _ := c.Put(ctx, bytes.NewReader([]byte("evidence")))
	if d2 != d {
		t.Fatal("not content addressed")
	}
	b, err := ReadAll(ctx, c, d)
	if err != nil || string(b) != "evidence" {
		t.Fatal(err)
	}
	// corruption is detected on read
	p, _ := c.path(d)
	_ = os.Chmod(p, 0o600)
	_ = os.WriteFile(p, []byte("tampered"), 0o600)
	if _, err := ReadAll(ctx, c, d); err == nil {
		t.Fatal("corruption not detected")
	}
	if _, err := c.Get(ctx, "sha256:../../etc/passwd"); err == nil {
		t.Fatal("invalid digest accepted")
	}
}
