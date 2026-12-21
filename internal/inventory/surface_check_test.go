package inventory

import (
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func unknownsWith(inv *Inventory, prefix string) []Unknown {
	var out []Unknown
	for _, u := range inv.Unknowns {
		if strings.HasPrefix(u.Subject, prefix) {
			out = append(out, u)
		}
	}
	return out
}

// RL-FR-04, RL-FR-10: source routes and channels are checked against the release's contracts:
// undeclared routes, declared routes missing from source and channels without an event contract
// are unknowns (never silently accepted); route and channel differences between versions are
// classified as api/event changes linked to the source line.
func TestCheckSurfaceAgainstContracts(t *testing.T) {
	reg := &releases.Registry{Contracts: map[string]releases.Contract{
		"api-v1": {ID: "api-v1", ContractKind: "api", Service: "api", ServiceVersion: "v1", API: &releases.APIContract{Routes: []releases.Route{
			{Method: "POST", Path: "/orders"}, {Method: "GET", Path: "/orders/{id}"}}}},
		"api-v2": {ID: "api-v2", ContractKind: "api", Service: "api", ServiceVersion: "v2", API: &releases.APIContract{Routes: []releases.Route{
			{Method: "POST", Path: "/orders"}, {Method: "GET", Path: "/orders/{id}"}, {Method: "DELETE", Path: "/orders/{id}"}}}},
		"ev-v1": {ID: "ev-v1", ContractKind: "event", Service: "api", ServiceVersion: "v1", Event: &releases.ChannelContract{Channel: "orders.created", Writes: "OrderCreated.v1"}},
	}}
	spec := releases.ReleaseSpec{Contracts: []string{"api-v1", "api-v2", "ev-v1"}}
	svc := Service{Name: "api", Kind: "http", Health: "/healthz"}
	inv := &Inventory{Services: []Service{svc}, Usage: []VersionUsage{
		{Service: "api", Version: "old",
			Routes:    []SourceRoute{{"GET", "/healthz", "go-net/http", "v1/main.go@abc:1"}, {"POST", "/orders", "go-net/http", "v1/main.go@abc:2"}, {"GET", "/orders/{order_id}", "go-net/http", "v1/main.go@abc:3"}},
			Messaging: []SourceChannel{{"orders.created", "rabbitmq", "produce", "v1/main.go@abc:9"}}},
		{Service: "api", Version: "new",
			Routes:    []SourceRoute{{"GET", "/healthz", "go-net/http", "v2/main.go@def:1"}, {"POST", "/orders", "go-net/http", "v2/main.go@def:2"}, {"GET", "/orders/:id", "go-net/http", "v2/main.go@def:3"}, {"PUT", "/orders/{id}", "go-net/http", "v2/main.go@def:4"}},
			Messaging: []SourceChannel{{"orders.created", "rabbitmq", "produce", "v2/main.go@def:9"}}},
	}}
	checkSurface(reg, spec, inv, Options{}, map[string]bool{"api@old": true, "api@new": true})
	if u := unknownsWith(inv, "api:api@old"); len(u) != 0 {
		t.Fatalf("old routes match their contract (health endpoint excluded): %+v", u)
	}
	u := unknownsWith(inv, "api:api@new")
	if len(u) != 2 || !strings.Contains(u[0].Reason+u[1].Reason, "route PUT /orders/{id} at v2/main.go@def:4 is not declared in api-v2") ||
		!strings.Contains(u[0].Reason+u[1].Reason, "route DELETE /orders/{} declared in api-v2 is not found in source") {
		t.Fatalf("new route unknowns: %+v", u)
	}
	if u := unknownsWith(inv, "event:api@old"); len(u) != 0 {
		t.Fatalf("old producer has its contract: %+v", u)
	}
	if u := unknownsWith(inv, "event:api@new"); len(u) != 1 || !strings.Contains(u[0].Reason, "orders.created at v2/main.go@def:9 has no event contract") {
		t.Fatalf("new producer without contract: %+v", u)
	}
	var added bool
	for _, c := range inv.Changes {
		if c.Class == "api" && c.Detail == "source route added: PUT /orders/{}" && c.Source == "v2/main.go@def:4" {
			added = true
		}
		if c.Class == "api" && strings.Contains(c.Detail, "/orders/{}") && strings.HasPrefix(c.Detail, "source route removed") {
			t.Fatalf("parameter renames are not route changes: %+v", c)
		}
	}
	if !added {
		t.Fatalf("changes: %+v", inv.Changes)
	}
}

// RL-FR-04: an HTTP service with an API contract whose source has no recognised route is an
// unknown; a consumer whose contract declares no read class is an unknown too.
func TestCheckSurfaceUnrecognisedFrameworkAndDirection(t *testing.T) {
	reg := &releases.Registry{Contracts: map[string]releases.Contract{
		"api-v1": {ID: "api-v1", ContractKind: "api", Service: "api", ServiceVersion: "v1", API: &releases.APIContract{Routes: []releases.Route{{Method: "GET", Path: "/x"}}}},
		"w-v1":   {ID: "w-v1", ContractKind: "event", Service: "worker", ServiceVersion: "v1", Event: &releases.ChannelContract{Channel: "jobs", Writes: "Job.v1"}},
	}}
	inv := &Inventory{Services: []Service{{Name: "api", Kind: "http"}, {Name: "worker", Kind: "worker"}}, Usage: []VersionUsage{
		{Service: "api", Version: "old"},
		{Service: "worker", Version: "old", Messaging: []SourceChannel{{"jobs", "rabbitmq", "consume", "w/main.go@1:4"}}},
	}}
	checkSurface(reg, releases.ReleaseSpec{Contracts: []string{"api-v1"}}, inv, Options{ApprovedContracts: map[string]bool{"w-v1": true}},
		map[string]bool{"api@old": true, "worker@old": true})
	if u := unknownsWith(inv, "api:api@old"); len(u) != 1 || !strings.Contains(u[0].Reason, "no HTTP route recognised") {
		t.Fatalf("%+v", u)
	}
	if u := unknownsWith(inv, "event:worker@old"); len(u) != 1 || !strings.Contains(u[0].Reason, "declares no read class") {
		t.Fatalf("%+v", u)
	}
}

// RL-FR-04: the FastAPI warehouse routes match their contracts: no new unknowns, no route changes.
func TestWarehouseSurfaceMatchesContracts(t *testing.T) {
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Build(reg, reg.Releases["release.yaml"], Options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"api:", "event:", "source:"} {
		if u := unknownsWith(inv, p); len(u) != 0 {
			t.Fatalf("%s unknowns: %+v", p, u)
		}
	}
	for _, u := range inv.Usage {
		if len(u.Routes) != 3 || u.Routes[0].Framework != "fastapi" {
			t.Fatalf("%s routes: %+v", u.Version, u.Routes)
		}
	}
	for _, c := range inv.Changes {
		if strings.HasPrefix(c.Detail, "source route") {
			t.Fatalf("unexpected route change: %+v", c)
		}
	}
}
