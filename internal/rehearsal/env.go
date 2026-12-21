package rehearsal

import (
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/fixtures"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// EnvInput assembles a rehearsal environment from a resolved release.
type EnvInput struct {
	Registry  *releases.Registry
	Spec      releases.ReleaseSpec
	Inventory *inventory.Inventory
	Runtime   lab.Runtime
	// Images maps topology image names to immutable digest references.
	Images map[string]string
	// Approved restricts invariants to the approved set (nil = all listed in the spec that are
	// declared, i.e. not AI-suggested).
	Approved     map[string]bool
	LeaseSeconds int
}

// Excluded lists inputs left out of the rehearsal and why.
type Excluded struct {
	Ref    string `json:"ref"`
	Reason string `json:"reason"`
}

func NewEnv(in EnvInput) (*Env, []Excluded, []string, error) {
	var excluded []Excluded
	w, ok := in.Registry.Workloads[in.Spec.WorkloadRef]
	if !ok {
		return nil, nil, nil, domain.E(domain.CodeInvalidInput, "workload %s not found", in.Spec.WorkloadRef)
	}
	var invs []releases.Invariant
	for _, id := range in.Spec.Invariants {
		inv, ok := in.Registry.Invariants[id]
		switch {
		case !ok:
			excluded = append(excluded, Excluded{id, "not found in registry"})
		case in.Approved != nil && !in.Approved[id]:
			excluded = append(excluded, Excluded{id, "not approved"})
		case in.Approved == nil && inv.Source.Kind == "ai-suggested":
			excluded = append(excluded, Excluded{id, "AI-suggested invariant awaiting reviewer approval"})
		default:
			invs = append(invs, inv)
		}
	}
	m, notes, err := lab.Build("template", in.Spec.Project, in.Inventory, in.Images, in.LeaseSeconds)
	if err != nil {
		return nil, nil, nil, err
	}
	attachPinnedVolumes(&m, in.Registry)
	// Delay fault targets start behind a lab-owned delay proxy (RL-FR-19), and so do stall targets on
	// a runtime that stalls in the proxy (the kube lab, RL-FR-35).
	notes = append(notes, frontProxyTargets(&m, w.Faults, lab.StallsThroughProxy(in.Runtime))...)
	if in.Spec.Runtime == "compose-pg-rabbitmq" && !hasEngine(m, lab.EngineRabbitMQ) {
		// The profile promises a broker; without one, event delivery was never rehearsed (RL-FR-16).
		notes = append(notes, lab.UnknownNotePrefix+"out-of-scope broker rabbitmq: runtime compose-pg-rabbitmq but the topology declares no RabbitMQ broker; events are not delivered in the lab")
	}
	// The database profile that runs must be certified and the one the project and the runtime
	// profile name; otherwise the lab notes it as UNKNOWN coverage (RL-FR-11, RL-NFR-16).
	notes = append(notes, lab.DatabaseNotes(in.Inventory, in.Registry.Project.Database)...)
	notes = append(notes, runtimeDatabaseNotes(in.Spec.Runtime, m)...)
	if in.Spec.Runtime == "compose-pg-kafka" && !hasEngine(m, lab.EngineKafka) {
		notes = append(notes, lab.UnknownNotePrefix+"out-of-scope broker kafka: runtime compose-pg-kafka but the topology declares no apache/kafka broker; events are not delivered in the lab")
	}
	corpora, err := loadCorpora(in.Registry, in.Inventory)
	if err != nil {
		return nil, nil, nil, err
	}
	env := &Env{Runtime: in.Runtime, Registry: in.Registry, Spec: in.Spec, Inventory: in.Inventory, Manifest: m,
		Workload: &w, Invariants: invs, Seed: in.Spec.Seed, Images: in.Images, Corpora: corpora}
	if db := in.Registry.Project.Database; db != nil {
		if db.Baseline != "" {
			f, err := in.Registry.ReadFile(db.Baseline)
			if err != nil {
				return nil, nil, nil, err
			}
			env.Baseline = string(f.Data)
		}
		if db.FixtureProfile != "" {
			f, err := in.Registry.ReadFile(db.FixtureProfile)
			if err != nil {
				return nil, nil, nil, err
			}
			p, err := fixtures.Parse(f.Data)
			if err != nil {
				return nil, nil, nil, err
			}
			rows := 0
			if w.Fixture != nil {
				rows = w.Fixture.Rows
			}
			g, err := fixtures.Generate(p, in.Spec.Seed, rows)
			if err != nil {
				return nil, nil, nil, err
			}
			fixtures.EnsureEdgeClasses(p, g)
			env.FixtureSQL = g.SQL
		}
	}
	return env, excluded, notes, nil
}

// attachPinnedVolumes gives every container that runs exactly a pinned image the VOLUME paths recorded
// with that pin; the kube lab cannot read image configuration and uses them (RL-FR-35).
func attachPinnedVolumes(m *lab.Manifest, reg *releases.Registry) {
	if reg == nil {
		return
	}
	for i := range m.Containers {
		c := &m.Containers[i]
		for _, im := range reg.Images {
			if !im.VolumesPinned || im.Digest == "" || c.ImageRef != im.Image || (c.Image != im.Digest && !strings.HasSuffix(c.Image, "@"+im.Digest)) {
				continue
			}
			c.ImageVolumes = append([]releases.PinnedVolume{}, im.Volumes...)
			c.ImageVolumesPinned = true
		}
	}
}

func hasEngine(m lab.Manifest, engine string) bool {
	for _, c := range m.Containers {
		if c.Engine == engine {
			return true
		}
	}
	return false
}
