// Package compiler turns a resolved release + inventory into the canonical transition IR and runs
// the isolated Rust planner over it (RL-FR-07/08/09). The planner is a pure JSON-in/JSON-out
// process: fixed argv, cleared environment, deadline, bounded output.
package compiler

import (
	"fmt"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const IRVersion = "rolloutlab.io/ir/v1"

// Version labels used in the IR for the two revisions.
const (
	OldLabel = "old"
	NewLabel = "new"
)

type Provenance struct {
	Kind      string `json:"kind"`
	Reference string `json:"reference"`
}

type VersionSpec struct {
	Requires    []string            `json:"requires"`
	Forbids     []string            `json:"forbids"`
	Invalidates []string            `json:"invalidates"`
	Writes      map[string]string   `json:"writes"`
	Reads       map[string][]string `json:"reads"`
	Provenance  []Provenance        `json:"provenance"`
}

type Service struct {
	Name           string                 `json:"name"`
	Kind           string                 `json:"kind"`
	OldVersion     string                 `json:"oldVersion"`
	NewVersion     string                 `json:"newVersion"`
	Replicas       int                    `json:"replicas"`
	MaxUnavailable int                    `json:"maxUnavailable"`
	MaxSurge       int                    `json:"maxSurge"`
	Versions       map[string]VersionSpec `json:"versions"`
}

type Migration struct {
	ID      string   `json:"id"`
	Phase   string   `json:"phase"`
	Adds    []string `json:"adds"`
	Removes []string `json:"removes"`
	// DependsOn is a pointer so that "absent" (nil: the planner orders it after the previous
	// migration) and "explicitly no dependencies" (&[]string{}: serialized as []) stay distinct.
	DependsOn *[]string `json:"dependsOn,omitempty"`
	// Irreversible marks the migration as an irreversible barrier (RL-FR-26); see irreversible().
	Irreversible  *bool        `json:"irreversible,omitempty"`
	Transactional bool         `json:"transactional"`
	Provenance    []Provenance `json:"provenance"`
}

type VersionRef struct {
	Service string `json:"service"`
	Version string `json:"version"`
}

type Flag struct {
	Name             string       `json:"name"`
	Initial          bool         `json:"initial"`
	Target           bool         `json:"target"`
	Requires         []string     `json:"requires"`
	RequiresVersions []VersionRef `json:"requiresVersions"`
}

type Channel struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	Initial []string `json:"initial"`
}

type Unknown struct {
	Subject string `json:"subject"`
	Reason  string `json:"reason"`
}

type InvariantRef struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
}

type Model struct {
	Services        []Service      `json:"services"`
	Migrations      []Migration    `json:"migrations"`
	Flags           []Flag         `json:"flags"`
	Channels        []Channel      `json:"channels"`
	InitialFeatures []string       `json:"initialFeatures"`
	Unknowns        []Unknown      `json:"unknowns"`
	Invariants      []InvariantRef `json:"invariants"`
}

type Constraints struct {
	OrderBefore                  [][2]string `json:"orderBefore"`
	Forbid                       []string    `json:"forbid"`
	RequireRollbackBeforeBarrier bool        `json:"requireRollbackBeforeBarrier"`
}

type Budget struct {
	MaxStates         int `json:"maxStates"`
	MaxPlans          int `json:"maxPlans"`
	MaxTransitions    int `json:"maxTransitions"`
	SolverTimeoutMs   int `json:"solverTimeoutMs"`
	MaxPathExpansions int `json:"maxPathExpansions"`
}

type Candidate struct {
	ID      string   `json:"id"`
	Actions []string `json:"actions"`
}

// IR mirrors the Rust `rolloutlab_ir::Ir` (which rejects unknown fields).
type IR struct {
	IRVersion   string      `json:"irVersion"`
	Model       Model       `json:"model"`
	Constraints Constraints `json:"constraints"`
	Budget      Budget      `json:"budget"`
	Seed        uint64      `json:"seed"`
	Candidates  []Candidate `json:"candidates"`
}

