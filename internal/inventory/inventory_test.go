package inventory

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func TestDDLEffectsSchemaQualified(t *testing.T) {
	sc := &Schema{Tables: map[string]*Table{"orders": {Name: "orders", Columns: map[string]*Column{"status": {Name: "status"}}}}}
	eff := ApplyDDL(sc, "ALTER TABLE public.orders ADD COLUMN shipping_status text;\nALTER TABLE billing.orders ADD COLUMN x int;")
	if len(eff.Adds) == 0 || eff.Adds[0] != "col:orders.shipping_status" {
		t.Fatalf("public-qualified table not understood: %+v", eff)
	}
	if len(eff.Unparsed) != 1 {
		t.Fatalf("non-default schema must stay unparsed (UNKNOWN): %+v", eff.Unparsed)
	}
}

func TestDDLEffects(t *testing.T) {
	s := NewSchema()
	ApplyDDL(s, "CREATE TABLE orders (id bigserial PRIMARY KEY, sku text NOT NULL, status text);")
	e := ApplyDDL(s, `ALTER TABLE orders ADD COLUMN shipping_status text NOT NULL DEFAULT 'new';
		-- comment; with semicolon
		ALTER TABLE orders RENAME COLUMN sku TO item_sku;
		ALTER TABLE orders ADD COLUMN must text NOT NULL;
		CREATE INDEX CONCURRENTLY orders_status_idx ON orders (status);
		DO $$ BEGIN PERFORM 1; END $$;`)
	for _, want := range []string{"col:orders.shipping_status", "col:orders.item_sku", "notnull:orders.must"} {
		if !slices.Contains(e.Adds, want) {
			t.Fatalf("adds missing %s: %v", want, e.Adds)
		}
	}
	if !slices.Contains(e.Removes, "col:orders.sku") || slices.Contains(e.Adds, "notnull:orders.shipping_status") {
		t.Fatalf("removes %v adds %v", e.Removes, e.Adds)
	}
	if e.Transactional {
		t.Fatal("CONCURRENTLY must be non-transactional")
	}
	if len(e.Unparsed) != 1 || !strings.HasPrefix(e.Unparsed[0], "DO $$") {
		t.Fatalf("unparsed must be reported: %v", e.Unparsed)
	}
}

func TestStaticScan(t *testing.T) {
	s := NewSchema()
	ApplyDDL(s, "CREATE TABLE orders (id bigserial PRIMARY KEY, sku text, qty int, status text);")
	files := map[string][]byte{
		"app.py": []byte(`c.execute("INSERT INTO orders (sku, qty) VALUES (%s, %s) RETURNING id")
x = c.execute("SELECT id, status FROM orders WHERE sku = %s")
y = f"SELECT * FROM {table}"
`),
	}
	u := ScanSource(files, "abcdef1234567890", s)
	if !slices.Contains(u.Reads["orders"], "status") || !slices.Contains(u.Inserts["orders"], "qty") {
		t.Fatalf("%+v", u)
	}
	if len(u.Dynamic) != 1 || !strings.HasPrefix(u.Dynamic[0], "app.py@abcdef123456:3") {
		t.Fatalf("dynamic SQL must be flagged with provenance: %v", u.Dynamic)
	}
	if !strings.HasPrefix(u.Evidence[0], "app.py@abcdef123456:1") {
		t.Fatalf("provenance: %v", u.Evidence)
	}
}

// RL-T-10: hostile manifests are rejected before anything is launched.
func TestHostileComposeRejected(t *testing.T) {
	bad := `services:
  api:
    image: x/api:1
    privileged: true
    network_mode: host
    cap_add: [SYS_ADMIN]
    volumes: ["/var/run/docker.sock:/var/run/docker.sock", "/etc:/host-etc"]
    pid: host
networks:
  ext: {external: true}
`
	_, err := ParseCompose([]byte(bad), "compose.yaml")
	var he *HostileError
	if !errors.As(err, &he) || len(he.Findings) < 6 {
		t.Fatalf("hostile manifest not fully rejected: %v", err)
	}
	k8s := `apiVersion: apps/v1
kind: Deployment
metadata: {name: api}
spec:
  replicas: 2
  template:
    spec:
      hostNetwork: true
      volumes: [{name: h, hostPath: {path: /}}]
      containers: [{name: api, image: x/api:1, securityContext: {privileged: true}}]
`
	if _, err := ParseKubernetes([]byte(k8s), "k8s.yaml"); !errors.As(err, &he) || len(he.Findings) != 3 {
		t.Fatalf("hostile k8s not rejected: %v", err)
	}
}

