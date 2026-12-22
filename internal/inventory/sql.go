package inventory

import (
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Schema is a column-level view of the database used for static analysis.
type Schema struct {
	Tables map[string]*Table `json:"tables"`
}

type Table struct {
	Name    string             `json:"name"`
	Columns map[string]*Column `json:"columns"`
}

type Column struct {
	Name     string `json:"name"`
	NotNull  bool   `json:"notNull"`
	Default  bool   `json:"default"`
	Identity bool   `json:"identity"`
}

func NewSchema() *Schema { return &Schema{Tables: map[string]*Table{}} }

func (s *Schema) Clone() *Schema {
	n := NewSchema()
	for tn, t := range s.Tables {
		nt := &Table{Name: tn, Columns: map[string]*Column{}}
		for cn, c := range t.Columns {
			cc := *c
			nt.Columns[cn] = &cc
		}
		n.Tables[tn] = nt
	}
	return n
}

// Features returns the abstract feature set of the schema (col:t.c, notnull:t.c, default:t.c).
func (s *Schema) Features() []string {
	var f []string
	for tn, t := range s.Tables {
		f = append(f, "table:"+tn)
		for cn, c := range t.Columns {
			f = append(f, "col:"+tn+"."+cn)
			if c.NotNull && !c.Default && !c.Identity {
				f = append(f, "notnull:"+tn+"."+cn)
			}
		}
	}
	sort.Strings(f)
	return f
}

// DDLEffect is the structural effect of one migration.
type DDLEffect struct {
	Adds          []string `json:"adds"`
	Removes       []string `json:"removes"`
	Transactional bool     `json:"transactional"`
	Unparsed      []string `json:"unparsed,omitempty"`
	DataChanges   []string `json:"dataChanges,omitempty"`
	Statements    int      `json:"statements"`
}

// SplitSQL splits on semicolons outside quotes, dollar-quotes and comments.
func SplitSQL(src string) []string {
	var out []string
	var b strings.Builder
	inS, inD, inLine, inBlock := false, false, false, false
	dollar := ""
	for i := 0; i < len(src); i++ {
		c := src[i]
		next := byte(0)
		if i+1 < len(src) {
			next = src[i+1]
		}
		switch {
		case inLine:
			if c == '\n' {
				inLine = false
				b.WriteByte(c)
			}
			continue
		case inBlock:
			if c == '*' && next == '/' {
				inBlock = false
				i++
			}
			continue
		case dollar != "":
			if strings.HasPrefix(src[i:], dollar) {
				b.WriteString(dollar)
				i += len(dollar) - 1
				dollar = ""
				continue
			}
		case inS:
			if c == '\'' {
				inS = false
			}
		case inD:
			if c == '"' {
				inD = false
			}
		default:
			if c == '-' && next == '-' {
				inLine = true
				continue
			}
			if c == '/' && next == '*' {
				inBlock = true
				i++
				continue
			}
			if c == '\'' {
				inS = true
			} else if c == '"' {
				inD = true
			} else if c == '$' {
				if m := regexp.MustCompile(`^\$[A-Za-z0-9_]*\$`).FindString(src[i:]); m != "" {
					dollar = m
					b.WriteString(m)
					i += len(m) - 1
					continue
				}
			} else if c == ';' {
				if s := strings.TrimSpace(b.String()); s != "" {
					out = append(out, s)
				}
				b.Reset()
				continue
			}
		}
		b.WriteByte(c)
	}
	if s := strings.TrimSpace(b.String()); s != "" {
		out = append(out, s)
	}
	return out
}

var (
	ws            = regexp.MustCompile(`\s+`)
	ident         = `"?([a-z_][a-z0-9_]*)"?`
	reCreateTable = regexp.MustCompile(`^create table (?:if not exists )?(?:[a-z_][a-z0-9_]*\.)?` + ident + ` \((.*)\)$`)
	reAddCol      = regexp.MustCompile(`^alter table (?:only )?(?:if exists )?` + ident + ` add (?:column )?(?:if not exists )?` + ident + ` (.*)$`)
	reDropCol     = regexp.MustCompile(`^alter table (?:only )?(?:if exists )?` + ident + ` drop (?:column )?(?:if exists )?` + ident + `(?: cascade| restrict)?$`)
	reRenameCol   = regexp.MustCompile(`^alter table (?:only )?(?:if exists )?` + ident + ` rename (?:column )?` + ident + ` to ` + ident + `$`)
	reRenameTbl   = regexp.MustCompile(`^alter table (?:if exists )?` + ident + ` rename to ` + ident + `$`)
	reSetNotNull  = regexp.MustCompile(`^alter table (?:only )?` + ident + ` alter (?:column )?` + ident + ` set not null$`)
	reDropNotNull = regexp.MustCompile(`^alter table (?:only )?` + ident + ` alter (?:column )?` + ident + ` drop not null$`)
	reSetDefault  = regexp.MustCompile(`^alter table (?:only )?` + ident + ` alter (?:column )?` + ident + ` set default .+$`)
	reDropDefault = regexp.MustCompile(`^alter table (?:only )?` + ident + ` alter (?:column )?` + ident + ` drop default$`)
	reDropTable   = regexp.MustCompile(`^drop table (?:if exists )?` + ident + `(?: cascade| restrict)?$`)
	reIndex       = regexp.MustCompile(`^create (?:unique )?index (concurrently )?`)
	reDML         = regexp.MustCompile(`^(update|insert into|delete from) ` + ident)
)

// rePublic strips the default-schema qualifier ("public.orders" is "orders"). Any other schema
// stays qualified, does not match the DDL patterns and is reported as unparsed (UNKNOWN).
var rePublic = regexp.MustCompile(`(^| )"?public"?\.`)

func normalize(stmt string) string {
	return rePublic.ReplaceAllString(strings.TrimSpace(ws.ReplaceAllString(strings.ToLower(stmt), " ")), "$1")
}

// splitTopLevel splits a column list on commas outside parentheses.
func splitTopLevel(s string) []string {
	var out []string
	depth, start := 0, 0
	for i, c := range s {
		switch c {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				out = append(out, strings.TrimSpace(s[start:i]))
				start = i + 1
			}
		}
	}
	return append(out, strings.TrimSpace(s[start:]))
}

