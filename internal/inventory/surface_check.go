package inventory

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// checkSurface compares the source surface of every scanned service version with its contracts
// and classifies source-level changes between the old and the new version (RL-FR-04, RL-FR-10):
//
//   - an HTTP route in source that no API contract of that version declares, or a declared route
//     not found in a source where routes were recognised, is an "api:" unknown (its behaviour is
//     not checked by any approved expectation);
//   - an HTTP service with an API contract whose source shows no recognised route is an "api:"
//     unknown (unsupported framework: route coverage unknown);
//   - a message producer or consumer in source without an event contract of that version for the
//     channel and direction is an "event:" unknown;
//   - routes and channels added or removed between versions are "api" / "event" changes linked to
//     the source line.
//
// Nothing here can turn a verdict into a pass: it only adds unknowns and changes.
func checkSurface(reg *releases.Registry, spec releases.ReleaseSpec, inv *Inventory, opt Options, scanned map[string]bool) {
	declared := map[string]bool{}
	for _, id := range spec.Contracts {
		declared[id] = true
	}
	usage := map[string]VersionUsage{}
	for _, u := range inv.Usage {
		usage[u.Service+"@"+u.Version] = u
	}
	for _, svc := range inv.Services {
		for _, side := range []string{"old", "new"} {
			key := svc.Name + "@" + side
			if !scanned[key] {
				continue
			}
			u := usage[key]
			checkRoutes(reg, spec, inv, svc, side, u)
			checkChannels(reg, inv, svc, side, u, declared, opt)
		}
		oldU, newU := usage[svc.Name+"@old"], usage[svc.Name+"@new"]
		if scanned[svc.Name+"@old"] && scanned[svc.Name+"@new"] {
			diffSurface(inv, svc.Name, oldU, newU)
		}
	}
	sort.SliceStable(inv.Changes, func(i, j int) bool {
		a, b := inv.Changes[i], inv.Changes[j]
		return a.Class+a.Subject+a.Detail < b.Class+b.Subject+b.Detail
	})
}

func routeKey(method, path string) string { return method + " " + NormalizeRoutePath(path) }

func checkRoutes(reg *releases.Registry, spec releases.ReleaseSpec, inv *Inventory, svc Service, side string, u VersionUsage) {
	if svc.Kind != "http" {
		return
	}
	var contracts []string
	type cr struct{ method, path, contract string }
	var declared []cr
	for _, id := range spec.Contracts {
		c, ok := reg.Contracts[id]
		if !ok || c.Service != svc.Name || c.ContractKind != "api" || c.API == nil || !versionMatches(c.ServiceVersion, side, svc) {
			continue
		}
		contracts = append(contracts, id)
		for _, r := range c.API.Routes {
			declared = append(declared, cr{strings.ToUpper(r.Method), NormalizeRoutePath(r.Path), id})
		}
	}
	if len(contracts) == 0 {
		return // missing API contracts are already reported by diffContracts
	}
	subject := "api:" + svc.Name + "@" + side
	health := ""
	if svc.Health != "" {
		health = NormalizeRoutePath(svc.Health)
	}
	var routes []SourceRoute
	for _, r := range u.Routes {
		if health != "" && NormalizeRoutePath(r.Path) == health && (r.Method == "GET" || r.Method == "ANY" || r.Method == "HEAD") {
			continue // the declared health endpoint is probed by the lab, not a contract route
		}
		routes = append(routes, r)
	}
	if len(u.Routes) == 0 {
		inv.Unknowns = append(inv.Unknowns, Unknown{subject, "no HTTP route recognised in source (FastAPI, Go net/http, chi-style routers, NestJS and Express are recognised); route coverage of " + strings.Join(contracts, ", ") + " unknown"})
		return
	}
	for _, r := range routes {
		np := NormalizeRoutePath(r.Path)
		found := false
		for _, d := range declared {
			if d.path == np && (r.Method == "ANY" || d.method == r.Method) {
				found = true
				break
			}
		}
		if !found {
			inv.Unknowns = append(inv.Unknowns, Unknown{subject, fmt.Sprintf("route %s %s at %s is not declared in %s: its behaviour is not checked", r.Method, r.Path, r.Ref, strings.Join(contracts, ", "))})
		}
	}
	for _, d := range declared {
		found := false
		for _, r := range routes {
			if NormalizeRoutePath(r.Path) == d.path && (r.Method == "ANY" || r.Method == d.method) {
				found = true
				break
			}
		}
		if !found {
			inv.Unknowns = append(inv.Unknowns, Unknown{subject, fmt.Sprintf("route %s %s declared in %s is not found in source", d.method, d.path, d.contract)})
		}
	}
}

