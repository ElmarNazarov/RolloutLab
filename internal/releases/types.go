package releases

import (
	"encoding/json"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
)

// Revision pins one side of a release.
type Revision struct {
	Commit         string `json:"commit"`
	ImageDigestRef string `json:"imageDigestRef"`
	SourceRef      string `json:"sourceRef,omitempty"`
}

type MigrationRef struct {
	ID                string `json:"id"`
	Phase             string `json:"phase"`
	ApprovedRecipeRef string `json:"approvedRecipeRef"`
	// DependsOn is a pointer so that "absent" (nil: after the previous migration in declaration
	// order) and an explicit empty list ("no dependencies") survive a JSON round-trip (RL-FR-07).
	DependsOn *[]string `json:"dependsOn,omitempty"`
}

type FlagSpec struct {
	Name             string   `json:"name"`
	Initial          bool     `json:"initial"`
	Target           bool     `json:"target"`
	Requires         []string `json:"requires,omitempty"`
	RequiresVersions []string `json:"requiresVersions,omitempty"`
}

type BudgetSpec struct {
	MaxPlans         int `json:"maxPlans"`
	MaxStates        int `json:"maxStates"`
	MaxTransitions   int `json:"maxTransitions,omitempty"`
	MaxWallSeconds   int `json:"maxWallSeconds"`
	ParallelLabs     int `json:"parallelLabs"`
	MaxCandidateRuns int `json:"maxCandidateRuns,omitempty"`
	SolverTimeoutMs  int `json:"solverTimeoutMs,omitempty"`
}

type CandidateSpec struct {
	ID      string   `json:"id"`
	Actions []string `json:"actions"`
}

type RecoverySpec struct {
	RequireRollbackBeforeBarrier bool  `json:"requireRollbackBeforeBarrier,omitempty"`
	AllowForwardOnly             bool  `json:"allowForwardOnly,omitempty"`
	Checkpoints                  []int `json:"checkpoints,omitempty"`
}

// ReleaseSpec v1 (schemas/release/release-spec.v1.schema.json).
type ReleaseSpec struct {
	APIVersion  string          `json:"apiVersion"`
	Kind        string          `json:"kind,omitempty"`
	Project     string          `json:"project"`
	Old         Revision        `json:"old"`
	New         Revision        `json:"new"`
	TopologyRef string          `json:"topologyRef,omitempty"`
	Runtime     string          `json:"runtime"`
	Services    []string        `json:"services"`
	Migrations  []MigrationRef  `json:"migrations,omitempty"`
	Flags       []FlagSpec      `json:"flags,omitempty"`
	Contracts   []string        `json:"contracts,omitempty"`
	WorkloadRef string          `json:"workloadRef"`
	Invariants  []string        `json:"invariants"`
	PolicyRef   string          `json:"policyRef"`
	Budget      BudgetSpec      `json:"budget"`
	Seed        int64           `json:"seed"`
	Candidates  []CandidateSpec `json:"candidates,omitempty"`
	Recovery    *RecoverySpec   `json:"recovery,omitempty"`
}

type Approval struct {
	By string `json:"by"`
	At string `json:"at"`
}

type SourceDecl struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Path string `json:"path"`
}

type ImageBuild struct {
	Context    string `json:"context"`
	Dockerfile string `json:"dockerfile,omitempty"`
}

type ImageDecl struct {
	Ref    string      `json:"ref"`
	Image  string      `json:"image"`
	Digest string      `json:"digest,omitempty"`
	Build  *ImageBuild `json:"build,omitempty"`
	// Volumes are the image's VOLUME paths recorded with its pin (rolloutlab.lock.json); only
	// VolumesPinned says they were recorded (an empty list then means none). The Kubernetes lab
	// cannot read image configuration, so it takes them from here (RL-FR-35).
	Volumes       []PinnedVolume `json:"volumes,omitempty"`
	VolumesPinned bool           `json:"volumesPinned,omitempty"`
}

// PinnedVolume is one VOLUME of a pinned image and whether the image ships content under it (the
// lab mounts an empty size-capped directory there, which hides that content; RL-FR-11, RL-FR-35).
type PinnedVolume struct {
	Path         string `json:"path"`
	ShipsContent bool   `json:"shipsContent,omitempty"`
}

type OldNew struct {
	Old string `json:"old"`
	New string `json:"new"`
}

type DependencyDecl struct {
	From      string              `json:"from"`
	To        string              `json:"to"`
	Kind      domain.EvidenceKind `json:"kind"`
	Reference string              `json:"reference,omitempty"`
}

type TopologyDecl struct {
	ID           string            `json:"id"`
	Compose      *OldNew           `json:"compose,omitempty"`
	Kubernetes   *OldNew           `json:"kubernetes,omitempty"`
	SourcePaths  map[string]OldNew `json:"sourcePaths,omitempty"`
	Dependencies []DependencyDecl  `json:"dependencies,omitempty"`
}

