package storage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"sync"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// MemStore is an in-process store. With a path it persists atomically to a JSON snapshot after
// every write (local personal mode); without a path it is purely in-memory (tests).
//
// A file-backed MemStore is single-process: versions and leases are only enforced in memory, so
// NewMemStore takes an exclusive OS lock on <path>.lock for the store's lifetime and a second
// process (or a second open) on the same data dir fails fast with CONFLICT (RL-NFR-09). Every
// write is committed to memory only after the snapshot is persisted.
type MemStore struct {
	mu     sync.RWMutex
	path   string
	lock   *os.File
	recs   map[Kind]map[string]Record // kind -> id -> record
	events map[string][]Event         // campaign -> events
}

type memSnapshot struct {
	Records []Record           `json:"records"`
	Events  map[string][]Event `json:"events"`
}

// NewMemStore creates a store; path "" disables persistence.
func NewMemStore(path string) (*MemStore, error) {
	s := &MemStore{path: path, recs: map[Kind]map[string]Record{}, events: map[string][]Event{}}
	for _, k := range AllKinds {
		s.recs[k] = map[string]Record{}
	}
	if path == "" {
		return s, nil
	}
	if err := s.acquire(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return s, nil
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	var snap memSnapshot
	if err := json.Unmarshal(b, &snap); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("corrupt state file %s: %w", path, err)
	}
	for _, r := range snap.Records {
		if s.recs[r.Kind] == nil {
			s.recs[r.Kind] = map[string]Record{}
		}
		s.recs[r.Kind][r.ID] = r
	}
	if snap.Events != nil {
		s.events = snap.Events
	}
	return s, nil
}

// lockFn takes the data-dir lock; a variable so tests can inject lock failures.
var lockFn = lockFile

// acquire takes the exclusive data-dir lock (see MemStore).
func (s *MemStore) acquire() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if err := lockFn(f); err != nil {
		_ = f.Close()
		if !lockContended(err) {
			// Not contention: the filesystem cannot provide the lock (e.g. no lock support, a
			// network share). Fail closed without blaming another process.
			return domain.E(domain.CodeInternal, "cannot lock data dir %s (%v); use a local filesystem that supports file locks",
				filepath.Dir(s.path), err)
		}
		return domain.E(domain.CodeConflict, "data dir %s is in use by another rolloutlab process (lock %s is held); "+
			"stop that process or send this command to the running server with --server", filepath.Dir(s.path), filepath.Base(s.path)+".lock")
	}
	s.lock = f
	return nil
}

func (s *MemStore) persist() error {
	if s.path == "" {
		return nil
	}
	snap := memSnapshot{Events: s.events}
	for _, k := range AllKinds {
		for _, r := range s.recs[k] {
			snap.Records = append(snap.Records, r)
		}
	}
	sort.Slice(snap.Records, func(i, j int) bool {
		if snap.Records[i].Kind != snap.Records[j].Kind {
			return snap.Records[i].Kind < snap.Records[j].Kind
		}
		return snap.Records[i].ID < snap.Records[j].ID
	})
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

func (s *MemStore) Put(_ context.Context, r Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.recs[r.Kind]
	if m == nil {
		return domain.E(domain.CodeInvalidInput, "unknown kind %s", r.Kind)
	}
	if _, ok := m[r.ID]; ok {
		return ErrConflict
	}
	if r.Key != "" {
		for _, x := range m {
			if x.Project == r.Project && x.Key == r.Key {
				return ErrConflict
			}
		}
	}
	if r.Version == 0 {
		r.Version = 1
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = domain.Now()
	}
	r.UpdatedAt = r.CreatedAt
	m[r.ID] = r
	if err := s.persist(); err != nil {
		delete(m, r.ID)
		return err
	}
	return nil
}

func (s *MemStore) Update(_ context.Context, r Record, expect int64) (Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.recs[r.Kind][r.ID]
	if !ok || cur.Project != r.Project {
		return Record{}, domain.ErrNotFound
	}
	if cur.Version != expect {
		return Record{}, ErrConflict
	}
	if r.Key != "" && r.Key != cur.Key {
		for _, x := range s.recs[r.Kind] {
			if x.ID != r.ID && x.Project == r.Project && x.Key == r.Key {
				return Record{}, ErrConflict
			}
		}
	}
	r.Version = cur.Version + 1
	r.CreatedAt = cur.CreatedAt
	r.UpdatedAt = domain.Now()
	s.recs[r.Kind][r.ID] = r
	if err := s.persist(); err != nil {
		s.recs[r.Kind][r.ID] = cur
		return Record{}, err
	}
	return r, nil
}

func (s *MemStore) Get(_ context.Context, kind Kind, project, id string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.recs[kind][id]
	if !ok || r.Project != project {
		return Record{}, domain.ErrNotFound
	}
	return r, nil
}

func (s *MemStore) GetByKey(_ context.Context, kind Kind, project, key string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.recs[kind] {
		if r.Project == project && r.Key == key && key != "" {
			return r, nil
		}
	}
	return Record{}, domain.ErrNotFound
}

func (s *MemStore) GetGlobalByHash(_ context.Context, kind Kind, hash string) (Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, r := range s.recs[kind] {
		if r.Hash == hash && hash != "" {
			return r, nil
		}
	}
	return Record{}, domain.ErrNotFound
}

// EncodeCursor / DecodeCursor implement opaque pagination over (createdAt, id).
func EncodeCursor(r Record) string {
	return base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(r.CreatedAt.UnixNano(), 10) + "|" + r.ID))
}

