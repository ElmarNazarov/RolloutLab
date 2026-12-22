// Package inventory discovers topology, data usage and change classes from authorized inputs
// (RL-FR-03, RL-FR-04, RL-FR-10). Every fact carries provenance; what cannot be established is
// recorded as UNKNOWN instead of being assumed.
package inventory

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/grpcwire"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

type Service struct {
	Name           string              `json:"name"`
	Role           string              `json:"role"`
	Kind           string              `json:"kind"`
	Owner          string              `json:"owner"`
	OldImage       string              `json:"oldImage"`
	NewImage       string              `json:"newImage"`
	OldReplicas    int                 `json:"oldReplicas"`
	NewReplicas    int                 `json:"newReplicas"`
	MaxSurge       int                 `json:"maxSurge"`
	MaxUnavailable int                 `json:"maxUnavailable"`
	Port           int                 `json:"port,omitempty"`
	Health         string              `json:"health,omitempty"`
	Protocol       string              `json:"protocol,omitempty"`
	OldEnv         map[string]string   `json:"oldEnv,omitempty"`
	NewEnv         map[string]string   `json:"newEnv,omitempty"`
	Writable       []string            `json:"writablePaths,omitempty"` // declared writable paths (old and new revision)
	Provenance     []domain.Provenance `json:"provenance"`
}

type Edge struct {
	From      string              `json:"from"`
	To        string              `json:"to"`
	Kind      domain.EvidenceKind `json:"kind"`
	Reference string              `json:"reference"`
}

type Change struct {
	Class   string `json:"class"` // db|api|event|config|cache|flag|replica|worker|image
	Subject string `json:"subject"`
	Detail  string `json:"detail"`
	Source  string `json:"source"`
}

type Unknown struct {
	Subject string `json:"subject"`
	Reason  string `json:"reason"`
}

// RPCCompat is the wire compatibility of one service's old and new gRPC contracts (RL-FR-15). The
// IR compiler models it only when both contracts are approved (RL-FR-05).
type RPCCompat struct {
	Service     string             `json:"service"`
	OldContract string             `json:"oldContract"`
	NewContract string             `json:"newContract"`
	Approved    bool               `json:"approved"`
	Verdict     grpcwire.Severity  `json:"verdict"`
	Findings    []grpcwire.Finding `json:"findings"`
}

// channelUse copies an approved channel contract into the usage summary (RL-FR-16, RL-FR-17).
func channelUse(kind string, ch *releases.ChannelContract) ChannelUse {
	return ChannelUse{Channel: ch.Channel, Kind: kind, Writes: ch.Writes, Reads: ch.Reads,
		DuplicatesAllowed: ch.DuplicatesAllowed, OutOfOrderAllowed: ch.OutOfOrderAllowed,
		Encoding: ch.Encoding, AvroSchema: ch.AvroSchema, Exchange: ch.Exchange, RoutingKey: ch.RoutingKey,
		Queue: ch.Queue, BindingKey: ch.BindingKey, ConsumerGroup: ch.ConsumerGroup, Partitions: ch.Partitions,
		KeyField: ch.KeyField, Corpus: ch.Corpus, KeyPattern: ch.KeyPattern, Flags: ch.Flags, Seed: ch.Seed}
}

type ChannelUse struct {
	Channel string   `json:"channel"`
	Kind    string   `json:"kind"` // queue|cache
	Writes  string   `json:"writes,omitempty"`
	Reads   []string `json:"reads,omitempty"`
	// DuplicatesAllowed and OutOfOrderAllowed come from the approved contract: the lab injects
	// duplicate deliveries only on channels that allow them (RL-FR-16).
	DuplicatesAllowed bool `json:"duplicatesAllowed,omitempty"`
	OutOfOrderAllowed bool `json:"outOfOrderAllowed,omitempty"`
	// Broker topology and payload encoding of an event channel (RL-FR-16), from the contract.
	Encoding      string                 `json:"encoding,omitempty"`
	AvroSchema    json.RawMessage        `json:"avroSchema,omitempty"`
	Exchange      *releases.ExchangeDecl `json:"exchange,omitempty"`
	RoutingKey    string                 `json:"routingKey,omitempty"`
	Queue         string                 `json:"queue,omitempty"`
	BindingKey    string                 `json:"bindingKey,omitempty"`
	ConsumerGroup string                 `json:"consumerGroup,omitempty"`
	Partitions    int                    `json:"partitions,omitempty"`
	KeyField      string                 `json:"keyField,omitempty"`
	Corpus        string                 `json:"corpus,omitempty"`
	// Key convention, flag storage and old-shape seed entries of a cache channel (RL-FR-17).
	KeyPattern string               `json:"keyPattern,omitempty"`
	Flags      bool                 `json:"flags,omitempty"`
	Seed       []releases.CacheSeed `json:"seed,omitempty"`
}