func colFromDef(def string) (*Column, bool) {
	f := strings.Fields(def)
	if len(f) < 2 {
		return nil, false
	}
	switch f[0] {
	case "primary", "unique", "constraint", "foreign", "check", "exclude":
		return nil, false
	}
	name := strings.Trim(f[0], `"`)
	rest := " " + strings.Join(f[1:], " ") + " "
	c := &Column{Name: name}
	c.NotNull = strings.Contains(rest, " not null ") || strings.Contains(rest, " primary key ")
	c.Default = strings.Contains(rest, " default ")
	// MySQL AUTO_INCREMENT is generated by the database like a serial or identity column.
	c.Identity = strings.Contains(rest, "serial") || strings.Contains(rest, " generated ") || strings.Contains(rest, " identity ") ||
		strings.Contains(rest, " auto_increment ")
	return c, true
}

// ApplyDDL applies migration SQL to the schema and reports structural effects. Statements that
// cannot be interpreted are reported in Unparsed (never silently accepted).
func ApplyDDL(s *Schema, src string) DDLEffect {
	eff := DDLEffect{Transactional: true}
	before := map[string]bool{}
	for _, f := range s.Features() {
		before[f] = true
	}
	for _, raw := range SplitSQL(src) {
		eff.Statements++
		st := normalize(raw)
		switch {
		case st == "begin" || st == "commit" || strings.HasPrefix(st, "set "):
		case reCreateTable.MatchString(st):
			m := reCreateTable.FindStringSubmatch(st)
			t := &Table{Name: m[1], Columns: map[string]*Column{}}
			for _, def := range splitTopLevel(m[2]) {
				if c, ok := colFromDef(def); ok {
					t.Columns[c.Name] = c
				}
			}
			s.Tables[m[1]] = t
		case reAddCol.MatchString(st):
			m := reAddCol.FindStringSubmatch(st)
			t := s.Tables[m[1]]
			if t == nil {
				eff.Unparsed = append(eff.Unparsed, "ADD COLUMN on unknown table "+m[1])
				continue
			}
			c, _ := colFromDef(m[2] + " " + m[3])
			if c == nil {
				c = &Column{Name: m[2]}
			}
			t.Columns[m[2]] = c
		case reDropCol.MatchString(st):
			m := reDropCol.FindStringSubmatch(st)
			if t := s.Tables[m[1]]; t != nil {
				delete(t.Columns, m[2])
			} else {
				eff.Unparsed = append(eff.Unparsed, "DROP COLUMN on unknown table "+m[1])
			}
		case reRenameCol.MatchString(st):
			m := reRenameCol.FindStringSubmatch(st)
			if t := s.Tables[m[1]]; t != nil && t.Columns[m[2]] != nil {
				c := t.Columns[m[2]]
				delete(t.Columns, m[2])
				c.Name = m[3]
				t.Columns[m[3]] = c
			} else {
				eff.Unparsed = append(eff.Unparsed, "RENAME COLUMN on unknown column "+m[1]+"."+m[2])
			}
		case reRenameTbl.MatchString(st):
			m := reRenameTbl.FindStringSubmatch(st)
			if t := s.Tables[m[1]]; t != nil {
				delete(s.Tables, m[1])
				t.Name = m[2]
				s.Tables[m[2]] = t
			}
		case reSetNotNull.MatchString(st), reDropNotNull.MatchString(st), reSetDefault.MatchString(st), reDropDefault.MatchString(st):
			var m []string
			for _, re := range []*regexp.Regexp{reSetNotNull, reDropNotNull, reSetDefault, reDropDefault} {
				if mm := re.FindStringSubmatch(st); mm != nil {
					m = mm
					t := s.Tables[m[1]]
					if t == nil || t.Columns[m[2]] == nil {
						eff.Unparsed = append(eff.Unparsed, "ALTER COLUMN on unknown column "+m[1]+"."+m[2])
						break
					}
					c := t.Columns[m[2]]
					switch re {
					case reSetNotNull:
						c.NotNull = true
					case reDropNotNull:
						c.NotNull = false
					case reSetDefault:
						c.Default = true
					case reDropDefault:
						c.Default = false
					}
					break
				}
			}
		case reDropTable.MatchString(st):
			m := reDropTable.FindStringSubmatch(st)
			delete(s.Tables, m[1])
		case reIndex.MatchString(st):
			if reIndex.FindStringSubmatch(st)[1] != "" {
				eff.Transactional = false // CREATE INDEX CONCURRENTLY cannot run in a transaction
			}
		case reDML.MatchString(st):
			eff.DataChanges = append(eff.DataChanges, firstN(raw, 120))
		default:
			eff.Unparsed = append(eff.Unparsed, firstN(raw, 160))
		}
	}
	after := map[string]bool{}
	for _, f := range s.Features() {
		after[f] = true
		if !before[f] {
			eff.Adds = append(eff.Adds, f)
		}
	}
	for f := range before {
		if !after[f] {
			eff.Removes = append(eff.Removes, f)
		}
	}
	sort.Strings(eff.Adds)
	sort.Strings(eff.Removes)
	return eff
}