func decodeCursor(c string) (int64, string, error) {
	if c == "" {
		return 0, "", nil
	}
	b, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return 0, "", domain.E(domain.CodeInvalidInput, "invalid cursor")
	}
	var ts int64
	var id string
	for i := range b {
		if b[i] == '|' {
			ts, err = strconv.ParseInt(string(b[:i]), 10, 64)
			id = string(b[i+1:])
			break
		}
	}
	if err != nil || id == "" {
		return 0, "", domain.E(domain.CodeInvalidInput, "invalid cursor")
	}
	return ts, id, nil
}

func clampLimit(n int) int {
	if n <= 0 || n > 500 {
		return 100
	}
	return n
}

func (s *MemStore) List(_ context.Context, kind Kind, project string, q ListQuery) ([]Record, string, error) {
	ts, cid, err := decodeCursor(q.Cursor)
	if err != nil {
		return nil, "", err
	}
	s.mu.RLock()
	var out []Record
	for _, r := range s.recs[kind] {
		if r.Project != project || (q.Status != "" && r.Status != q.Status) || (q.Parent != "" && r.Parent != q.Parent) || (q.Hash != "" && r.Hash != q.Hash) {
			continue
		}
		out = append(out, r)
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		return out[i].ID < out[j].ID
	})
	if q.Cursor != "" {
		k := 0
		for k < len(out) && (out[k].CreatedAt.UnixNano() < ts || (out[k].CreatedAt.UnixNano() == ts && out[k].ID <= cid)) {
			k++
		}
		out = out[k:]
	}
	limit := clampLimit(q.Limit)
	next := ""
	if len(out) > limit {
		out = out[:limit]
		next = EncodeCursor(out[limit-1])
	}
	return out, next, nil
}

func (s *MemStore) Delete(_ context.Context, kind Kind, project, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.recs[kind][id]
	if !ok || r.Project != project {
		return domain.ErrNotFound
	}
	delete(s.recs[kind], id)
	if err := s.persist(); err != nil {
		s.recs[kind][id] = r
		return err
	}
	return nil
}

func (s *MemStore) RedactEvents(_ context.Context, project, campaign string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := s.events[campaign]
	next := make([]Event, len(prev))
	n := 0
	for i, e := range prev {
		if e.Project == project && string(e.Data) != string(RedactedEvent) {
			e.Data = append([]byte(nil), RedactedEvent...)
			n++
		}
		next[i] = e
	}
	if n == 0 {
		return 0, nil
	}
	s.events[campaign] = next
	if err := s.persist(); err != nil {
		s.events[campaign] = prev
		return 0, err
	}
	return n, nil
}

func (s *MemStore) AppendEvent(_ context.Context, project, campaign, typ string, data any) (int64, error) {
	b, err := json.Marshal(data)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, had := s.events[campaign]
	seq := int64(len(prev) + 1)
	s.events[campaign] = append(prev[:len(prev):len(prev)], Event{Campaign: campaign, Project: project, Seq: seq, Type: typ, Data: b, At: domain.Now()})
	if err := s.persist(); err != nil {
		if had {
			s.events[campaign] = prev
		} else {
			delete(s.events, campaign)
		}
		return 0, err
	}
	return seq, nil
}