// VersionUsage is the per service-version compatibility summary consumed by the IR compiler.
type VersionUsage struct {
	Service     string              `json:"service"`
	Version     string              `json:"version"`
	Requires    []string            `json:"requires"`
	Forbids     []string            `json:"forbids"`
	Invalidates []string            `json:"invalidates"`
	Channels    []ChannelUse        `json:"channels,omitempty"`
	Provenance  []domain.Provenance `json:"provenance"`
	Dynamic     []string            `json:"dynamic,omitempty"`
	// Routes and Messaging are recovered from source (RL-FR-04): HTTP routes and message
	// producers/consumers with path@commit:line provenance.
	Routes    []SourceRoute   `json:"routes,omitempty"`
	Messaging []SourceChannel `json:"messaging,omitempty"`
}

type MigrationEffect struct {
	ID            string   `json:"id"`
	Phase         string   `json:"phase"`
	RecipeRef     string   `json:"recipeRef"`
	Kind          string   `json:"kind"`
	Adds          []string `json:"adds"`
	Removes       []string `json:"removes"`
	Transactional bool     `json:"transactional"`
	Reversible    bool     `json:"reversible"`
	Unparsed      []string `json:"unparsed,omitempty"`
	Source        string   `json:"source"`
}

type Inventory struct {
	ID             string            `json:"id"`
	Project        string            `json:"project"`
	Runtime        string            `json:"runtime"`
	Services       []Service         `json:"services"`
	Infrastructure []TopoService     `json:"infrastructure"`
	Edges          []Edge            `json:"edges"`
	Changes        []Change          `json:"changes"`
	Unknowns       []Unknown         `json:"unknowns"`
	Migrations     []MigrationEffect `json:"migrations"`
	Usage          []VersionUsage    `json:"usage"`
	InitialSchema  []string          `json:"initialSchema"`
	Channels       []ChannelUse      `json:"channels"`
	RPC            []RPCCompat       `json:"rpc,omitempty"`
}

// Options control which contracts count as approved (only approved contracts affect verdicts).
type Options struct {
	ApprovedContracts map[string]bool
}