var reDropIndex = regexp.MustCompile(`^drop index (?:concurrently )?(?:if exists )?[a-z0-9_."]+(?: cascade| restrict)?$`)

// DestructiveEffects lists what a migration script (typically a down/reverse script) destroys:
// dropped columns ("table.column"), dropped tables ("table name"), updating or deleting DML
// ("data: ...") and every statement that cannot be interpreted ("unparsed: ..."), which is treated
// as destructive because its effect is unknown (RL-FR-23: no lossless claim without evidence).
func DestructiveEffects(src string) []string {
	var out []string
	for _, raw := range SplitSQL(src) {
		st := normalize(raw)
		// A multi-action ALTER TABLE ("add column x int, drop column y") is judged action by action:
		// the single-action patterns end in greedy tails and would otherwise accept the whole list.
		if m := reAlterHead.FindString(st); m != "" {
			if acts := splitTopLevel(st[len(m):]); len(acts) > 1 {
				for _, a := range acts {
					out = append(out, destructiveStmt(m+a, raw)...)
				}
				continue
			}
		}
		out = append(out, destructiveStmt(st, raw)...)
	}
	sort.Strings(out)
	return out
}

var (
	reAlterHead = regexp.MustCompile(`^alter table (?:only )?(?:if exists )?` + ident + ` `)
	reUpsert    = regexp.MustCompile(` on conflict .*\bdo update\b`)
)