// Commit applies the batch under one lock and one snapshot write; on any failure the in-memory
// state is restored exactly (RL-NFR-09).
func (s *MemStore) Commit(_ context.Context, b Batch) (Record, error) {
	evData := make([][]byte, len(b.Events))
	for i, ev := range b.Events {
		d, err := json.Marshal(ev.Data)
		if err != nil {
			return Record{}, err
		}
		evData[i] = d
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	type saved struct {
		kind Kind
		id   string
		rec  Record
		had  bool
	}
	var undo []saved
	evUndo := map[string][]Event{}
	evHad := map[string]bool{}
	rollback := func() {
		for i := len(undo) - 1; i >= 0; i-- {
			u := undo[i]
			if u.had {
				s.recs[u.kind][u.id] = u.rec
			} else {
				delete(s.recs[u.kind], u.id)
			}
		}
		for c, prev := range evUndo {
			if evHad[c] {
				s.events[c] = prev
			} else {
				delete(s.events, c)
			}
		}
	}
	remember := func(kind Kind, id string) {
		cur, had := s.recs[kind][id]
		undo = append(undo, saved{kind: kind, id: id, rec: cur, had: had})
	}
	var out Record
	if b.Update != nil {
		r := *b.Update
		cur, ok := s.recs[r.Kind][r.ID]
		if !ok || cur.Project != r.Project {
			return Record{}, domain.ErrNotFound
		}
		if cur.Version != b.ExpectVersion {
			return Record{}, ErrConflict
		}
		if r.Key != "" && r.Key != cur.Key {
			for _, x := range s.recs[r.Kind] {
				if x.ID != r.ID && x.Project == r.Project && x.Key == r.Key {
					return Record{}, ErrConflict
				}
			}
		}
		r.Version = cur.Version + 1
		r.CreatedAt = cur.CreatedAt
		r.UpdatedAt = domain.Now()
		remember(r.Kind, r.ID)
		s.recs[r.Kind][r.ID] = r
		out = r
	}
	for _, r := range b.Puts {
		m := s.recs[r.Kind]
		if m == nil {
			rollback()
			return Record{}, domain.E(domain.CodeInvalidInput, "unknown kind %s", r.Kind)
		}
		dup := false
		if _, ok := m[r.ID]; ok {
			dup = true
		}
		if r.Key != "" {
			for _, x := range m {
				if x.Project == r.Project && x.Key == r.Key {
					dup = true
				}
			}
		}
		if dup {
			rollback()
			return Record{}, ErrConflict
		}
		if r.Version == 0 {
			r.Version = 1
		}
		if r.CreatedAt.IsZero() {
			r.CreatedAt = domain.Now()
		}
		r.UpdatedAt = r.CreatedAt
		remember(r.Kind, r.ID)
		m[r.ID] = r
	}
	for i, ev := range b.Events {
		prev, had := s.events[ev.Campaign]
		if _, seen := evUndo[ev.Campaign]; !seen {
			evUndo[ev.Campaign], evHad[ev.Campaign] = prev, had
		}
		seq := int64(len(prev) + 1)
		s.events[ev.Campaign] = append(prev[:len(prev):len(prev)], Event{Campaign: ev.Campaign, Project: ev.Project, Seq: seq, Type: ev.Type, Data: evData[i], At: domain.Now()})
	}
	if err := s.persist(); err != nil {
		rollback()
		return Record{}, err
	}
	return out, nil
}

func (s *MemStore) Events(_ context.Context, project, campaign string, after int64, limit int) ([]Event, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Event
	for _, e := range s.events[campaign] {
		if e.Project == project && e.Seq > after {
			out = append(out, e)
			if limit > 0 && len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (s *MemStore) ListAllProjects(_ context.Context) ([]Record, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []Record
	for _, r := range s.recs[KindProject] {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

// Close releases the data-dir lock; the store must not be used afterwards.
func (s *MemStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return nil
	}
	err := s.lock.Close() // closing the descriptor/handle releases the OS lock
	s.lock = nil
	return err
}
