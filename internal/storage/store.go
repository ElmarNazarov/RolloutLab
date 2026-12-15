// Package storage provides durable, project-scoped metadata storage (memory/file for local
// personal mode, PostgreSQL for team mode) and a content-addressed artifact store (CAS).
//
// Every read is project-scoped: an object of another project is indistinguishable from an
// unknown one (domain.ErrNotFound). Updates use optimistic versions (compare-and-swap).
package storage

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Kind names a record type; each maps to its own metadata table (§7).
type Kind string

const (
	KindProject         Kind = "projects"
	KindMembership      Kind = "membership"
	KindPrincipal       Kind = "service_principals"
	KindPolicy          Kind = "policies"
	KindIntegration     Kind = "integration_refs"
	KindApproval        Kind = "approvals"
	KindSourceRevision  Kind = "source_revisions"
	KindInventory       Kind = "inventories"
	KindContract        Kind = "contract_versions"
	KindRegistry        Kind = "registries"
	KindRelease         Kind = "release_specs"
	KindGraph           Kind = "graph_artifacts"
	KindCandidate       Kind = "candidates"
	KindCampaign        Kind = "campaigns"
	KindCandidateRun    Kind = "candidate_runs"
	KindTransition      Kind = "transition_attempts"
	KindInvariantResult Kind = "invariant_results"
	KindRecoveryTrial   Kind = "recovery_trials"
	KindCounterexample  Kind = "counterexamples"
	KindBundle          Kind = "plan_bundles"
	KindArtifact        Kind = "artifact_refs"
	KindLease           Kind = "worker_leases"
	KindQuota           Kind = "quota_usage"
	KindOutbox          Kind = "outbox"
	KindWebhookReceipt  Kind = "webhook_receipts"
	KindAudit           Kind = "audit_events"
	KindPlugin          Kind = "plugins"
)

// AllKinds lists every table-backed kind.
var AllKinds = []Kind{
	KindProject, KindMembership, KindPrincipal, KindPolicy, KindIntegration, KindApproval,
	KindSourceRevision, KindInventory, KindContract, KindRegistry, KindRelease, KindGraph, KindCandidate,
	KindCampaign, KindCandidateRun, KindTransition, KindInvariantResult, KindRecoveryTrial,
	KindCounterexample, KindBundle, KindArtifact, KindLease, KindQuota, KindOutbox,
	KindWebhookReceipt, KindAudit, KindPlugin,
}

// GlobalProject scopes records that are not owned by a project (principals, plugins).
const GlobalProject = "_global"

// Record is a typed metadata row. Doc holds the JSON document; indexed fields are explicit.
type Record struct {
	Kind      Kind            `json:"kind"`
	ID        string          `json:"id"`
	Project   string          `json:"project"`
	Status    string          `json:"status,omitempty"`
	Key       string          `json:"key,omitempty"`  // unique within (kind, project) when non-empty
	Hash      string          `json:"hash,omitempty"` // content digest / token hash
	Parent    string          `json:"parent,omitempty"`
	Version   int64           `json:"version"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
	ExpiresAt *time.Time      `json:"expiresAt,omitempty"`
	Doc       json.RawMessage `json:"doc"`
}

// Decode unmarshals the document.
func (r Record) Decode(v any) error { return json.Unmarshal(r.Doc, v) }

// NewRecord builds a record with an encoded document.
func NewRecord(kind Kind, project, id string, doc any) (Record, error) {
	b, err := json.Marshal(doc)
	if err != nil {
		return Record{}, err
	}
	now := domain.Now()
	return Record{Kind: kind, ID: id, Project: project, CreatedAt: now, UpdatedAt: now, Doc: b}, nil
}

// ListQuery filters a project-scoped listing. Ordering is deterministic: CreatedAt, then ID.
type ListQuery struct {
	Status string
	Parent string
	Hash   string
	Cursor string // opaque
	Limit  int
}

// Event is an ordered per-campaign event (SSE source).
type Event struct {
	Campaign string          `json:"campaign"`
	Project  string          `json:"project"`
	Seq      int64           `json:"seq"`
	Type     string          `json:"type"`
	Data     json.RawMessage `json:"data"`
	At       time.Time       `json:"at"`
}

// Batch is one atomic metadata write (Store.Commit): a state change together with the events and
// outbox rows it implies, so a crash can never leave one without the other (RL-NFR-09).
type Batch struct {
	// Update, when set, replaces a record if its stored version equals ExpectVersion.
	Update        *Record
	ExpectVersion int64
	// Puts are inserted; a duplicate (kind, id) or (kind, project, key) rejects the batch.
	Puts []Record
	// Events are appended to their campaigns' ordered event streams.
	Events []EventInput
}

// EventInput is a campaign event to append in a Batch.
type EventInput struct {
	Project  string
	Campaign string
	Type     string
	Data     any
}

var (
	// ErrConflict signals a duplicate key/ID or a lost compare-and-swap.
	ErrConflict = &domain.Error{Code: domain.CodeConflict, Message: "conflict"}
)

// IsNotFound reports whether err is a not-found error.
func IsNotFound(err error) bool { return domain.CodeOf(err) == domain.CodeNotFound }

// IsConflict reports whether err is a conflict.
func IsConflict(err error) bool {
	return errors.Is(err, ErrConflict) || domain.CodeOf(err) == domain.CodeConflict
}

// RedactedEvent is the data of an event whose campaign artifacts were deleted (RL-FR-34).
var RedactedEvent = []byte(`{"redacted":true}`)

// Store is the metadata store contract shared by all implementations.
type Store interface {
	// Put inserts a new record; ErrConflict if (kind, id) or (kind, project, key) exists.
	Put(ctx context.Context, r Record) error
	// Update replaces a record if its stored version equals expectVersion; bumps Version.
	Update(ctx context.Context, r Record, expectVersion int64) (Record, error)
	Get(ctx context.Context, kind Kind, project, id string) (Record, error)
	GetByKey(ctx context.Context, kind Kind, project, key string) (Record, error)
	// GetGlobalByHash looks up a record by hash across projects (token authentication only).
	GetGlobalByHash(ctx context.Context, kind Kind, hash string) (Record, error)
	List(ctx context.Context, kind Kind, project string, q ListQuery) ([]Record, string, error)
	Delete(ctx context.Context, kind Kind, project, id string) error
	AppendEvent(ctx context.Context, project, campaign, typ string, data any) (int64, error)
	Events(ctx context.Context, project, campaign string, afterSeq int64, limit int) ([]Event, error)
	// RedactEvents replaces the data of every event of a campaign with RedactedEvent, keeping the
	// sequence and type so followers stay consistent (artifact deletion, RL-FR-34). It returns the
	// number of events redacted.
	RedactEvents(ctx context.Context, project, campaign string) (int, error)
	// Commit applies a batch atomically (RL-NFR-09): an optional compare-and-swap update, inserts and
	// campaign events either all take effect or none does. A lost compare-and-swap or a duplicate
	// id/key among the inserts rejects the whole batch with ErrConflict.
	Commit(ctx context.Context, b Batch) (Record, error)
	// ListAllProjects returns all projects (operator/reaper use only).
	ListAllProjects(ctx context.Context) ([]Record, error)
	Close() error
}