type DatabaseDecl struct {
	Engine         string `json:"engine"`
	Version        string `json:"version"`
	Baseline       string `json:"baseline,omitempty"`
	FixtureProfile string `json:"fixtureProfile,omitempty"`
}

type BackfillDecl struct {
	Table     string            `json:"table"`
	Set       map[string]string `json:"set"`
	Key       string            `json:"key"`
	BatchSize int               `json:"batchSize,omitempty"`
	// NullFallback: literal used when the source column is NULL (legacy edge class).
	NullFallback map[string]string `json:"nullFallback,omitempty"`
}

type RecipeDecl struct {
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	File          string `json:"file,omitempty"`
	Transactional *bool  `json:"transactional,omitempty"`
	Reversible    string `json:"reversible,omitempty"`
	Revision      string `json:"revision,omitempty"`
	// Runner names the image (an images[].ref) that runs an alembic or flyway recipe in the lab
	// (RL-FR-13). The image is digest-pinned like every other release image.
	Runner   string        `json:"runner,omitempty"`
	Backfill *BackfillDecl `json:"backfill,omitempty"`
	Approval *Approval     `json:"approval,omitempty"`
}

// ProjectFile is rolloutlab.yaml (schemas/release/project.v1.schema.json).
type ProjectFile struct {
	APIVersion  string        `json:"apiVersion"`
	Kind        string        `json:"kind"`
	ID          string        `json:"id"`
	Description string        `json:"description,omitempty"`
	Sources     []SourceDecl  `json:"sources,omitempty"`
	Images      []ImageDecl   `json:"images"`
	Topology    TopologyDecl  `json:"topology"`
	Database    *DatabaseDecl `json:"database,omitempty"`
	Recipes     []RecipeDecl  `json:"recipes,omitempty"`
	Contracts   []string      `json:"contracts,omitempty"`
	Workloads   []string      `json:"workloads,omitempty"`
	Invariants  []string      `json:"invariants,omitempty"`
	Policies    []string      `json:"policies,omitempty"`
	Releases    []string      `json:"releases,omitempty"`
	Plugins     []PluginPin   `json:"plugins,omitempty"`
}

type DBContract struct {
	Requires    []string `json:"requires,omitempty"`
	Forbids     []string `json:"forbids,omitempty"`
	Invalidates []string `json:"invalidates,omitempty"`
}

type ChannelContract struct {
	Channel           string   `json:"channel"`
	Writes            string   `json:"writes,omitempty"`
	Reads             []string `json:"reads,omitempty"`
	DuplicatesAllowed bool     `json:"duplicatesAllowed,omitempty"`
	OutOfOrderAllowed bool     `json:"outOfOrderAllowed,omitempty"`
	// Event channel topology and payload encoding (RL-FR-16).
	Encoding      string          `json:"encoding,omitempty"`
	AvroSchema    json.RawMessage `json:"avroSchema,omitempty"`
	Exchange      *ExchangeDecl   `json:"exchange,omitempty"`
	RoutingKey    string          `json:"routingKey,omitempty"`
	Queue         string          `json:"queue,omitempty"`
	BindingKey    string          `json:"bindingKey,omitempty"`
	ConsumerGroup string          `json:"consumerGroup,omitempty"`
	Partitions    int             `json:"partitions,omitempty"`
	KeyField      string          `json:"keyField,omitempty"`
	Corpus        string          `json:"corpus,omitempty"`
	// Cache key convention, flag storage and old-shape seed entries (RL-FR-17).
	KeyPattern string      `json:"keyPattern,omitempty"`
	Flags      bool        `json:"flags,omitempty"`
	Seed       []CacheSeed `json:"seed,omitempty"`
}

// ExchangeDecl is the RabbitMQ exchange an event channel is published to (RL-FR-16).
type ExchangeDecl struct {
	Name string `json:"name"`
	Type string `json:"type"` // direct|topic|fanout
}

// CacheSeed is one cache entry of the shape a cache contract writes (RL-FR-17). Value is a string
// or a JSON object (stored JSON-encoded).
type CacheSeed struct {
	Key   string `json:"key"`
	Value any    `json:"value"`
}

type Route struct {
	Method             string   `json:"method"`
	Path               string   `json:"path"`
	RequiredFields     []string `json:"requiredFields,omitempty"`
	ResponseFields     []string `json:"responseFields,omitempty"`
	ExpectedRejections []int    `json:"expectedRejections,omitempty"`
}

type APIContract struct {
	Routes []Route `json:"routes,omitempty"`
}

// ContractSource names a foreign-format contract document imported by a contract-adapter plugin.
type ContractSource struct {
	Format  string `json:"format"`
	File    string `json:"file"`
	Channel string `json:"channel,omitempty"`
	// Root is the import root of a proto source (grpc contracts): imports name files below it.
	Root string `json:"root,omitempty"`
}

