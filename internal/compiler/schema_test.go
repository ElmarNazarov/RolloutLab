package compiler

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/schemas"
)

// irJSON compiles the warehouse example and returns its generic JSON form.
func irJSON(t *testing.T) map[string]any {
	t.Helper()
	b, err := json.Marshal(warehouseIR(t, "release.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func mutate(t *testing.T, f func(ir map[string]any)) map[string]any {
	t.Helper()
	ir := irJSON(t)
	f(ir)
	return ir
}

// RL-FR-07, RL-NFR-01: the compiled IR validates against
// schemas/ir/ir.v1.schema.json, and the schema mirrors crates/ir validate() limits.
func TestIRValidatesAgainstSchema(t *testing.T) {
	if err := releases.ValidateJSON(schemas.IR, irJSON(t)); err != nil {
		t.Fatalf("warehouse IR does not validate: %v", err)
	}
	model := func(ir map[string]any) map[string]any { return ir["model"].(map[string]any) }
	svc0 := func(ir map[string]any) map[string]any {
		return model(ir)["services"].([]any)[0].(map[string]any)
	}
	many := func(n int, mk func(i int) any) []any {
		out := make([]any, n)
		for i := range out {
			out[i] = mk(i)
		}
		return out
	}
	accept := map[string]map[string]any{
		// The Rust identifier rule allows a leading '.', '_' or '-'.
		"leading underscore service name": mutate(t, func(ir map[string]any) { svc0(ir)["name"] = "_api" }),
		"explicit empty dependsOn": mutate(t, func(ir map[string]any) {
			model(ir)["migrations"].([]any)[0].(map[string]any)["dependsOn"] = []any{}
		}),
		"64 flags": mutate(t, func(ir map[string]any) {
			model(ir)["flags"] = many(64, func(i int) any {
				return map[string]any{"name": fmt.Sprintf("f%d", i), "initial": false, "target": true}
			})
		}),
	}
	for name, ir := range accept {
		if err := releases.ValidateJSON(schemas.IR, ir); err != nil {
			t.Errorf("%s: rejected: %v", name, err)
		}
	}
	reject := map[string]map[string]any{
		"65 flags": mutate(t, func(ir map[string]any) {
			model(ir)["flags"] = many(65, func(i int) any {
				return map[string]any{"name": fmt.Sprintf("f%d", i), "initial": false, "target": true}
			})
		}),
		"65 channels": mutate(t, func(ir map[string]any) {
			model(ir)["channels"] = many(65, func(i int) any { return map[string]any{"name": fmt.Sprintf("c%d", i), "kind": "queue"} })
		}),
		"1025 unknowns": mutate(t, func(ir map[string]any) {
			model(ir)["unknowns"] = many(1025, func(i int) any { return map[string]any{"subject": fmt.Sprintf("flag:f%d", i), "reason": "r"} })
		}),
		"65 invariants": mutate(t, func(ir map[string]any) {
			model(ir)["invariants"] = many(65, func(i int) any { return map[string]any{"id": fmt.Sprintf("i%d", i), "kind": "availability"} })
		}),
		"65 candidates": mutate(t, func(ir map[string]any) {
			ir["candidates"] = many(65, func(i int) any { return map[string]any{"id": fmt.Sprintf("c%d", i), "actions": []any{}} })
		}),
		"9 versions": mutate(t, func(ir map[string]any) {
			vs := svc0(ir)["versions"].(map[string]any)
			var spec any
			for _, v := range vs {
				spec = v
			}
			for i := 0; i < 9; i++ {
				vs[fmt.Sprintf("v%d", i)] = spec
			}
		}),
		"129-char service name": mutate(t, func(ir map[string]any) { svc0(ir)["name"] = strings.Repeat("a", 129) }),
		"bad flag name": mutate(t, func(ir map[string]any) {
			model(ir)["flags"] = []any{map[string]any{"name": "a b", "initial": false, "target": true}}
		}),
		"bad version label": mutate(t, func(ir map[string]any) {
			vs := svc0(ir)["versions"].(map[string]any)
			for _, v := range vs {
				vs["v/1"] = v
				break
			}
		}),
		"removes with irreversible false": mutate(t, func(ir map[string]any) {
			for _, m := range model(ir)["migrations"].([]any) {
				mm := m.(map[string]any)
				if rm, _ := mm["removes"].([]any); len(rm) > 0 {
					mm["irreversible"] = false
					return
				}
			}
			t.Fatal("warehouse IR has no removing migration")
		}),
		"dependsOn not strings": mutate(t, func(ir map[string]any) {
			model(ir)["migrations"].([]any)[0].(map[string]any)["dependsOn"] = []any{1}
		}),
		"unknown migration field": mutate(t, func(ir map[string]any) {
			model(ir)["migrations"].([]any)[0].(map[string]any)["sql"] = "DROP TABLE x"
		}),
	}
	for name, ir := range reject {
		if err := releases.ValidateJSON(schemas.IR, ir); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// The schema's caps and identifier pattern are the Rust engine's constants (crates/ir/src/validate.rs).
func TestIRSchemaCapsMatchRustConstants(t *testing.T) {
	src, err := os.ReadFile("../../crates/ir/src/validate.rs")
	if err != nil {
		t.Skipf("Rust sources not available: %v", err)
	}
	rust := map[string]int{}
	for _, m := range regexp.MustCompile(`pub const (MAX_[A-Z_]+): (?:usize|u32) = ([0-9_]+);`).FindAllSubmatch(src, -1) {
		n, _ := strconv.Atoi(strings.ReplaceAll(string(m[2]), "_", ""))
		rust[string(m[1])] = n
	}
	b, err := fs.ReadFile(schemas.FS, schemas.IR)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(b, &s); err != nil {
		t.Fatal(err)
	}
	get := func(path ...string) any {
		var cur any = s
		for _, p := range path {
			cur = cur.(map[string]any)[p]
		}
		return cur
	}
	mp := []string{"properties", "model", "properties"}
	check := func(rustName, kw string, path ...string) {
		t.Helper()
		got, ok := get(path...).(map[string]any)[kw].(float64)
		if !ok || int(got) != rust[rustName] || rust[rustName] == 0 {
			t.Errorf("%v %s = %v, Rust %s = %d", path, kw, got, rustName, rust[rustName])
		}
	}
	check("MAX_SERVICES", "maxItems", append(mp, "services")...)
	check("MAX_MIGRATIONS", "maxItems", append(mp, "migrations")...)
	check("MAX_FLAGS", "maxItems", append(mp, "flags")...)
	check("MAX_CHANNELS", "maxItems", append(mp, "channels")...)
	check("MAX_UNKNOWNS", "maxItems", append(mp, "unknowns")...)
	check("MAX_INVARIANTS", "maxItems", append(mp, "invariants")...)
	check("MAX_CANDIDATES", "maxItems", "properties", "candidates")
	check("MAX_VERSIONS_PER_SERVICE", "maxProperties", append(mp, "services", "items", "properties", "versions")...)
	check("MAX_REPLICAS", "maximum", append(mp, "services", "items", "properties", "replicas")...)
	if p := get("$defs", "ident", "pattern"); p != `^[A-Za-z0-9._-]{1,128}$` {
		t.Errorf("identifier pattern %v does not match Rust ident_ok", p)
	}
}