func TestKubernetesStrategy(t *testing.T) {
	doc := `apiVersion: apps/v1
kind: Deployment
metadata: {name: api, labels: {rolloutlab.io/owner: team}}
spec:
  replicas: 4
  strategy: {type: RollingUpdate, rollingUpdate: {maxSurge: 25%, maxUnavailable: 1}}
  template:
    spec:
      containers:
        - name: api
          image: x/api@sha256:aaaa
          readinessProbe: {httpGet: {path: /ready, port: 8080}}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: flags, annotations: {rolloutlab.io/flags: "true"}}
data: {use_new_reader: "false"}
`
	s, err := ParseKubernetes([]byte(doc), "k.yaml")
	if err != nil || len(s) != 1 {
		t.Fatal(err)
	}
	if s[0].Replicas != 4 || s[0].MaxSurge != 1 || s[0].MaxUnavailable != 1 || s[0].Health != "/ready" || s[0].Port != 8080 || s[0].Flags["use_new_reader"] != "false" {
		t.Fatalf("%+v", s[0])
	}
}

func TestWarehouseInventory(t *testing.T) {
	reg, err := releases.LoadDir("../../examples/warehouse")
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Build(reg, reg.Releases["release.yaml"], Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(inv.Services) != 1 || inv.Services[0].OldReplicas != 2 || inv.Services[0].Owner != "team-orders" {
		t.Fatalf("services: %+v", inv.Services)
	}
	var v1, v2 VersionUsage
	for _, u := range inv.Usage {
		if u.Version == "old" {
			v1 = u
		} else {
			v2 = u
		}
	}
	if !slices.Contains(v1.Requires, "col:orders.status") || slices.Contains(v2.Requires, "col:orders.status") || !slices.Contains(v2.Requires, "col:orders.shipping_status") {
		t.Fatalf("usage v1=%v v2=%v", v1.Requires, v2.Requires)
	}
	if !slices.Contains(v1.Invalidates, "backfilled:orders.shipping_status") {
		t.Fatalf("v1 inserts without shipping_status must invalidate the backfill: %v", v1.Invalidates)
	}
	if len(v1.Provenance) == 0 || !strings.Contains(v1.Provenance[0].Reference, "app/v1/app.py@3f8a1c0d9e2b:") {
		t.Fatalf("static provenance missing: %+v", v1.Provenance)
	}
	if len(inv.Migrations) != 3 || !slices.Contains(inv.Migrations[2].Removes, "col:orders.status") || inv.Migrations[1].Adds[0] != "backfilled:orders.shipping_status" {
		t.Fatalf("migrations: %+v", inv.Migrations)
	}
	hasEdge := false
	for _, e := range inv.Edges {
		if e.From == "api" && e.To == "postgres" && e.Kind == "declared" {
			hasEdge = true
		}
	}
	if !hasEdge {
		t.Fatalf("edges: %+v", inv.Edges)
	}
	classes := map[string]bool{}
	for _, c := range inv.Changes {
		classes[c.Class] = true
	}
	for _, c := range []string{"db", "api", "image"} {
		if !classes[c] {
			t.Fatalf("change class %s missing: %+v", c, inv.Changes)
		}
	}
}

// RL-T-03: unknown migration adapters and unparsed statements are reported, not silently valid.
func TestUnknownMigrationReported(t *testing.T) {
	reg, _ := releases.LoadDir("../../examples/warehouse")
	spec := reg.Releases["release.yaml"]
	rc := reg.Recipes["migration-03"]
	rc.Kind = "alembic"
	reg.Recipes["migration-03"] = rc
	inv, err := Build(reg, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range inv.Unknowns {
		if u.Subject == "migration:remove_old_status" {
			found = true
		}
	}
	if !found {
		t.Fatalf("unknown migration not reported: %+v", inv.Unknowns)
	}
}