// Contract v1.
type Contract struct {
	APIVersion     string           `json:"apiVersion"`
	Kind           string           `json:"kind"`
	ID             string           `json:"id"`
	ContractKind   string           `json:"contractKind"`
	Owner          string           `json:"owner,omitempty"`
	Version        string           `json:"version"`
	Service        string           `json:"service"`
	ServiceVersion string           `json:"serviceVersion"`
	SchemaRef      string           `json:"schemaRef,omitempty"`
	Source         *ContractSource  `json:"source,omitempty"`
	DB             *DBContract      `json:"db,omitempty"`
	Event          *ChannelContract `json:"event,omitempty"`
	Cache          *ChannelContract `json:"cache,omitempty"`
	API            *APIContract     `json:"api,omitempty"`
	// GRPC is the wire model the built-in importer derives from source (RL-FR-15); never inline.
	GRPC       *grpcwire.Contract `json:"grpc,omitempty"`
	Provenance domain.Provenance  `json:"provenance"`
	Approval   *Approval          `json:"approval,omitempty"`
}

// Invariant v1.
type Invariant struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Version    int    `json:"version"`
	Domain     string `json:"domain"`
	Source     struct {
		Kind      string `json:"kind"`
		Reference string `json:"reference,omitempty"`
	} `json:"source"`
	Observation  string `json:"observation"`
	Precondition *struct {
		Phases     []string `json:"phases,omitempty"`
		MinActions int      `json:"minActions,omitempty"`
	} `json:"precondition,omitempty"`
	Expect    map[string]map[string]any `json:"expect"`
	Tolerance *struct {
		WindowSeconds int `json:"windowSeconds,omitempty"`
	} `json:"tolerance,omitempty"`
	Approval *Approval `json:"approval,omitempty"`
}

type WorkloadAck struct {
	IDField string   `json:"idField"`
	Table   string   `json:"table,omitempty"`
	Fields  []string `json:"fields,omitempty"`
}

type WorkloadAction struct {
	ID                string            `json:"id"`
	Kind              string            `json:"kind"`
	Weight            int               `json:"weight,omitempty"`
	Method            string            `json:"method,omitempty"`
	Path              string            `json:"path,omitempty"`
	Body              map[string]string `json:"body,omitempty"`
	Channel           string            `json:"channel,omitempty"`
	EventClass        string            `json:"eventClass,omitempty"`
	Payload           map[string]string `json:"payload,omitempty"`
	Query             string            `json:"query,omitempty"`
	ExpectStatus      []int             `json:"expectStatus,omitempty"`
	IntentionalReject []int             `json:"intentionalReject,omitempty"`
	Ack               *WorkloadAck      `json:"ack,omitempty"`
	Compare           []string          `json:"compare,omitempty"`
	// RPC, Caller, ExpectCodes and IntentionalCodes describe a unary gRPC call (kind grpc,
	// RL-FR-15): the method, the contract version the simulated caller is built against (old by
	// default) and the expected and intentionally rejected gRPC status codes (default [0]).
	RPC              string `json:"rpc,omitempty"`
	Caller           string `json:"caller,omitempty"`
	ExpectCodes      []int  `json:"expectCodes,omitempty"`
	IntentionalCodes []int  `json:"intentionalCodes,omitempty"`
}

type WorkloadActor struct {
	ID         string           `json:"id"`
	Target     string           `json:"target"`
	PerVersion bool             `json:"perVersion,omitempty"`
	Actions    []WorkloadAction `json:"actions"`
}

type WorkloadSchedule struct {
	PerStep              int     `json:"perStep"`
	Warmup               int     `json:"warmup,omitempty"`
	MaxRPS               float64 `json:"maxRps,omitempty"`
	Concurrency          int     `json:"concurrency,omitempty"`
	MinActionsPerVersion int     `json:"minActionsPerVersion,omitempty"`
}

type FaultSpec struct {
	ID           string `json:"id"`
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	AtStep       int    `json:"atStep,omitempty"`
	DurationMs   int    `json:"durationMs,omitempty"`
	AfterBatches int    `json:"afterBatches,omitempty"`
	// LatencyMs and JitterMs are the latency a delay fault adds per direction (RL-FR-19).
	LatencyMs int `json:"latencyMs,omitempty"`
	JitterMs  int `json:"jitterMs,omitempty"`
}

// Workload v1.
type Workload struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Seed       int64  `json:"seed"`
	Fixture    *struct {
		Rows    int    `json:"rows,omitempty"`
		Profile string `json:"profile,omitempty"`
	} `json:"fixture,omitempty"`
	Actors   []WorkloadActor  `json:"actors"`
	Schedule WorkloadSchedule `json:"schedule"`
	Faults   []FaultSpec      `json:"faults,omitempty"`
	Approval *Approval        `json:"approval,omitempty"`
}