func checkChannels(reg *releases.Registry, inv *Inventory, svc Service, side string, u VersionUsage, declared map[string]bool, opt Options) {
	if len(u.Messaging) == 0 {
		return
	}
	type ev struct {
		writes bool
		reads  bool
	}
	chans := map[string]ev{}
	ids := make([]string, 0, len(reg.Contracts))
	for id := range reg.Contracts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		c := reg.Contracts[id]
		if c.Event == nil || c.Service != svc.Name || !versionMatches(c.ServiceVersion, side, svc) || !(declared[id] || opt.ApprovedContracts[id]) {
			continue
		}
		e := chans[c.Event.Channel]
		e.writes = e.writes || c.Event.Writes != ""
		e.reads = e.reads || len(c.Event.Reads) > 0
		chans[c.Event.Channel] = e
	}
	subject := "event:" + svc.Name + "@" + side
	for _, m := range u.Messaging {
		e, ok := chans[m.Channel]
		switch {
		case !ok:
			inv.Unknowns = append(inv.Unknowns, Unknown{subject, fmt.Sprintf("%s %s channel %s at %s has no event contract: payload compatibility unknown", m.Direction, m.Broker, m.Channel, m.Ref)})
		case m.Direction == "produce" && !e.writes:
			inv.Unknowns = append(inv.Unknowns, Unknown{subject, fmt.Sprintf("source produces on %s at %s but the event contract declares no written class", m.Channel, m.Ref)})
		case m.Direction == "consume" && !e.reads:
			inv.Unknowns = append(inv.Unknowns, Unknown{subject, fmt.Sprintf("source consumes %s at %s but the event contract declares no read class", m.Channel, m.Ref)})
		}
	}
}

func diffSurface(inv *Inventory, svc string, o, n VersionUsage) {
	routes := func(u VersionUsage) map[string]string {
		m := map[string]string{}
		for _, r := range u.Routes {
			k := routeKey(r.Method, r.Path)
			if _, ok := m[k]; !ok {
				m[k] = r.Ref
			}
		}
		return m
	}
	chans := func(u VersionUsage) map[string]string {
		m := map[string]string{}
		for _, c := range u.Messaging {
			k := c.Direction + "s " + c.Broker + " channel " + c.Channel
			if _, ok := m[k]; !ok {
				m[k] = c.Ref
			}
		}
		return m
	}
	diff := func(class, what string, om, nm map[string]string) {
		var keys []string
		for k := range om {
			keys = append(keys, k)
		}
		for k := range nm {
			if _, ok := om[k]; !ok {
				keys = append(keys, k)
			}
		}
		slices.Sort(keys)
		for _, k := range keys {
			oref, inO := om[k]
			nref, inN := nm[k]
			switch {
			case inO && !inN:
				inv.Changes = append(inv.Changes, Change{class, svc, "source " + what + " removed: " + k, oref})
			case inN && !inO:
				inv.Changes = append(inv.Changes, Change{class, svc, "source " + what + " added: " + k, nref})
			}
		}
	}
	diff("api", "route", routes(o), routes(n))
	diff("event", "messaging", chans(o), chans(n))
}
