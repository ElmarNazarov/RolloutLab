package inventory

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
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

// RL-FR-11, RL-T-10, SD-05: a repo-controlled health path cannot redirect the worker's health probe to
// another host (userinfo "@", scheme, backslash or a missing leading '/').
func TestHostileHealthPathRejected(t *testing.T) {
	for _, h := range []string{"@attacker.example/x", "http://evil/", "/ok@evil", `/a\b`, "health", "//evil/x", "/a b"} {
		if ValidHealthPath(h) {
			t.Fatalf("accepted health path %q", h)
		}
		compose := "services:\n  api:\n    image: x/api:1\n    labels: {rolloutlab.io/health: \"" + strings.ReplaceAll(h, `\`, `\\`) + "\"}\n"
		var he *HostileError
		if _, err := ParseCompose([]byte(compose), "c.yaml"); !errors.As(err, &he) {
			t.Fatalf("compose health %q not rejected: %v", h, err)
		}
		k8s := "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: api}\nspec:\n  template:\n    spec:\n      containers: [{name: api, image: x/api:1, readinessProbe: {httpGet: {path: \"" +
			strings.ReplaceAll(h, `\`, `\\`) + "\", port: 8080}}}]\n"
		if _, err := ParseKubernetes([]byte(k8s), "k.yaml"); !errors.As(err, &he) {
			t.Fatalf("k8s health %q not rejected: %v", h, err)
		}
	}
	for _, h := range []string{"/", "/healthz", "/ready?full=1", "/a/b-c_d.e~f"} {
		if !ValidHealthPath(h) {
			t.Fatalf("rejected health path %q", h)
		}
	}
}

// RL-FR-23: a down script's destructive effects are reported (dropped columns and tables, deleting
// DML, anything unparsed); additive or metadata-only reversals are not destructive.
func TestDestructiveEffects(t *testing.T) {
	got := DestructiveEffects("BEGIN;\nALTER TABLE orders DROP COLUMN shipping_status;\nDROP TABLE IF EXISTS public.audit;\nDELETE FROM orders WHERE id > 3;\nALTER TABLE orders ALTER COLUMN qty TYPE smallint;\nCOMMIT;")
	want := []string{"data: DELETE FROM orders WHERE id > 3", "orders.shipping_status", "table audit", "unparsed: ALTER TABLE orders ALTER COLUMN qty TYPE smallint"}
	if !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	if d := DestructiveEffects("ALTER TABLE orders ALTER COLUMN status DROP DEFAULT; DROP INDEX IF EXISTS orders_sku_idx; ALTER TABLE orders ALTER COLUMN status DROP NOT NULL; INSERT INTO t (a) VALUES (1);"); len(d) != 0 {
		t.Fatalf("non-destructive reversal flagged: %q", d)
	}
	// RL-FR-23: a multi-action ALTER TABLE or an upsert must not hide a lossy step behind a
	// harmless-looking first action, or a reverse trial could claim a lossless ROLLBACK_TESTED.
	for src, want := range map[string][]string{
		"ALTER TABLE orders ADD COLUMN x int, DROP COLUMN shipping_status;":                            {"orders.shipping_status"},
		"ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'a', DROP COLUMN shipping_status;":         {"orders.shipping_status"},
		"ALTER TABLE orders ADD COLUMN x numeric(10,2), ADD COLUMN y int;":                             nil,
		"INSERT INTO orders (id, status) VALUES (1, 'a') ON CONFLICT (id) DO UPDATE SET status = 'a';": {"data: INSERT INTO orders (id, status) VALUES (1, 'a') ON CONFLICT (id) DO UPDATE SET status = 'a'"},
		"INSERT INTO orders (id, status) VALUES (1, 'a') ON CONFLICT (id) DO NOTHING;":                 nil,
		"ALTER TABLE orders ADD COLUMN x int, ALTER COLUMN qty TYPE smallint;":                         {"unparsed: ALTER TABLE orders ADD COLUMN x int, ALTER COLUMN qty TYPE smallint"},
	} {
		if got := DestructiveEffects(src); !slices.Equal(got, want) {
			t.Errorf("%s: got %q want %q", src, got, want)
		}
	}
}

// copyWarehouse copies the example project into a temp dir for tests that add source files.
func copyWarehouse(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	src := "../../examples/warehouse"
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(dir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// buildWithSourceFile adds app/v2/huge_queries.py of the given size (SQL first, padding after) under the
// given file cap and returns the inventory.
func buildWithSourceFile(t *testing.T, size, cap int64) *Inventory {
	t.Helper()
	if err := releases.SetSourceLimits(releases.SourceLimits{MaxFileBytes: cap, MaxTreeBytes: 256 << 20, MaxReleaseBytes: 256 << 20}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = releases.SetSourceLimits(releases.DefaultSourceLimits()) })
	dir := copyWarehouse(t)
	big := make([]byte, size)
	for i := range big {
		big[i] = ' '
	}
	copy(big, "Q = \"SELECT status FROM orders\"\n")
	if err := os.WriteFile(filepath.Join(dir, "app", "v2", "huge_queries.py"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Build(reg, reg.Releases["release.yaml"], Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	return inv
}

func hugeUnknown(inv *Inventory) (reason string, wrongVersion bool) {
	for _, u := range inv.Unknowns {
		if u.Subject == "service:api@new" && strings.Contains(u.Reason, "app/v2/huge_queries.py") {
			reason = u.Reason
		}
		if u.Subject == "service:api@old" && strings.Contains(u.Reason, "huge_queries.py") {
			wrongVersion = true
		}
	}
	return reason, wrongVersion
}

func requires(inv *Inventory, svc, version, item string) bool {
	for _, u := range inv.Usage {
		if u.Service == svc && u.Version == version && slices.Contains(u.Requires, item) {
			return true
		}
	}
	return false
}

// RL-FR-27, RL-FR-04, RL-FR-10: a source file above the analysis cap is not statically analysed; it must
// be reported as an inventory Unknown naming the file, the service version and the cap, never fed to the
// scanner as empty content (which would silently drop its field usage). One byte above the cap is
// enough; the file at the cap is analysed (TestLargeSourceFileAnalysed).
func TestOversizedSourceFileReportedAsUnknown(t *testing.T) {
	const cap = 1 << 20
	inv := buildWithSourceFile(t, cap+1, cap)
	reason, wrong := hugeUnknown(inv)
	if wrong {
		t.Fatal("oversized file attributed to the wrong version")
	}
	if !strings.Contains(reason, "exceeds the source file analysis limit (1048576 bytes)") ||
		!strings.Contains(reason, "not statically analysed") {
		t.Fatalf("oversized source file not reported as an unknown with its limit: %q", reason)
	}
	if requires(inv, "api", "new", "col:orders.status") {
		t.Fatal("usage of a file that was not analysed leaked into the inventory")
	}
}

// RL-FR-27: files just below and at the cap, and one far above the previous 4 MiB threshold, are
// analysed, so their field usage is in the inventory and nothing is reported unknown for them.
func TestLargeSourceFileAnalysed(t *testing.T) {
	for name, tc := range map[string]struct{ size, cap int64 }{
		"below the cap":            {1<<20 - 1, 1 << 20},
		"at the cap":               {1 << 20, 1 << 20},
		"above 4 MiB, default cap": {5 << 20, releases.DefaultSourceLimits().MaxFileBytes},
	} {
		t.Run(name, func(t *testing.T) {
			inv := buildWithSourceFile(t, tc.size, tc.cap)
			if reason, _ := hugeUnknown(inv); reason != "" {
				t.Fatalf("analysed file reported unknown: %q", reason)
			}
			if !requires(inv, "api", "new", "col:orders.status") {
				t.Fatalf("usage from the large file is missing: %+v", inv.Usage)
			}
		})
	}
}

// RL-FR-04, RL-FR-10: a source tree entry that is not a regular file (here a symlink, never followed)
// is reported as a service unknown with the reason it was excluded, not as an oversized file.
func TestExcludedSourceEntryReportedWithReason(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	src := "../../examples/warehouse"
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		dst := filepath.Join(dir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "app", "v2", "linked_queries.py")); err != nil {
		t.Fatal(err)
	}
	reg, err := releases.LoadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	inv, err := Build(reg, reg.Releases["release.yaml"], Options{ApprovedContracts: map[string]bool{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range inv.Unknowns {
		if u.Subject == "service:api@new" && strings.Contains(u.Reason, "app/v2/linked_queries.py") {
			if strings.Contains(u.Reason, "MaxFileBytes") || !strings.Contains(u.Reason, "not statically analysed") {
				t.Fatalf("excluded entry reported with the wrong reason: %q", u.Reason)
			}
			return
		}
	}
	t.Fatalf("excluded source entry not reported as unknown: %+v", inv.Unknowns)
}

// RL-FR-11, RL-NFR-12: services declare the paths they write (compose tmpfs and named-volume
// targets, Kubernetes emptyDir mounts, or the rolloutlab.io/writable-paths label); the lab gives
// exactly those paths a size-capped tmpfs over an otherwise read-only rootfs. Unsafe paths are
// rejected like any other hostile setting.
func TestDeclaredWritablePaths(t *testing.T) {
	doc := `services:
  api:
    image: x/api:1
    tmpfs: ["/app/cache:size=64m", /app/uploads]
    volumes: ["spool:/var/spool/api"]
    labels: {rolloutlab.io/writable-paths: "/app/state, /app/cache"}
  cache:
    image: redis:7
    tmpfs: /scratch
volumes:
  spool: {}
`
	s, err := ParseCompose([]byte(doc), "compose.yaml")
	if err != nil || len(s) != 2 {
		t.Fatal(err)
	}
	if want := []string{"/app/cache", "/app/state", "/app/uploads", "/var/spool/api"}; !slices.Equal(s[0].Writable, want) {
		t.Fatalf("api writable paths: %v want %v", s[0].Writable, want)
	}
	if !slices.Equal(s[1].Writable, []string{"/scratch"}) {
		t.Fatalf("cache writable paths: %v", s[1].Writable)
	}
	k8s := `apiVersion: apps/v1
kind: Deployment
metadata: {name: api}
spec:
  template:
    spec:
      volumes: [{name: scratch, emptyDir: {}}, {name: cfg, configMap: {name: c}}]
      containers:
        - name: api
          image: x/api@sha256:aaaa
          volumeMounts: [{name: scratch, mountPath: /work}, {name: cfg, mountPath: /etc/api}]
`
	ks, err := ParseKubernetes([]byte(k8s), "k.yaml")
	if err != nil || len(ks) != 1 || !slices.Equal(ks[0].Writable, []string{"/work"}) {
		t.Fatalf("k8s writable paths: %v %+v", err, ks)
	}
	for _, p := range []string{"relative/path", "/", "/proc/self", "/sys", "/dev/shm", "/app/../etc", "/a b"} {
		bad := "services:\n  api:\n    image: x/api:1\n    tmpfs: [\"" + p + "\"]\n"
		var he *HostileError
		if _, err := ParseCompose([]byte(bad), "c.yaml"); !errors.As(err, &he) {
			t.Errorf("writable path %q accepted: %v", p, err)
		}
	}
	many := "services:\n  api:\n    image: x/api:1\n    tmpfs: [/a1, /a2, /a3, /a4, /a5, /a6, /a7, /a8]\n"
	var he *HostileError
	if _, err := ParseCompose([]byte(many), "c.yaml"); !errors.As(err, &he) {
		t.Errorf("more than %d writable paths accepted: %v", MaxWritablePaths, err)
	}
}
