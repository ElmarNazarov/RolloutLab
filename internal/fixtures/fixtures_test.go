package fixtures

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

func profile(t *testing.T) *Profile {
	t.Helper()
	b, err := os.ReadFile("../../examples/warehouse/db/fixture-profile.yaml")
	if err != nil {
		t.Fatal(err)
	}
	p, err := Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// RL-FR-06: a uuid column (UUID primary keys of real projects) gets deterministic, well-formed,
// distinct version-4 UUIDs: same profile and seed give the same values, another seed others.
func TestUUIDColumn(t *testing.T) {
	p, err := Parse([]byte(`{"apiVersion": "rolloutlab.io/v1", "kind": "FixtureProfile", "id": "uuids",
		"tables": [{"name": "events", "rows": 300, "columns": {"event_id": {"gen": "uuid"}}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	a, err := Generate(p, 7, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Generate(p, 7, 0)
	c, _ := Generate(p, 8, 0)
	if a.SQL != b.SQL || a.SQL == c.SQL {
		t.Fatal("uuid values not deterministic per seed")
	}
	re := regexp.MustCompile(`'([0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12})'`)
	m := re.FindAllStringSubmatch(a.SQL, -1)
	if len(m) != 300 {
		t.Fatalf("well-formed v4 uuids: %d of 300\n%.300s", len(m), a.SQL)
	}
	seen := map[string]bool{}
	for _, x := range m {
		if seen[x[1]] {
			t.Fatalf("duplicate uuid %s", x[1])
		}
		seen[x[1]] = true
	}
}

// RL-FR-06: identical profile + seed => identical fixture; edge classes are reported.
func TestDeterministic(t *testing.T) {
	p := profile(t)
	a, err := Generate(p, 10482, 0)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := Generate(p, 10482, 0)
	if a.Digest != b.Digest || a.SQL != b.SQL {
		t.Fatal("fixture not deterministic")
	}
	c, _ := Generate(p, 1, 0)
	if c.Digest == a.Digest {
		t.Fatal("seed has no effect")
	}
	if a.Rows["orders"] != 120 || a.EdgeClasses["legacy-null-status"] == 0 {
		t.Fatalf("rows %v edge %v", a.Rows, a.EdgeClasses)
	}
	if !strings.HasPrefix(a.SQL, `INSERT INTO "orders" ("qty", "sku", "status") VALUES`) {
		t.Fatalf("sql: %.80s", a.SQL)
	}
}

func TestEnsureEdgeClass(t *testing.T) {
	p := profile(t)
	p.Tables[0].Rows = 1
	c := p.Tables[0].Columns["status"]
	c.NullRatio = 0.0000001
	p.Tables[0].Columns["status"] = c
	g, _ := Generate(p, 3, 0)
	if g.EdgeClasses["legacy-null-status"] != 0 {
		t.Skip("sampled an edge row")
	}
	if m := EnsureEdgeClasses(p, g); len(m) != 1 || !strings.Contains(g.SQL, "SET \"status\" = NULL") {
		t.Fatalf("missing=%v", m)
	}
}

func TestRejectsHostileProfile(t *testing.T) {
	for _, doc := range []string{
		"apiVersion: rolloutlab.io/v1\nkind: FixtureProfile\nid: x\ntables: [{name: \"orders; drop table x\", rows: 1, columns: {}}]\n",
		"apiVersion: rolloutlab.io/v1\nkind: FixtureProfile\nid: x\ntables: [{name: orders, rows: 1, columns: {\"a b\": {gen: int}}}]\n",
		"apiVersion: rolloutlab.io/v1\nkind: FixtureProfile\nid: x\ntables: [{name: orders, rows: 1, columns: {a: {gen: pick}}}]\n",
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Fatalf("accepted: %s", doc)
		}
	}
	if QuoteLiteral("it's") != "'it''s'" || QuoteIdent(`a"b`) != `"a""b"` {
		t.Fatal("quoting")
	}
}

// RL-FR-06: forcing missing edge classes is deterministic (byte-identical SQL for the same profile
// and seed, independent of map iteration order) and honours the effective (overridden) row count.
func TestEnsureEdgeClassesDeterministic(t *testing.T) {
	mk := func() *Profile {
		p := &Profile{ID: "p", Tables: []Table{{Name: "t", Rows: 0, Columns: map[string]Column{}}}}
		for _, c := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
			p.Tables[0].Columns[c] = Column{Gen: "const", Value: "v", EdgeClass: "edge-" + c}
		}
		return p
	}
	var first string
	for i := 0; i < 20; i++ {
		p := mk()
		g, err := Generate(p, 1, 3)
		if err != nil {
			t.Fatal(err)
		}
		missing := EnsureEdgeClasses(p, g)
		if len(missing) != 8 {
			t.Fatalf("rowsOverride ignored: missing=%v", missing)
		}
		if i == 0 {
			first = g.SQL
		} else if g.SQL != first {
			t.Fatal("edge-class SQL depends on map iteration order")
		}
	}
	if !strings.Contains(first, `SET "a" = NULL`) || strings.Index(first, `SET "a"`) > strings.Index(first, `SET "h"`) {
		t.Fatalf("columns not in sorted order:\n%s", first)
	}
}