// DefaultInvariants are the model-level invariant classes; business invariants run in the lab.
func DefaultInvariants() []InvariantRef {
	return []InvariantRef{
		{"schema-compat-v1", "schemaCompat"}, {"data-completeness-v1", "dataCompleteness"},
		{"channel-compat-v1", "channelCompat"}, {"availability-v1", "availability"}, {"flag-guards-v1", "flagGuards"},
	}
}

func nz[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func label(v string) string {
	switch v {
	case "old", "v1":
		return OldLabel
	case "new", "v2":
		return NewLabel
	}
	return v
}

// ModelGap is an inventory unknown that does not map to a model subject (kept as coverage gap).
type ModelGap = inventory.Unknown

// Build produces the IR plus the coverage gaps that stay outside the model.
func Build(spec releases.ReleaseSpec, inv *inventory.Inventory, budget policy.Budget) (*IR, []ModelGap, error) {
	ir := &IR{IRVersion: IRVersion, Seed: uint64(spec.Seed)}
	usage := map[string]inventory.VersionUsage{}
	for _, u := range inv.Usage {
		usage[u.Service+"@"+u.Version] = u
	}
	for _, s := range inv.Services {
		svc := Service{
			Name: s.Name, Kind: s.Kind, OldVersion: OldLabel, NewVersion: NewLabel,
			Replicas: s.OldReplicas, MaxUnavailable: s.MaxUnavailable, MaxSurge: s.MaxSurge,
			Versions: map[string]VersionSpec{},
		}
		if svc.Kind != "http" && svc.Kind != "worker" && svc.Kind != "job" {
			svc.Kind = "http"
		}
		if svc.MaxUnavailable > svc.Replicas {
			svc.MaxUnavailable = svc.Replicas
		}
		if s.OldImage == s.NewImage {
			svc.NewVersion = OldLabel // unchanged binary: no deploy action
		}
		for _, side := range []string{"old", "new"} {
			u := usage[s.Name+"@"+side]
			vs := VersionSpec{
				Requires: nz(u.Requires), Forbids: nz(u.Forbids), Invalidates: nz(u.Invalidates),
				Writes: map[string]string{}, Reads: map[string][]string{}, Provenance: []Provenance{},
			}
			for _, c := range u.Channels {
				if c.Writes != "" {
					vs.Writes[c.Channel] = c.Writes
				}
				if len(c.Reads) > 0 {
					vs.Reads[c.Channel] = c.Reads
				}
			}
			for _, p := range u.Provenance {
				vs.Provenance = append(vs.Provenance, Provenance{Kind: string(p.Kind), Reference: p.Reference})
			}
			svc.Versions[label(side)] = vs
		}
		ir.Model.Services = append(ir.Model.Services, svc)
	}
	deps := map[string]*[]string{}
	for _, m := range spec.Migrations {
		if m.DependsOn != nil {
			d := append([]string{}, (*m.DependsOn)...)
			deps[m.ID] = &d
		}
	}
	initial := map[string]bool{}
	for _, f := range inv.InitialSchema {
		initial[f] = true
	}
	for _, m := range inv.Migrations {
		irr := irreversible(m, initial)
		ir.Model.Migrations = append(ir.Model.Migrations, Migration{
			ID: m.ID, Phase: m.Phase, Adds: nz(m.Adds), Removes: nz(m.Removes), DependsOn: deps[m.ID],
			Irreversible: &irr, Transactional: m.Transactional,
			Provenance: []Provenance{{Kind: "declared", Reference: m.Source}},
		})
	}
	for _, f := range spec.Flags {
		fl := Flag{Name: f.Name, Initial: f.Initial, Target: f.Target, Requires: nz(f.Requires), RequiresVersions: []VersionRef{}}
		for _, rv := range f.RequiresVersions {
			svc, ver, _ := strings.Cut(rv, "@")
			fl.RequiresVersions = append(fl.RequiresVersions, VersionRef{Service: svc, Version: label(ver)})
		}
		ir.Model.Flags = append(ir.Model.Flags, fl)
	}
	for _, c := range inv.Channels {
		ir.Model.Channels = append(ir.Model.Channels, Channel{Name: c.Channel, Kind: c.Kind, Initial: []string{}})
	}
	ir.Model.InitialFeatures = nz(inv.InitialSchema)
	var gaps []ModelGap
	gaps = append(gaps, modelRPC(ir, inv.RPC)...)
	modeled := map[string]Service{}
	for _, s := range ir.Model.Services {
		modeled[s.Name] = s
	}
	for _, u := range inv.Unknowns {
		switch {
		case strings.HasPrefix(u.Subject, "service:"):
			subj := u.Subject
			name, ver, hasVer := strings.Cut(strings.TrimPrefix(subj, "service:"), "@")
			svc, isModeled := modeled[name]
			if hasVer {
				l := label(ver)
				if isModeled && l == NewLabel && svc.NewVersion == OldLabel {
					// Unchanged image: the "new" side runs the old binary, so the fact applies to it.
					l = OldLabel
				}
				subj = "service:" + name + "@" + l
			}
			// The planner treats a subject naming an unmodeled service as live in every state
			// (INCONCLUSIVE); it is also reported as a coverage gap so it is never silent (RL-FR-10).
			ir.Model.Unknowns = append(ir.Model.Unknowns, Unknown{subj, u.Reason})
			if !isModeled {
				gaps = append(gaps, u)
			}
		case strings.HasPrefix(u.Subject, "migration:"), strings.HasPrefix(u.Subject, "channel:"), strings.HasPrefix(u.Subject, "flag:"):
			ir.Model.Unknowns = append(ir.Model.Unknowns, Unknown(u))
		default:
			gaps = append(gaps, u)
		}
	}
	sort.Slice(ir.Model.Unknowns, func(i, j int) bool { return ir.Model.Unknowns[i].Subject < ir.Model.Unknowns[j].Subject })
	ir.Model.Invariants = DefaultInvariants()
	ir.Model.Migrations = nz(ir.Model.Migrations)
	ir.Model.Flags = nz(ir.Model.Flags)
	ir.Model.Channels = nz(ir.Model.Channels)
	ir.Model.Unknowns = nz(ir.Model.Unknowns)
	ir.Constraints = Constraints{OrderBefore: [][2]string{}, Forbid: []string{}}
	if spec.Recovery != nil {
		ir.Constraints.RequireRollbackBeforeBarrier = spec.Recovery.RequireRollbackBeforeBarrier
	}
	ir.Budget = Budget{
		MaxStates: budget.MaxStates, MaxPlans: budget.MaxPlans, MaxTransitions: budget.MaxTransitions,
		SolverTimeoutMs: budget.SolverTimeoutMs, MaxPathExpansions: 200_000,
	}
	for _, c := range spec.Candidates {
		ir.Candidates = append(ir.Candidates, Candidate{ID: c.ID, Actions: c.Actions})
	}
	ir.Candidates = nz(ir.Candidates)
	if len(ir.Model.Services) == 0 {
		return nil, gaps, domain.E(domain.CodeInvalidInput, "no in-scope services could be modeled")
	}
	return ir, gaps, nil
}

// modelRPC maps approved gRPC wire compatibility into the model (RL-FR-15, RL-FR-07).
//   - breaking: the service gets a queue-kind channel grpc.<service> on which each version writes
//     its own wire class (grpc.<service>.old|new: traffic shaped by that contract version) and reads
//     only that class. Old-shaped traffic is present from the initial state and no version can drain
//     it for the new one, so every state running the new version violates channel compatibility and
//     the planner reports that no plan keeps old callers working;
//   - lossy: the new version is an UNKNOWN fact (never a pass) until the finding is reviewed;
//   - mixed-window and compatible: nothing is added. Mixed-window findings (additions new callers
//     must not use before every replica is new) stay in the inventory changes and are exercised by
//     the lab workload (caller: new); callers outside the release are not modelled.
//
// Unapproved contracts and services that cannot be modelled are coverage gaps, never silent.
func modelRPC(ir *IR, rpcs []inventory.RPCCompat) []ModelGap {
	var gaps []ModelGap
	for _, rc := range rpcs {
		subj := "grpc:" + rc.Service
		idx := -1
		for i, s := range ir.Model.Services {
			if s.Name == rc.Service {
				idx = i
			}
		}
		ch := "grpc." + rc.Service
		switch {
		case idx < 0:
			gaps = append(gaps, ModelGap{Subject: subj, Reason: "service is not modelled: gRPC wire compatibility (" + string(rc.Verdict) + ") is not checked"})
			continue
		case !rc.Approved:
			if rc.Verdict != grpcwire.Compatible {
				gaps = append(gaps, ModelGap{Subject: subj, Reason: "gRPC contracts " + rc.OldContract + " and " + rc.NewContract + " are not approved: " + string(rc.Verdict) + " wire findings are not modelled"})
			}
			continue
		case ir.Model.Services[idx].NewVersion == OldLabel:
			if rc.Verdict != grpcwire.Compatible {
				gaps = append(gaps, ModelGap{Subject: subj, Reason: "the gRPC contract changes (" + string(rc.Verdict) + ") but the image does not: contract and binary disagree"})
			}
			continue
		case len(ch)+4 > 128:
			gaps = append(gaps, ModelGap{Subject: subj, Reason: "service name too long for a model channel: gRPC wire compatibility is not modelled"})
			continue
		}
		switch rc.Verdict {
		case grpcwire.Breaking:
			ir.Model.Channels = append(ir.Model.Channels, Channel{Name: ch, Kind: "queue", Initial: []string{ch + ".old"}})
			svc := &ir.Model.Services[idx]
			for _, side := range [][2]string{{OldLabel, rc.OldContract}, {NewLabel, rc.NewContract}} {
				vs := svc.Versions[side[0]]
				vs.Writes[ch] = ch + "." + side[0]
				vs.Reads[ch] = []string{ch + "." + side[0]}
				vs.Provenance = append(vs.Provenance, Provenance{Kind: "declared", Reference: "contract:" + side[1]})
				svc.Versions[side[0]] = vs
			}
		case grpcwire.Lossy:
			var lossy []string
			for _, f := range rc.Findings {
				if f.Severity == grpcwire.Lossy && len(lossy) < 3 {
					lossy = append(lossy, f.Rule+" "+f.Subject)
				}
			}
			ir.Model.Unknowns = append(ir.Model.Unknowns, Unknown{Subject: "service:" + rc.Service + "@" + NewLabel,
				Reason: "gRPC wire change may lose or reinterpret data and needs review: " + strings.Join(lossy, "; ")})
		}
	}
	return gaps
}

// irreversible decides whether a migration is an irreversible barrier (RL-FR-07, RL-FR-26):
//   - it removes schema features (dropped data cannot be recovered by a down script), or
//   - it has no approved rollback and overwrites data that existed before the release (a backfill
//     into a column of the initial schema), or
//   - it has no approved rollback and its structural effect is opaque: a command adapter whose kind
//     is neither sql nor backfill and that declares no adds and no removes is conservatively a barrier.
//
// Additive changes, backfills into columns created by this release, and opaque adapters that declare
// only additions (and no approved rollback) stay reversible.
func irreversible(m inventory.MigrationEffect, initial map[string]bool) bool {
	if len(m.Removes) > 0 {
		return true
	}
	if m.Reversible {
		return false
	}
	switch m.Kind {
	case "sql":
		return false
	case "backfill":
		for _, a := range m.Adds {
			if col, ok := strings.CutPrefix(a, "backfilled:"); ok && initial["col:"+col] {
				return true
			}
		}
		return false
	default:
		return len(m.Adds) == 0 && len(m.Removes) == 0
	}
}

// Digest returns the canonical IR digest (Go side; the planner reports its own).
func (ir *IR) Digest() string {
	d, err := domain.Digest(ir)
	if err != nil {
		panic(fmt.Sprintf("ir digest: %v", err))
	}
	return d
}