func sortedSet(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// channelDecl is the first approved contract of a service version that declares a channel.
type channelDecl struct {
	id  string
	use ChannelUse
}

// sameShape reports whether two channel declarations agree on kind, written shape and read shapes
// (read order is irrelevant).
func sameShape(a, b ChannelUse) bool {
	if a.Kind != b.Kind || a.Writes != b.Writes {
		return false
	}
	ra, rb := append([]string(nil), a.Reads...), append([]string(nil), b.Reads...)
	sort.Strings(ra)
	sort.Strings(rb)
	return strings.Join(ra, "\x00") == strings.Join(rb, "\x00")
}

func shapeOf(u ChannelUse) string {
	r := append([]string(nil), u.Reads...)
	sort.Strings(r)
	return fmt.Sprintf("%s writes %q reads [%s]", u.Kind, u.Writes, strings.Join(r, ", "))
}

// sortedKeys returns the keys of a map in ascending order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

var hostRe = regexp.MustCompile(`(?:@|//)([a-z0-9][a-z0-9_-]*)(?::\d+)?(?:/|$)`)

// Build constructs the inventory for a resolved release.
func Build(reg *releases.Registry, spec releases.ReleaseSpec, opt Options) (*Inventory, error) {
	topo := reg.Project.Topology
	inv := &Inventory{ID: topo.ID, Project: spec.Project, Runtime: spec.Runtime}
	unknown := func(s, r string) { inv.Unknowns = append(inv.Unknowns, Unknown{s, r}) }
	change := func(c, s, d, src string) { inv.Changes = append(inv.Changes, Change{c, s, d, src}) }

	var oldS, newS []TopoService
	var oldSrc, newSrc string
	parse := ParseCompose
	switch {
	case topo.Compose != nil:
		oldSrc, newSrc = topo.Compose.Old, topo.Compose.New
	case topo.Kubernetes != nil:
		oldSrc, newSrc, parse = topo.Kubernetes.Old, topo.Kubernetes.New, ParseKubernetes
	default:
		return nil, domain.E(domain.CodeInvalidInput, "topology has no manifests")
	}
	var hostile []string
	for _, x := range []struct {
		path string
		out  *[]TopoService
	}{{oldSrc, &oldS}, {newSrc, &newS}} {
		f, err := reg.ReadFile(x.path)
		if err != nil {
			return nil, err
		}
		svcs, err := parse(f.Data, x.path)
		var he *HostileError
		if errors.As(err, &he) {
			hostile = append(hostile, he.Findings...)
		} else if err != nil {
			return nil, err
		}
		*x.out = svcs
	}
	if len(hostile) > 0 {
		return nil, &HostileError{Findings: hostile}
	}
	byName := func(l []TopoService) map[string]TopoService {
		m := map[string]TopoService{}
		for _, s := range l {
			m[s.Name] = s
		}
		return m
	}
	om, nm := byName(oldS), byName(newS)
	inScope := map[string]bool{}
	for _, s := range spec.Services {
		inScope[s] = true
	}
	allNames := map[string]bool{}
	for n := range om {
		allNames[n] = true
	}
	for n := range nm {
		allNames[n] = true
	}
	for _, n := range sortedSet(allNames) {
		o, okO := om[n]
		nw, okN := nm[n]
		if !inScope[n] {
			if okN {
				inv.Infrastructure = append(inv.Infrastructure, nw)
			} else {
				inv.Infrastructure = append(inv.Infrastructure, o)
			}
			continue
		}
		if !okO || !okN {
			unknown("service:"+n, "service present in only one revision; add/remove of services is not modeled")
			continue
		}
		svc := Service{
			Name: n, Role: nw.Role, Kind: nw.Kind, Owner: nw.Owner, OldImage: o.Image, NewImage: nw.Image,
			OldReplicas: o.Replicas, NewReplicas: nw.Replicas, MaxSurge: nw.MaxSurge, MaxUnavailable: nw.MaxUnavailable,
			Port: nw.Port, Health: nw.Health, Protocol: nw.Protocol, OldEnv: o.Env, NewEnv: nw.Env, Writable: unionPaths(o.Writable, nw.Writable),
			Provenance: []domain.Provenance{{Kind: domain.EvidenceDeclared, Reference: oldSrc + "#services." + n}, {Kind: domain.EvidenceDeclared, Reference: newSrc + "#services." + n}},
		}
		if svc.Owner == "UNKNOWN" {
			unknown("owner:"+n, "no rolloutlab.io/owner label")
		}
		if svc.Health == "" && svc.Kind == "http" && svc.Protocol != "grpc" {
			unknown("health:"+n, "no health endpoint declared (rolloutlab.io/health)")
		}
		if o.Image != nw.Image {
			change("image", n, fmt.Sprintf("%s -> %s", o.Image, nw.Image), newSrc)
			if svc.Kind == "worker" {
				change("worker", n, "worker binary changes while queued work may be pending", newSrc)
			}
		}
		if o.Replicas != nw.Replicas {
			change("replica", n, fmt.Sprintf("replicas %d -> %d", o.Replicas, nw.Replicas), newSrc)
		}
		for k, v := range nw.Env {
			if ov, ok := o.Env[k]; !ok || ov != v {
				change("config", n, "env "+k+" changed", newSrc)
			}
		}
		for k := range o.Env {
			if _, ok := nw.Env[k]; !ok {
				change("config", n, "env "+k+" removed", newSrc)
			}
		}
		inv.Services = append(inv.Services, svc)
	}
	for _, n := range spec.Services {
		if _, ok := om[n]; !ok {
			if _, ok2 := nm[n]; !ok2 {
				unknown("service:"+n, "service not found in topology manifests")
			}
		}
	}
	// Dependency edges with provenance.
	names := map[string]bool{}
	for n := range allNames {
		names[n] = true
	}
	for _, s := range newS {
		for _, d := range s.DependsOn {
			inv.Edges = append(inv.Edges, Edge{s.Name, d, domain.EvidenceDeclared, newSrc + "#services." + s.Name + ".depends_on"})
		}
		for k, v := range s.Env {
			for _, m := range hostRe.FindAllStringSubmatch(strings.ToLower(v), -1) {
				h := m[1]
				if h == s.Name {
					continue
				}
				if names[h] {
					inv.Edges = append(inv.Edges, Edge{s.Name, h, domain.EvidenceStatic, newSrc + "#services." + s.Name + ".environment." + k})
				} else if inScope[s.Name] {
					unknown("edge:"+s.Name+"->"+h, "environment "+k+" references a host outside the topology")
				}
			}
		}
	}
	for _, d := range topo.Dependencies {
		inv.Edges = append(inv.Edges, Edge{d.From, d.To, d.Kind, d.Reference})
	}
	sort.Slice(inv.Edges, func(i, j int) bool {
		a, b := inv.Edges[i], inv.Edges[j]
		return a.From+a.To+string(a.Kind) < b.From+b.To+string(b.Kind)
	})

	// Schema evolution through migrations.
	schema := NewSchema()
	if db := reg.Project.Database; db != nil && db.Baseline != "" {
		eff := ApplyDDL(schema, string(reg.Files[db.Baseline].Data))
		for _, u := range eff.Unparsed {
			unknown("schema:baseline", "unparsed baseline statement: "+u)
		}
	} else {
		unknown("schema:baseline", "no baseline schema supplied; column usage cannot be checked")
	}
	inv.InitialSchema = schema.Features()
	union := schema.Clone()
	backfilled := map[string][]string{} // table -> columns completed by backfill
	notnulls := map[string]bool{}
	for _, f := range schema.Features() {
		if strings.HasPrefix(f, "notnull:") {
			notnulls[f] = true
		}
	}
	// MySQL commits DDL implicitly: no migration step is transactional there (RL-FR-13).
	mysql := inv.DatabaseEngine() == "mysql" || (reg.Project.Database != nil && reg.Project.Database.Engine == "mysql")
	for _, m := range spec.Migrations {
		rc, ok := reg.Recipes[m.ApprovedRecipeRef]
		if !ok {
			unknown("migration:"+m.ID, "recipe "+m.ApprovedRecipeRef+" not found")
			continue
		}
		me := MigrationEffect{ID: m.ID, Phase: m.Phase, RecipeRef: rc.ID, Kind: rc.Kind, Transactional: true, Reversible: rc.Reversible != ""}
		if rc.Transactional != nil {
			me.Transactional = *rc.Transactional
		}
		switch rc.Kind {
		case "sql":
			eff := ApplyDDL(schema, string(reg.Files[rc.File].Data))
			me.Adds, me.Removes, me.Unparsed, me.Source = eff.Adds, eff.Removes, eff.Unparsed, rc.File
			me.Transactional = me.Transactional && eff.Transactional
			for _, u := range eff.Unparsed {
				unknown("migration:"+m.ID, "unparsed statement: "+u)
			}
			for _, a := range eff.Adds {
				if strings.HasPrefix(a, "notnull:") {
					notnulls[a] = true
				}
			}
		case "flyway":
			// Flyway versioned SQL migration run by the lab's Flyway runner (RL-FR-13).
			// Versioned (V) and repeatable (R__) files are forward steps; an undo (U) script only
			// reverses one (declared as the recipe's reversible script).
			if f, ok := releases.ParseFlywayFile(rc.File); !ok || f.Kind == releases.FlywayUndo {
				unknown("migration:"+m.ID, "flyway file "+rc.File+" is not a versioned or repeatable migration (V<version>__<description>.sql or R__<description>.sql)")
			}
			eff := ApplyDDL(schema, string(reg.Files[rc.File].Data))
			me.Adds, me.Removes, me.Unparsed, me.Source = eff.Adds, eff.Removes, eff.Unparsed, rc.File+" via flyway"
			me.Transactional = me.Transactional && eff.Transactional
			for _, u := range eff.Unparsed {
				unknown("migration:"+m.ID, "unparsed statement: "+u)
			}
			for _, a := range eff.Adds {
				if strings.HasPrefix(a, "notnull:") {
					notnulls[a] = true
				}
			}
		case "alembic":
			// Alembic revision script run by the lab's Alembic runner; op.* calls are interpreted
			// statically, anything else is UNKNOWN (RL-FR-04, RL-FR-13).
			a := ParseAlembic(string(reg.Files[rc.File].Data))
			for _, p := range a.Problems {
				unknown("migration:"+m.ID, "alembic script "+rc.File+": "+p)
			}
			if a.Revision != "" && rc.Revision != a.Revision {
				unknown("migration:"+m.ID, "alembic recipe revision "+rc.Revision+" does not match script revision "+a.Revision)
			}
			eff := ApplyDDL(schema, a.UpSQL)
			me.Adds, me.Removes, me.Source = eff.Adds, eff.Removes, rc.File+" via alembic"
			me.Unparsed = append(append([]string(nil), a.UpUnparsed...), eff.Unparsed...)
			me.Transactional = me.Transactional && eff.Transactional
			me.Reversible = me.Reversible || a.Reversible()
			for _, u := range me.Unparsed {
				unknown("migration:"+m.ID, "unparsed statement: "+u)
			}
			for _, u := range a.DownUnparsed {
				unknown("migration:"+m.ID, "downgrade not interpreted: "+u)
			}
			for _, a := range eff.Adds {
				if strings.HasPrefix(a, "notnull:") {
					notnulls[a] = true
				}
			}
		case "backfill":
			bf := rc.Backfill
			cols := make([]string, 0, len(bf.Set))
			for c := range bf.Set {
				cols = append(cols, c)
			}
			sort.Strings(cols)
			for _, c := range cols {
				me.Adds = append(me.Adds, "backfilled:"+bf.Table+"."+c)
			}
			backfilled[bf.Table] = append(backfilled[bf.Table], cols...)
			me.Source = "recipe:" + rc.ID
			me.Transactional = false
		default:
			if ad, ok := reg.Adapted[rc.ID]; ok {
				// Activated plugin adapter (RL-FR-33): its SQL view is analyzed by the same trusted parser.
				eff := ApplyDDL(schema, ad.SQL)
				me.Adds, me.Removes, me.Unparsed = eff.Adds, eff.Removes, eff.Unparsed
				me.Source = rc.File + " via " + ad.Plugin
				me.Transactional = me.Transactional && eff.Transactional && !ad.NonTransactional
				me.Reversible = me.Reversible || ad.Rollback != ""
				for _, u := range eff.Unparsed {
					unknown("migration:"+m.ID, "unparsed statement: "+u)
				}
				for _, a := range eff.Adds {
					if strings.HasPrefix(a, "notnull:") {
						notnulls[a] = true
					}
				}
				break
			}
			// Other command adapters (liquibase without its plugin) have no static DDL view.
			unknown("migration:"+m.ID, rc.Kind+" adapter: structural effect not statically known; activate a plugin adapter or supply an approved db contract")
			me.Source = "recipe:" + rc.ID
		}
		if mysql && rc.Kind != "backfill" {
			me.Transactional = false
		}
		for tn, t := range schema.Tables {
			ut := union.Tables[tn]
			if ut == nil {
				union.Tables[tn] = &Table{Name: tn, Columns: map[string]*Column{}}
				ut = union.Tables[tn]
			}
			for cn, c := range t.Columns {
				cc := *c
				ut.Columns[cn] = &cc
			}
		}
		for _, r := range me.Removes {
			change("db", m.ID, "removes "+r, me.Source)
		}
		for _, a := range me.Adds {
			change("db", m.ID, "adds "+a, me.Source)
		}
		if !me.Transactional {
			change("db", m.ID, "non-transactional step: partial effects possible", me.Source)
		}
		inv.Migrations = append(inv.Migrations, me)
	}

	// Per-version data usage: static analysis plus approved db contracts.
	scanned := map[string]bool{} // service@version whose source was scanned
	for _, svc := range inv.Services {
		sp, hasSrc := topo.SourcePaths[svc.Name]
		for _, side := range []struct{ version, path, commit string }{
			{"old", sp.Old, spec.Old.Commit}, {"new", sp.New, spec.New.Commit},
		} {
			vu := VersionUsage{Service: svc.Name, Version: side.version}
			req, forb, inval := map[string]bool{}, map[string]bool{}, map[string]bool{}
			if hasSrc {
				files, err := reg.ReadTree(side.path)
				if err != nil {
					return nil, err
				}
				m := map[string][]byte{}
				for _, f := range files {
					if f.Oversized {
						// RL-FR-04, RL-FR-10: never scan an oversized file as empty content; its field
						// usage is unknown and must surface as a model unknown / coverage gap.
						reason := fmt.Sprintf("source file %s exceeds the source file analysis limit (%d bytes); not statically analysed",
							f.Path, releases.CurrentSourceLimits().MaxFileBytes)
						if f.Excluded != "" {
							reason = fmt.Sprintf("source entry %s is excluded: %s; not statically analysed", f.Path, f.Excluded)
						}
						unknown("service:"+svc.Name+"@"+side.version, reason)
						continue
					}
					m[f.Path] = f.Data
				}
				u := ScanSource(m, side.commit, union)
				for t, cols := range u.Reads {
					req["table:"+t] = true
					for _, c := range cols {
						req["col:"+t+"."+c] = true
					}
				}
				for t, cols := range u.Writes {
					req["table:"+t] = true
					for _, c := range cols {
						req["col:"+t+"."+c] = true
					}
				}
				for t, cols := range u.Inserts {
					written := map[string]bool{}
					for _, c := range cols {
						written[c] = true
					}
					for _, c := range backfilled[t] {
						if !written[c] {
							inval["backfilled:"+t+"."+c] = true
						}
					}
					for f := range notnulls {
						tc := strings.TrimPrefix(f, "notnull:")
						tt, cc, _ := strings.Cut(tc, ".")
						if tt == t && !written[cc] {
							forb[f] = true
						}
					}
				}
				for _, e := range u.Evidence {
					vu.Provenance = append(vu.Provenance, domain.Provenance{Kind: domain.EvidenceStatic, Reference: e})
				}
				vu.Dynamic = u.Dynamic
				sf := ScanSurface(m, side.commit)
				vu.Routes, vu.Messaging = sf.Routes, sf.Channels
				for _, r := range sf.Routes {
					vu.Provenance = append(vu.Provenance, domain.Provenance{Kind: domain.EvidenceStatic, Reference: r.Ref})
				}
				for _, c := range sf.Channels {
					vu.Provenance = append(vu.Provenance, domain.Provenance{Kind: domain.EvidenceStatic, Reference: c.Ref})
				}
				for _, d := range sf.Dynamic {
					unknown("source:"+svc.Name+"@"+side.version, "route or channel not statically known at "+d)
				}
				scanned[svc.Name+"@"+side.version] = true
			}
			approvedDB := false
			declared := map[string]channelDecl{} // channel -> first approved contract declaring it
			// Contracts are visited in id order: the registry holds them in a map, and the order of
			// provenance and of same-channel declarations is part of the canonical IR (RL-NFR-05).
			for _, id := range sortedKeys(reg.Contracts) {
				c := reg.Contracts[id]
				if c.Service != svc.Name || !versionMatches(c.ServiceVersion, side.version, svc) {
					continue
				}
				if !opt.ApprovedContracts[id] {
					continue
				}
				ref := domain.Provenance{Kind: domain.EvidenceDeclared, Reference: "contract:" + id}
				if c.DB != nil {
					approvedDB = true
					for _, r := range c.DB.Requires {
						req[r] = true
					}
					for _, r := range c.DB.Forbids {
						forb[r] = true
					}
					for _, r := range c.DB.Invalidates {
						inval[r] = true
					}
					vu.Provenance = append(vu.Provenance, ref)
				}
				for _, ch := range []*releases.ChannelContract{c.Event, c.Cache} {
					if ch == nil {
						continue
					}
					kind := "queue"
					if ch == c.Cache {
						kind = "cache"
					}
					use := channelUse(kind, ch)
					if prev, ok := declared[use.Channel]; ok {
						// Two approved contracts of one version disagree on a channel: neither is picked,
						// the version's channel usage is UNKNOWN (RL-FR-10, RL-NFR-05).
						if !sameShape(prev.use, use) {
							unknown("service:"+svc.Name+"@"+side.version, fmt.Sprintf(
								"approved contracts %s and %s declare channel %s with different shapes (%s vs %s): channel usage unknown until the contracts agree",
								prev.id, id, use.Channel, shapeOf(prev.use), shapeOf(use)))
						}
					} else {
						declared[use.Channel] = channelDecl{id: id, use: use}
					}
					vu.Channels = append(vu.Channels, use)
					vu.Provenance = append(vu.Provenance, ref)
				}
			}
			if !hasSrc && !approvedDB {
				unknown("service:"+svc.Name+"@"+side.version, "no source path and no approved db contract: data usage unknown")
			}
			if len(vu.Dynamic) > 0 && !approvedDB {
				unknown("service:"+svc.Name+"@"+side.version, "dynamic SQL at "+strings.Join(vu.Dynamic, ", ")+": usage unknown until an approved db contract is supplied")
			}
			vu.Requires, vu.Forbids, vu.Invalidates = sortedSet(req), sortedSet(forb), sortedSet(inval)
			// Stable: two approved contracts declaring one channel keep their contract id order.
			sort.SliceStable(vu.Channels, func(i, j int) bool { return vu.Channels[i].Channel < vu.Channels[j].Channel })
			inv.Usage = append(inv.Usage, vu)
		}
	}
	// Channel declarations and API/event diffs.
	chans := map[string]string{}
	for _, u := range inv.Usage {
		for _, c := range u.Channels {
			chans[c.Channel] = c.Kind
		}
	}
	names2 := make([]string, 0, len(chans))
	for n := range chans {
		names2 = append(names2, n)
	}
	sort.Strings(names2)
	for _, n := range names2 {
		inv.Channels = append(inv.Channels, ChannelUse{Channel: n, Kind: chans[n]})
	}
	diffContracts(reg, spec, inv, opt)
	checkSurface(reg, spec, inv, opt, scanned)
	for _, f := range spec.Flags {
		change("flag", f.Name, fmt.Sprintf("%v -> %v", f.Initial, f.Target), "release")
	}
	sort.Slice(inv.Unknowns, func(i, j int) bool {
		return inv.Unknowns[i].Subject+inv.Unknowns[i].Reason < inv.Unknowns[j].Subject+inv.Unknowns[j].Reason
	})
	return inv, nil
}

func versionMatches(contractVersion, side string, _ Service) bool {
	switch contractVersion {
	case side:
		return true
	case "v1", "old":
		return side == "old"
	case "v2", "new":
		return side == "new"
	}
	return false
}

func diffContracts(reg *releases.Registry, spec releases.ReleaseSpec, inv *Inventory, opt Options) {
	for _, svc := range inv.Services {
		var oldAPI, newAPI *releases.Contract
		for _, id := range spec.Contracts {
			c, ok := reg.Contracts[id]
			if !ok || c.Service != svc.Name || c.ContractKind != "api" || c.API == nil {
				continue
			}
			cc := c
			if versionMatches(c.ServiceVersion, "old", svc) {
				oldAPI = &cc
			} else if versionMatches(c.ServiceVersion, "new", svc) {
				newAPI = &cc
			}
		}
		if oldAPI == nil || newAPI == nil {
			if svc.Kind == "http" {
				inv.Unknowns = append(inv.Unknowns, Unknown{"api:" + svc.Name, "old and new API contracts are required to classify API changes"})
			}
			continue
		}
		src := "contract:" + newAPI.ID
		routes := map[string]releases.Route{}
		for _, r := range oldAPI.API.Routes {
			routes[r.Method+" "+r.Path] = r
		}
		for _, r := range newAPI.API.Routes {
			o, ok := routes[r.Method+" "+r.Path]
			if !ok {
				inv.Changes = append(inv.Changes, Change{"api", svc.Name, "route added " + r.Method + " " + r.Path, src})
				continue
			}
			delete(routes, r.Method+" "+r.Path)
			nf := map[string]bool{}
			for _, f := range r.ResponseFields {
				nf[f] = true
			}
			for _, f := range o.ResponseFields {
				if !nf[f] {
					inv.Changes = append(inv.Changes, Change{"api", svc.Name, fmt.Sprintf("%s %s response field %s removed (old clients break)", r.Method, r.Path, f), src})
				}
			}
			of := map[string]bool{}
			for _, f := range o.RequiredFields {
				of[f] = true
			}
			for _, f := range r.RequiredFields {
				if !of[f] {
					inv.Changes = append(inv.Changes, Change{"api", svc.Name, fmt.Sprintf("%s %s new required request field %s", r.Method, r.Path, f), src})
				}
			}
		}
		for k := range routes {
			inv.Changes = append(inv.Changes, Change{"api", svc.Name, "route removed " + k, src})
		}
	}
	diffGRPC(reg, spec, inv, opt)
	for _, u := range inv.Usage {
		for _, c := range u.Channels {
			if c.Writes != "" {
				cls := "event"
				if c.Kind == "cache" {
					cls = "cache"
				}
				inv.Changes = append(inv.Changes, Change{cls, u.Service + "@" + u.Version, "writes " + c.Writes + " on " + c.Channel, "contract"})
			}
		}
	}
	sort.SliceStable(inv.Changes, func(i, j int) bool {
		a, b := inv.Changes[i], inv.Changes[j]
		return a.Class+a.Subject+a.Detail < b.Class+b.Subject+b.Detail
	})
	_ = opt
}

// diffGRPC classifies the wire differences between each service's old and new gRPC contracts
// (RL-FR-15, RL-FR-04) like API route differences: every finding is an api change with the contract
// as source; one side without a contract is UNKNOWN.
func diffGRPC(reg *releases.Registry, spec releases.ReleaseSpec, inv *Inventory, opt Options) {
	for _, svc := range inv.Services {
		var oldID, newID string
		for _, id := range spec.Contracts {
			c, ok := reg.Contracts[id]
			if !ok || c.Service != svc.Name || c.ContractKind != "grpc" || c.GRPC == nil {
				continue
			}
			if versionMatches(c.ServiceVersion, "old", svc) {
				oldID = id
			} else if versionMatches(c.ServiceVersion, "new", svc) {
				newID = id
			}
		}
		if oldID == "" && newID == "" {
			continue
		}
		if oldID == "" || newID == "" {
			inv.Unknowns = append(inv.Unknowns, Unknown{"grpc:" + svc.Name, "old and new gRPC contracts are required to classify gRPC changes"})
			continue
		}
		fs := grpcwire.Diff(reg.Contracts[oldID].GRPC, reg.Contracts[newID].GRPC)
		if fs == nil {
			fs = []grpcwire.Finding{}
		}
		src := "contract:" + newID
		for _, f := range fs {
			inv.Changes = append(inv.Changes, Change{"api", svc.Name, fmt.Sprintf("grpc %s %s %s: %s", f.Severity, f.Rule, f.Subject, f.Detail), src})
		}
		inv.RPC = append(inv.RPC, RPCCompat{Service: svc.Name, OldContract: oldID, NewContract: newID,
			Approved: opt.ApprovedContracts[oldID] && opt.ApprovedContracts[newID], Verdict: grpcwire.Worst(fs), Findings: fs})
	}
}

// unionPaths merges the writable paths both revisions declare, sorted, capped like one revision.
func unionPaths(a, b []string) []string {
	set := map[string]bool{}
	for _, p := range append(append([]string{}, a...), b...) {
		set[p] = true
	}
	out := sortedSet(set)
	if len(out) > MaxWritablePaths {
		out = out[:MaxWritablePaths]
	}
	if len(out) == 0 {
		return nil
	}
	return out
}
