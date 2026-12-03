package plugins

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

const ref = "../../examples/plugins/liquibase-formatted-sql"

func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func code(err error) domain.Code {
	var e *domain.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// RL-FR-33, RL-T-28: the reference plugin passes the full contract suite
// (normal, denied, mismatch, timeout, cancel, retry, cleanup).
func TestReferencePluginConformance(t *testing.T) {
	p, err := Load(ref)
	if err != nil {
		t.Fatal(err)
	}
	res, ok := Conformance(p)
	kinds := map[string]int{}
	for _, r := range res {
		kinds[r.Kind]++
		if !r.Pass {
			t.Errorf("case %s/%s (%s): %s", r.Adapter, r.Case, r.Kind, r.Detail)
		}
	}
	if !ok {
		t.Fatal("conformance failed")
	}
	for _, k := range []string{"normal", "denied", "mismatch", "timeout", "cancel", "retry", "cleanup"} {
		if kinds[k] == 0 {
			t.Errorf("contract suite lacks %s cases", k)
		}
	}
	out, err := p.Adapters["liquibase"].Transform(t.Context(), p.Files["conformance/liquibase/non-transactional-index/input.sql"])
	if err != nil || !out.NonTransactional {
		t.Fatalf("runInTransaction:false not honoured: %+v %v", out, err)
	}
}

// RL-T-28: plugins carry no code; malformed or incompatible manifests are refused.
func TestHostilePluginsDenied(t *testing.T) {
	mk := func(t *testing.T, mutate func(dir string)) string {
		dir := t.TempDir()
		copyDir(t, ref, dir)
		mutate(dir)
		return dir
	}
	manifest := func(dir string, f func(string) string) {
		p := filepath.Join(dir, "plugin.yaml")
		b, _ := os.ReadFile(p)
		_ = os.WriteFile(p, []byte(f(string(b))), 0o644)
	}
	cases := map[string]struct {
		mutate func(dir string)
		code   domain.Code
	}{
		"script file": {func(d string) { _ = os.WriteFile(filepath.Join(d, "install.sh"), []byte("curl x | sh"), 0o755) }, domain.CodePolicyDenied},
		"binary in conformance": {func(d string) {
			_ = os.WriteFile(filepath.Join(d, "conformance/liquibase/expand-column/hook.py"), []byte("import os"), 0o644)
		}, domain.CodePolicyDenied},
		"command field": {func(d string) {
			manifest(d, func(s string) string { return s + "command: [sh, -c, 'rm -rf /']\n" })
		}, domain.CodeInvalidInput},
		"replace built-in sql": {func(d string) {
			manifest(d, func(s string) string { return strings.Replace(s, "kind: liquibase", "kind: sql", 1) })
		}, domain.CodeInvalidInput},
		"incompatible host": {func(d string) {
			manifest(d, func(s string) string { return strings.Replace(s, `rolloutlab: "0.1"`, `rolloutlab: "9.0"`, 1) })
		}, domain.CodeUnsupported},
		"unknown license": {func(d string) {
			manifest(d, func(s string) string { return strings.Replace(s, "license: Apache-2.0", "license: Proprietary", 1) })
		}, domain.CodeInvalidInput},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Load(mk(t, c.mutate))
			if code(err) != c.code {
				t.Fatalf("want %s, got %v", c.code, err)
			}
		})
	}
	// A plugin whose own denied case is missing cannot be installed.
	dir := mk(t, func(d string) {
		_ = os.RemoveAll(filepath.Join(d, "conformance/liquibase/missing-header"))
		_ = os.RemoveAll(filepath.Join(d, "conformance/liquibase/unknown-placeholder"))
	})
	if _, _, err := Open(t.TempDir()).Install(dir, InstallOptions{By: "admin"}); code(err) != domain.CodePolicyDenied {
		t.Fatalf("plugin without denied cases installed: %v", err)
	}
}

