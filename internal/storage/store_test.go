package storage

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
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
	commitConformance(t, s)
}

// commitConformance checks that Commit is atomic (RL-NFR-09): a state change, its outbox row and its
// events land together, and a batch with any conflict leaves nothing behind.
func commitConformance(t *testing.T, s Store) {
	ctx := context.Background()
	cur, err := s.Get(ctx, KindCampaign, "p1", "c1")
	if err != nil {
		t.Fatal(err)
	}
	evBefore, _ := s.Events(ctx, "p1", "c1", 0, 0)
	upd := cur
	upd.Status = "COMPLETED"
	ob, _ := NewRecord(KindOutbox, "p1", "obx-1", map[string]string{"campaign": "c1"})
	ob.Key, ob.Status = "c1:COMPLETED:1", "pending"
	out, err := s.Commit(ctx, Batch{Update: &upd, ExpectVersion: cur.Version, Puts: []Record{ob},
		Events: []EventInput{{Project: "p1", Campaign: "c1", Type: "finished", Data: map[string]string{"state": "COMPLETED"}}}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Version != cur.Version+1 || out.Status != "COMPLETED" {
		t.Fatalf("commit update: %+v", out)
	}
	if _, err := s.Get(ctx, KindOutbox, "p1", "obx-1"); err != nil {
		t.Fatalf("commit put: %v", err)
	}
	evAfter, _ := s.Events(ctx, "p1", "c1", 0, 0)
	if len(evAfter) != len(evBefore)+1 || evAfter[len(evAfter)-1].Type != "finished" || evAfter[len(evAfter)-1].Seq != int64(len(evAfter)) {
		t.Fatalf("commit event: %+v", evAfter)
	}
	// A duplicate outbox key rejects the whole batch: no update, no insert, no event.
	upd2 := out
	upd2.Status = "FAILED"
	ob2, _ := NewRecord(KindOutbox, "p1", "obx-2", map[string]string{"campaign": "c1"})
	ob2.Key = "c1:COMPLETED:1"
	_, err = s.Commit(ctx, Batch{Update: &upd2, ExpectVersion: out.Version, Puts: []Record{ob2},
		Events: []EventInput{{Project: "p1", Campaign: "c1", Type: "finished", Data: map[string]string{}}}})
	if !IsConflict(err) {
		t.Fatalf("want conflict, got %v", err)
	}
	if got, _ := s.Get(ctx, KindCampaign, "p1", "c1"); got.Status != "COMPLETED" || got.Version != out.Version {
		t.Fatalf("rejected batch changed the record: %+v", got)
	}
	if _, err := s.Get(ctx, KindOutbox, "p1", "obx-2"); !IsNotFound(err) {
		t.Fatalf("rejected batch inserted: %v", err)
	}
	if ev, _ := s.Events(ctx, "p1", "c1", 0, 0); len(ev) != len(evAfter) {
		t.Fatalf("rejected batch appended events: %d", len(ev))
	}
	// A lost compare-and-swap rejects the batch too.
	if _, err := s.Commit(ctx, Batch{Update: &upd2, ExpectVersion: cur.Version}); !IsConflict(err) {
		t.Fatalf("stale commit must conflict, got %v", err)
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
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := NewMemStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if _, err := s2.Get(context.Background(), KindCampaign, "p1", "c1"); err != nil {
		t.Fatalf("not persisted: %v", err)
	}
}

// RL-NFR-09, RL-NFR-10, RL-FR-34: a file-backed store is owned by one process. A second opener
// (another serve/mcp/worker/run on the same data dir) fails fast instead of claiming the same
// QUEUED campaign and overwriting the other process's snapshot.
func TestMemStoreRefusesSecondOpener(t *testing.T) {
	p := filepath.Join(t.TempDir(), "state.json")
	s, err := NewMemStore(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewMemStore(p); err == nil || domain.CodeOf(err) != domain.CodeConflict {
		t.Fatalf("second opener of a locked data dir must fail with CONFLICT, got %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := NewMemStore(p) // released on Close
	if err != nil {
		t.Fatalf("lock not released on Close: %v", err)
	}
	_ = s2.Close()
}

// RL-NFR-09: a failed persist leaves memory unchanged (no record visible to claim() that the
// caller was told was not stored), matching PG transaction semantics.
func TestMemStorePersistFailureRollsBack(t *testing.T) {
	ctx := context.Background()
	p := filepath.Join(t.TempDir(), "state.json")
	s, err := NewMemStore(p)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ok, _ := NewRecord(KindCampaign, "p1", "c1", map[string]int{"a": 1})
	if err := s.Put(ctx, ok); err != nil {
		t.Fatal(err)
	}
	// A directory at the temp-file path makes every snapshot write fail (also as root).
	if err := os.Mkdir(p+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	r, _ := NewRecord(KindCampaign, "p1", "c2", map[string]int{"a": 2})
	r.Key = "k2"
	if err := s.Put(ctx, r); err == nil {
		t.Fatal("persist failure not reported")
	}
	if _, err := s.Get(ctx, KindCampaign, "p1", "c2"); !IsNotFound(err) {
		t.Fatalf("failed Put left the record in memory: %v", err)
	}
	if _, err := s.GetByKey(ctx, KindCampaign, "p1", "k2"); !IsNotFound(err) {
		t.Fatalf("failed Put left the key in memory: %v", err)
	}
	cur, _ := s.Get(ctx, KindCampaign, "p1", "c1")
	upd := cur
	upd.Status = "RUNNING"
	if _, err := s.Update(ctx, upd, cur.Version); err == nil {
		t.Fatal("persist failure not reported on Update")
	}
	if got, _ := s.Get(ctx, KindCampaign, "p1", "c1"); got.Status != cur.Status || got.Version != cur.Version {
		t.Fatalf("failed Update changed memory: %+v", got)
	}
	if _, err := s.AppendEvent(ctx, "p1", "c1", "state", map[string]string{"x": "y"}); err == nil {
		t.Fatal("persist failure not reported on AppendEvent")
	}
	if evs, _ := s.Events(ctx, "p1", "c1", 0, 0); len(evs) != 0 {
		t.Fatalf("failed AppendEvent left %d events", len(evs))
	}
	ob, _ := NewRecord(KindOutbox, "p1", "obx-x", map[string]string{})
	if _, err := s.Commit(ctx, Batch{Update: &upd, ExpectVersion: cur.Version, Puts: []Record{ob},
		Events: []EventInput{{Project: "p1", Campaign: "c1", Type: "state", Data: map[string]string{}}}}); err == nil {
		t.Fatal("persist failure not reported on Commit")
	}
	if got, _ := s.Get(ctx, KindCampaign, "p1", "c1"); got.Status != cur.Status || got.Version != cur.Version {
		t.Fatalf("failed Commit changed memory: %+v", got)
	}
	if _, err := s.Get(ctx, KindOutbox, "p1", "obx-x"); !IsNotFound(err) {
		t.Fatalf("failed Commit left the insert: %v", err)
	}
	if evs, _ := s.Events(ctx, "p1", "c1", 0, 0); len(evs) != 0 {
		t.Fatalf("failed Commit left %d events", len(evs))
	}
	if err := s.Delete(ctx, KindCampaign, "p1", "c1"); err == nil {
		t.Fatal("persist failure not reported on Delete")
	}
	if _, err := s.Get(ctx, KindCampaign, "p1", "c1"); err != nil {
		t.Fatalf("failed Delete removed the record: %v", err)
	}
	// Once the disk recovers, the next write persists the consistent state.
	if err := os.Remove(p + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, r); err != nil {
		t.Fatal(err)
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
	_, _ = s.pool.Exec(ctx, "TRUNCATE campaign_events, campaigns, audit_events, outbox CASCADE; DELETE FROM projects WHERE id IN ('p1','p2')")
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

// RL-NFR-09, RL-NFR-10: a lock failure that is not contention (no lock support on the filesystem,
// a network share) is not reported as "in use by another rolloutlab process".
func TestMemStoreLockFailureIsNotReportedAsContention(t *testing.T) {
	orig := lockFn
	t.Cleanup(func() { lockFn = orig })
	lockFn = func(*os.File) error { return errors.New("locking not supported") }
	_, err := NewMemStore(filepath.Join(t.TempDir(), "state.json"))
	if err == nil {
		t.Fatal("unlockable data dir opened without the single-process lock")
	}
	if domain.CodeOf(err) == domain.CodeConflict || strings.Contains(err.Error(), "in use by another") {
		t.Fatalf("non-contention lock failure reported as contention: %v", err)
	}
}
