// Package fixtures generates deterministic synthetic data from a FixtureProfile (RL-FR-06).
// The same profile and seed always produce byte-identical SQL; no production data is involved.
// Every generated identifier comes from the schema-validated profile and is quoted.
package fixtures

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/schemas"
)

type Column struct {
	Gen       string   `json:"gen"`
	Values    []string `json:"values,omitempty"`
	Min       int64    `json:"min,omitempty"`
	Max       int64    `json:"max,omitempty"`
	Prefix    string   `json:"prefix,omitempty"`
	Value     string   `json:"value,omitempty"`
	NullRatio float64  `json:"nullRatio,omitempty"`
	EdgeClass string   `json:"edgeClass,omitempty"`
}

type Table struct {
	Name    string            `json:"name"`
	Rows    int               `json:"rows"`
	Columns map[string]Column `json:"columns"`
}

type Profile struct {
	APIVersion  string  `json:"apiVersion"`
	Kind        string  `json:"kind"`
	ID          string  `json:"id"`
	Description string  `json:"description,omitempty"`
	Tables      []Table `json:"tables"`
}

// Parse decodes and validates a profile document.
func Parse(data []byte) (*Profile, error) {
	var p Profile
	if err := releases.Decode(data, schemas.Fixture, &p); err != nil {
		return nil, err
	}
	for _, t := range p.Tables {
		for name, c := range t.Columns {
			switch c.Gen {
			case "pick":
				if len(c.Values) == 0 {
					return nil, domain.E(domain.CodeInvalidInput, "%s.%s: pick needs values", t.Name, name)
				}
			case "int":
				if c.Max < c.Min {
					return nil, domain.E(domain.CodeInvalidInput, "%s.%s: max < min", t.Name, name)
				}
			}
		}
	}
	return &p, nil
}

// rng is splitmix64: tiny, portable and stable across platforms and releases.
type rng struct{ s uint64 }

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *rng) float() float64 { return float64(r.next()>>11) / float64(1<<53) }

func (r *rng) intn(n int64) int64 {
	if n <= 0 {
		return 0
	}
	return int64(r.next() % uint64(n))
}

// Seeded derives a stream for a named purpose so adding a table never shifts another table's data.
func seeded(seed int64, parts ...string) *rng {
	h := domain.SHA256([]byte(fmt.Sprintf("%d|%s", seed, strings.Join(parts, "|"))))
	v, _ := strconv.ParseUint(h[len(h)-16:], 16, 64)
	return &rng{s: v}
}

// QuoteIdent quotes a PostgreSQL identifier.
func QuoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// QuoteLiteral quotes a PostgreSQL string literal (standard_conforming_strings=on).
func QuoteLiteral(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// Generated is the deterministic fixture: SQL plus a manifest of edge classes for coverage.
type Generated struct {
	ProfileID   string         `json:"profileId"`
	Seed        int64          `json:"seed"`
	SQL         string         `json:"-"`
	Digest      string         `json:"digest"`
	Rows        map[string]int `json:"rows"`
	EdgeClasses map[string]int `json:"edgeClasses"`
}

// MaxRows caps a generated fixture.
const MaxRows = 200_000

// Generate renders INSERT statements in batches of 500 rows.
func Generate(p *Profile, seed int64, rowsOverride int) (*Generated, error) {
	g := &Generated{ProfileID: p.ID, Seed: seed, Rows: map[string]int{}, EdgeClasses: map[string]int{}}
	var b strings.Builder
	total := 0
	for _, t := range p.Tables {
		rows := t.Rows
		if rowsOverride > 0 {
			rows = rowsOverride
		}
		total += rows
		if total > MaxRows {
			return nil, domain.E(domain.CodeResourceLimit, "fixture exceeds %d rows", MaxRows)
		}
		cols := make([]string, 0, len(t.Columns))
		for c := range t.Columns {
			cols = append(cols, c)
		}
		sort.Strings(cols)
		qcols := make([]string, len(cols))
		for i, c := range cols {
			qcols[i] = QuoteIdent(c)
		}
		streams := map[string]*rng{}
		for _, c := range cols {
			streams[c] = seeded(seed, p.ID, t.Name, c)
		}
		for start := 0; start < rows; start += 500 {
			end := min(rows, start+500)
			fmt.Fprintf(&b, "INSERT INTO %s (%s) VALUES\n", QuoteIdent(t.Name), strings.Join(qcols, ", "))
			for i := start; i < end; i++ {
				vals := make([]string, len(cols))
				for j, c := range cols {
					col := t.Columns[c]
					r := streams[c]
					if col.NullRatio > 0 && r.float() < col.NullRatio {
						vals[j] = "NULL"
						if col.EdgeClass != "" {
							g.EdgeClasses[col.EdgeClass]++
						}
						continue
					}
					vals[j] = value(col, r, i)
				}
				sep := ","
				if i == end-1 {
					sep = ";"
				}
				fmt.Fprintf(&b, "  (%s)%s\n", strings.Join(vals, ", "), sep)
			}
		}
		g.Rows[t.Name] = rows
	}
	g.SQL = b.String()
	g.Digest = domain.SHA256([]byte(g.SQL))
	return g, nil
}

func value(c Column, r *rng, row int) string {
	switch c.Gen {
	case "pick":
		return QuoteLiteral(c.Values[r.intn(int64(len(c.Values)))])
	case "int":
		return strconv.FormatInt(c.Min+r.intn(c.Max-c.Min+1), 10)
	case "bool":
		if r.next()&1 == 1 {
			return "true"
		}
		return "false"
	case "const":
		return QuoteLiteral(c.Value)
	case "uuid":
		// Version-4 layout from the column stream: deterministic per seed, distinct in practice
		// (122 random bits), for UUID primary keys without a database default.
		hi, lo := r.next(), r.next()
		hi = hi&^0xf000 | 0x4000
		lo = lo&^(0xc<<60) | 0x8<<60
		return QuoteLiteral(fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", hi>>32, (hi>>16)&0xffff, hi&0xffff, lo>>48, lo&0xffffffffffff))
	default: // text
		return QuoteLiteral(fmt.Sprintf("%s%d-%04x", c.Prefix, row, r.next()&0xffff))
	}
}

// EnsureEdgeClasses guarantees each declared edge class appears at least once (coverage, RL-FR-06)
// by forcing the first row of the table to NULL for that column when sampling produced none.
func EnsureEdgeClasses(p *Profile, g *Generated) []string {
	var missing []string
	for _, t := range p.Tables {
		cols := make([]string, 0, len(t.Columns))
		for c := range t.Columns {
			cols = append(cols, c)
		}
		sort.Strings(cols) // deterministic SQL and digest (RL-FR-06)
		for _, c := range cols {
			col := t.Columns[c]
			// g.Rows holds the effective row count (rowsOverride included).
			if col.EdgeClass != "" && g.EdgeClasses[col.EdgeClass] == 0 && g.Rows[t.Name] > 0 {
				missing = append(missing, col.EdgeClass)
				g.SQL += fmt.Sprintf("UPDATE %s SET %s = NULL WHERE ctid = (SELECT ctid FROM %s LIMIT 1);\n",
					QuoteIdent(t.Name), QuoteIdent(c), QuoteIdent(t.Name))
				g.EdgeClasses[col.EdgeClass] = 1
			}
		}
	}
	sort.Strings(missing)
	g.Digest = domain.SHA256([]byte(g.SQL))
	return missing
}