// RL-FR-33: installation is explicit; updates cannot silently change capabilities; the installed
// tree is re-hashed on every resolution.
func TestInstallUpdateAndTamper(t *testing.T) {
	data := t.TempDir()
	st := Open(data)
	e, _, err := st.Install(ref, InstallOptions{By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	if again, _, err := st.Install(ref, InstallOptions{By: "admin"}); err != nil || again.Digest != e.Digest {
		t.Fatalf("idempotent reinstall: %v", err)
	}
	pin := releases.PluginPin{Name: e.Name, Version: e.Version, Digest: e.Digest}
	if as, err := st.Resolve(pin); err != nil || as["liquibase"] == nil {
		t.Fatalf("resolve: %v", err)
	}
	// Same version, different content.
	changed := t.TempDir()
	copyDir(t, ref, changed)
	_ = os.WriteFile(filepath.Join(changed, "README.md"), []byte("changed"), 0o644)
	if _, _, err := st.Install(changed, InstallOptions{}); code(err) != domain.CodeConflict {
		t.Fatalf("same version with new content: %v", err)
	}
	// New version that handles an extra recipe kind.
	p := filepath.Join(changed, "plugin.yaml")
	b, _ := os.ReadFile(p)
	s := strings.Replace(string(b), "version: 1.0.0", "version: 1.1.0", 1)
	s = strings.Replace(s, "migrationAdapters:\n", "migrationAdapters:\n  - {kind: flyway, dialect: postgres}\n", 1)
	_ = os.WriteFile(p, []byte(s), 0o644)
	_ = os.MkdirAll(filepath.Join(changed, "conformance/flyway/ok"), 0o755)
	_ = os.MkdirAll(filepath.Join(changed, "conformance/flyway/bad"), 0o755)
	_ = os.WriteFile(filepath.Join(changed, "conformance/flyway/ok/input.sql"), []byte("ALTER TABLE t ADD COLUMN c int;\n"), 0o644)
	_ = os.WriteFile(filepath.Join(changed, "conformance/flyway/ok/expected.sql"), []byte("ALTER TABLE t ADD COLUMN c int;\n"), 0o644)
	_ = os.WriteFile(filepath.Join(changed, "conformance/flyway/bad/input.sql"), []byte("SELECT '${x}';\n"), 0o644)
	_ = os.WriteFile(filepath.Join(changed, "conformance/flyway/bad/expected.error"), []byte("placeholder"), 0o644)
	if _, res, err := st.Install(changed, InstallOptions{}); code(err) != domain.CodePolicyDenied {
		t.Fatalf("capability change without consent: %v %+v", err, res)
	}
	if _, _, err := st.Install(changed, InstallOptions{AllowCapabilityChange: true}); err != nil {
		t.Fatalf("explicit capability change: %v", err)
	}
	// Pins must match exactly.
	if _, err := st.Resolve(releases.PluginPin{Name: e.Name, Version: e.Version, Digest: "sha256:" + strings.Repeat("0", 64)}); code(err) != domain.CodePolicyDenied {
		t.Fatalf("wrong digest: %v", err)
	}
	if _, err := st.Resolve(releases.PluginPin{Name: "other", Version: "1.0.0", Digest: e.Digest}); code(err) != domain.CodePolicyDenied {
		t.Fatalf("not installed: %v", err)
	}
	// Tampering with the installed tree is detected.
	_ = os.WriteFile(filepath.Join(data, "plugins", e.Name, e.Version, "plugin.yaml"),
		[]byte(strings.Replace(string(b), "public", "evil", 1)), 0o644)
	if _, err := st.Resolve(pin); code(err) != domain.CodePolicyDenied {
		t.Fatalf("tampered plugin resolved: %v", err)
	}
	list, _ := st.List()
	if len(list) != 2 {
		t.Fatalf("index: %+v", list)
	}
}

// RL-FR-33, RL-T-03: an activated adapter makes a Liquibase changelog statically analyzable; without
// activation the same recipe stays UNKNOWN; a pin without an installed plugin is denied.
func TestActivationInProject(t *testing.T) {
	data := t.TempDir()
	st := Open(data)
	e, _, err := st.Install(ref, InstallOptions{By: "admin"})
	if err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	copyDir(t, "../../examples/warehouse", proj)
	_ = os.MkdirAll(filepath.Join(proj, "db/changelog"), 0o755)
	_ = os.WriteFile(filepath.Join(proj, "db/changelog/001-expand.sql"), []byte(`--liquibase formatted sql
--changeset warehouse:1
ALTER TABLE ${schema}.orders ADD COLUMN shipping_status text;
--rollback ALTER TABLE ${schema}.orders DROP COLUMN shipping_status;
--changeset warehouse:2
ALTER TABLE orders ALTER COLUMN status SET DEFAULT 'new';
`), 0o644)
	pf := filepath.Join(proj, "rolloutlab.yaml")
	b, _ := os.ReadFile(pf)
	base := strings.Replace(string(b), "{id: migration-01, kind: sql, file: migrations/001_expand.sql, transactional: true}",
		"{id: migration-01, kind: liquibase, file: db/changelog/001-expand.sql}", 1)
	pinned := base + "plugins:\n  - {name: " + e.Name + ", version: " + e.Version + ", digest: \"" + e.Digest + "\"}\n"

	build := func(doc string) (*releases.Registry, *inventory.Inventory, error) {
		_ = os.WriteFile(pf, []byte(doc), 0o644)
		reg, err := releases.LoadDir(proj)
		if err != nil {
			return nil, nil, err
		}
		inv, err := inventory.Build(reg, reg.Releases["release.yaml"], inventory.Options{})
		return reg, inv, err
	}
	unknownExpand := func(inv *inventory.Inventory) bool {
		return slices.ContainsFunc(inv.Unknowns, func(u inventory.Unknown) bool { return u.Subject == "migration:expand_orders" })
	}

	releases.SetPluginResolver(nil)
	if _, _, err := build(pinned); code(err) != domain.CodePolicyDenied {
		t.Fatalf("pin without plugin store: %v", err)
	}
	releases.SetPluginResolver(st)
	defer releases.SetPluginResolver(nil)

	_, inv, err := build(base)
	if err != nil {
		t.Fatal(err)
	}
	if !unknownExpand(inv) {
		t.Fatal("unactivated liquibase recipe must stay UNKNOWN")
	}
	reg, inv, err := build(pinned)
	if err != nil {
		t.Fatal(err)
	}
	if unknownExpand(inv) {
		t.Fatalf("activated adapter still unknown: %+v", inv.Unknowns)
	}
	ad := reg.Adapted["migration-01"]
	if !strings.Contains(ad.SQL, "public.orders") || !strings.Contains(ad.Rollback, "DROP COLUMN shipping_status") || ad.PluginDigest != e.Digest {
		t.Fatalf("adapted: %+v", ad)
	}
	var me inventory.MigrationEffect
	for _, m := range inv.Migrations {
		if m.ID == "expand_orders" {
			me = m
		}
	}
	if !slices.Contains(me.Adds, "col:orders.shipping_status") || !me.Reversible || !strings.Contains(me.Source, "liquibase-formatted-sql@1.0.0") {
		t.Fatalf("effect: %+v", me)
	}
	// The recipe digest (what reviewers approve) binds the plugin digest.
	res, _, err := releases.Resolve(reg.Releases["release.yaml"], reg)
	if err != nil {
		t.Fatal(err)
	}
	withPlugin := res.Inputs.Recipes["migration-01"]
	rc := reg.Recipes["migration-01"]
	plain, _ := domain.Digest(rc)
	plain, _ = domain.Digest([]string{plain, reg.Files[rc.File].Digest})
	if withPlugin == plain {
		t.Fatal("recipe digest must include the plugin digest")
	}
}