// destructiveStmt classifies one normalized single-action statement; raw is quoted in the output.
func destructiveStmt(st, raw string) []string {
	switch {
	case st == "" || st == "begin" || st == "commit" || strings.HasPrefix(st, "set "):
	case reCreateTable.MatchString(st), reAddCol.MatchString(st), reIndex.MatchString(st), reDropIndex.MatchString(st),
		reRenameCol.MatchString(st), reRenameTbl.MatchString(st),
		reSetNotNull.MatchString(st), reDropNotNull.MatchString(st), reSetDefault.MatchString(st), reDropDefault.MatchString(st):
	case reDropCol.MatchString(st):
		m := reDropCol.FindStringSubmatch(st)
		return []string{m[1] + "." + m[2]}
	case reDropTable.MatchString(st):
		return []string{"table " + reDropTable.FindStringSubmatch(st)[1]}
	case reDML.MatchString(st):
		// INSERT ... ON CONFLICT ... DO UPDATE overwrites existing rows: it is data loss too.
		if !strings.HasPrefix(st, "insert into ") || reUpsert.MatchString(st) {
			return []string{"data: " + firstN(strings.TrimSpace(raw), 120)}
		}
	default:
		return []string{"unparsed: " + firstN(strings.TrimSpace(raw), 120)}
	}
	return nil
}

func firstN(s string, n int) string {
	s = strings.TrimSpace(ws.ReplaceAllString(s, " "))
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// Usage is the static data access of one service version.
type Usage struct {
	Reads    map[string][]string `json:"reads"`    // table -> columns
	Writes   map[string][]string `json:"writes"`   // table -> columns (INSERT/UPDATE)
	Inserts  map[string][]string `json:"inserts"`  // table -> INSERT column lists
	Evidence []string            `json:"evidence"` // path@commit:line
	Dynamic  []string            `json:"dynamic,omitempty"`
}

var (
	reStrLit  = regexp.MustCompile("(?s)\"\"\"(.*?)\"\"\"|'''(.*?)'''|\"((?:[^\"\\\\\\n]|\\\\.)*)\"|'((?:[^'\\\\\\n]|\\\\.)*)'|`([^`]*)`")
	reSQLHead = regexp.MustCompile(`(?i)^\s*(select|insert\s+into|update|delete\s+from|with)\b`)
	reSelect  = regexp.MustCompile(`^select (.+?) from ` + ident + `(?: (?:as )?[a-z_][a-z0-9_]*)?(?: (where|order|group|limit|for|returning) (.*))?$`)
	reInsert  = regexp.MustCompile(`^insert into ` + ident + ` ?\(([^)]*)\)(.*)$`)
	reUpdate  = regexp.MustCompile(`^update ` + ident + ` set (.+?)(?: where (.*))?$`)
	reDelete  = regexp.MustCompile(`^delete from ` + ident + `(?: where (.*))?$`)
	reWordTok = regexp.MustCompile(`[a-z_][a-z0-9_]*`)
	reDynamic = regexp.MustCompile(`(?i)(from|into|update|join|table)\s*(\{|%s|%\(|\$\{|"\s*\+|'\s*\+)`)
)

func identCols(expr string, t *Table) []string {
	set := map[string]bool{}
	if t == nil {
		return nil
	}
	for _, w := range reWordTok.FindAllString(expr, -1) {
		if t.Columns[w] != nil {
			set[w] = true
		}
	}
	var out []string
	for c := range set {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func addTo(m map[string][]string, t string, cols ...string) {
	seen := map[string]bool{}
	for _, c := range m[t] {
		seen[c] = true
	}
	for _, c := range cols {
		if !seen[c] {
			m[t] = append(m[t], c)
			seen[c] = true
		}
	}
	sort.Strings(m[t])
}

var reConstSelect = regexp.MustCompile(`^select\s+[0-9]+(\s*,\s*[0-9]+)*\s*;?$`)

// ScanSource finds SQL string literals in source files and derives column-level usage.
// Identifier placeholders (f-strings, %s table names, concatenation) are reported as dynamic.
func ScanSource(files map[string][]byte, commit string, s *Schema) Usage {
	u := Usage{Reads: map[string][]string{}, Writes: map[string][]string{}, Inserts: map[string][]string{}}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if !isSourceFile(p) {
			continue
		}
		// Scan the bytes in place: no copy of the (possibly tens of MiB) file, matches are found one
		// at a time and line numbers are counted incrementally, so the scan is linear in the file size.
		src := files[p]
		pos, line, counted := 0, 1, 0 // counted: offset up to which newlines are already in line
		for pos < len(src) {
			rel := reStrLit.FindSubmatchIndex(src[pos:])
			if rel == nil {
				break
			}
			loc := make([]int, len(rel))
			for i, v := range rel {
				if v >= 0 {
					v += pos
				}
				loc[i] = v
			}
			pos = loc[1]
			var lit string
			for g := 2; g < len(loc); g += 2 {
				if loc[g] >= 0 {
					lit = string(src[loc[g]:loc[g+1]])
					break
				}
			}
			if !reSQLHead.MatchString(lit) {
				continue
			}
			line += bytes.Count(src[counted:loc[0]], []byte{'\n'})
			counted = loc[0]
			ref := fmt.Sprintf("%s@%s:%d", p, short(commit), line)
			if reDynamic.MatchString(lit) || reDynamic.Match(src[loc[0]:min(len(src), loc[1]+3)]) {
				u.Dynamic = append(u.Dynamic, ref)
				continue
			}
			st := normalize(lit)
			matched := true
			switch {
			case reInsert.MatchString(st):
				m := reInsert.FindStringSubmatch(st)
				t := s.Tables[m[1]]
				var cols []string
				for _, c := range strings.Split(m[2], ",") {
					cols = append(cols, strings.Trim(strings.TrimSpace(c), `"`))
				}
				addTo(u.Writes, m[1], cols...)
				addTo(u.Inserts, m[1], cols...)
				if strings.Contains(m[3], "returning") {
					addTo(u.Reads, m[1], identCols(m[3][strings.Index(m[3], "returning"):], t)...)
				}
			case reUpdate.MatchString(st):
				m := reUpdate.FindStringSubmatch(st)
				t := s.Tables[m[1]]
				for _, a := range splitTopLevel(m[2]) {
					if k := strings.Index(a, "="); k > 0 {
						addTo(u.Writes, m[1], strings.Trim(strings.TrimSpace(a[:k]), `"`))
						addTo(u.Reads, m[1], identCols(a[k+1:], t)...)
					}
				}
				addTo(u.Reads, m[1], identCols(m[3], t)...)
			case reDelete.MatchString(st):
				m := reDelete.FindStringSubmatch(st)
				addTo(u.Reads, m[1], identCols(m[2], s.Tables[m[1]])...)
				addTo(u.Writes, m[1])
			case reConstSelect.MatchString(st):
				// e.g. "SELECT 1" health probes touch no schema object.
			case reSelect.MatchString(st):
				m := reSelect.FindStringSubmatch(st)
				t := s.Tables[m[2]]
				if t == nil {
					u.Dynamic = append(u.Dynamic, ref+" (unknown table "+m[2]+")")
					continue
				}
				if strings.TrimSpace(m[1]) == "*" {
					addTo(u.Reads, m[2], keys(t)...)
				} else {
					for _, c := range splitTopLevel(m[1]) {
						addTo(u.Reads, m[2], identCols(c, t)...)
					}
				}
				addTo(u.Reads, m[2], identCols(m[4], t)...)
			default:
				matched = false
				u.Dynamic = append(u.Dynamic, ref+" (unsupported SQL shape)")
			}
			if matched {
				u.Evidence = append(u.Evidence, ref)
			}
		}
	}
	return u
}

func keys(t *Table) []string {
	var out []string
	for c := range t.Columns {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

func short(c string) string {
	if len(c) > 12 {
		return c[:12]
	}
	return c
}

func isSourceFile(p string) bool {
	for _, ext := range []string{".py", ".go", ".ts", ".js", ".java", ".kt", ".rb", ".cs", ".sql", ".php", ".rs"} {
		if strings.HasSuffix(p, ext) {
			return true
		}
	}
	return false
}
