package inventory

import (
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Static views of Flyway and Alembic migrations (RL-FR-04, RL-FR-13). The lab runs both tools with
// fixed argv; these parsers give the planner the same structural effects the sql kind gets, and
// report anything they cannot interpret as unparsed (UNKNOWN), never as harmless.

// FlywayVersion returns the dotted version of a Flyway versioned migration file name
// (V2_1__add_status.sql is "2.1"). Repeatable (R__), undo (U) and callback scripts are not
// versioned migrations and return false (releases.ParseFlywayFile classifies them).
func FlywayVersion(file string) (string, bool) {
	f, ok := releases.ParseFlywayFile(file)
	if !ok || f.Kind != releases.FlywayVersioned {
		return "", false
	}
	return f.Version, true
}

// AlembicScript is the static view of one Alembic revision script.
type AlembicScript struct {
	Revision string
	// DownRevision is the single down revision ("" for a base or a merge revision); DownRevisions
	// lists every down revision (two or more for a merge revision).
	DownRevision  string
	DownRevisions []string
	// BranchLabels and DependsOn are the literal branch labels and cross-branch dependencies.
	BranchLabels []string
	DependsOn    []string
	// UpSQL and DownSQL are the upgrade() and downgrade() operations rendered as PostgreSQL DDL
	// for ApplyDDL and DestructiveEffects; operations without such a rendering are listed in
	// UpUnparsed and DownUnparsed.
	UpSQL        string
	DownSQL      string
	UpUnparsed   []string
	DownUnparsed []string
	// Problems are module-level shapes the lab does not run (non-literal or malformed revision
	// identifiers, missing identifiers).
	Problems []string
	// DownOps counts the interpreted downgrade() operations.
	DownOps int
}

// StartRevisions are the revisions a step starts from: the down revisions, then the depends_on
// revisions, each once. The lab stamps its schema at them before upgrading.
func (a AlembicScript) StartRevisions() []string {
	var out []string
	seen := map[string]bool{}
	for _, r := range append(append([]string(nil), a.DownRevisions...), a.DependsOn...) {
		if !seen[r] {
			seen[r] = true
			out = append(out, r)
		}
	}
	return out
}

// Reversible reports whether downgrade() was fully interpreted and does something.
func (a AlembicScript) Reversible() bool { return a.DownOps > 0 && len(a.DownUnparsed) == 0 }

var (
	reAlembicAssign = regexp.MustCompile(`^([a-z_]+)\s*(?::\s*[A-Za-z_][A-Za-z0-9_.\[\], |]*)?=\s*(.+)$`)
	reAlembicIdent  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
	reSQLName       = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
)

// ParseAlembic interprets an Alembic revision script without executing it. Only literal
// module-level identifiers and op.* calls with literal arguments are understood.
func ParseAlembic(src string) AlembicScript {
	var a AlembicScript
	lines := strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n")
	bodies := map[string][]string{}
	seen := map[string]bool{}
	for i := 0; i < len(lines); i++ {
		ln := lines[i]
		if ln == "" || ln[0] == ' ' || ln[0] == '\t' || ln[0] == '#' {
			continue
		}
		if strings.HasPrefix(ln, "def upgrade(") || strings.HasPrefix(ln, "def downgrade(") {
			name := strings.TrimPrefix(ln[:strings.Index(ln, "(")], "def ")
			var body []string
			for i+1 < len(lines) {
				nx := lines[i+1]
				if strings.TrimSpace(nx) != "" && nx[0] != ' ' && nx[0] != '\t' && nx[0] != '#' {
					break
				}
				body = append(body, nx)
				i++
			}
			bodies[name] = body
			continue
		}
		m := reAlembicAssign.FindStringSubmatch(strings.TrimSpace(ln))
		if m == nil {
			continue
		}
		key, val := m[1], strings.TrimSpace(m[2])
		if i := strings.Index(val, " #"); i >= 0 {
			val = strings.TrimSpace(val[:i])
		}
		switch key {
		case "revision", "down_revision", "branch_labels", "depends_on":
			seen[key] = true
		default:
			continue
		}
		if val == "None" {
			if key == "revision" {
				a.Problems = append(a.Problems, "revision is None")
			}
			continue
		}
		if key == "revision" {
			lit, isStr := pyString(val)
			switch {
			case !isStr:
				a.Problems = append(a.Problems, "revision is not a single string literal ("+firstN(val, 60)+")")
			case !reAlembicIdent.MatchString(lit):
				a.Problems = append(a.Problems, "revision has an unsupported identifier")
			default:
				a.Revision = lit
			}
			continue
		}
		ids, ok := pyStrings(val)
		if !ok {
			a.Problems = append(a.Problems, key+" is not a string literal or a tuple or list of string literals ("+firstN(val, 60)+")")
			continue
		}
		bad := false
		for _, id := range ids {
			bad = bad || !reAlembicIdent.MatchString(id)
		}
		if bad {
			a.Problems = append(a.Problems, key+" has an unsupported identifier")
			continue
		}
		switch key {
		case "down_revision":
			a.DownRevisions = ids
		case "branch_labels":
			a.BranchLabels = ids
		default:
			a.DependsOn = ids
		}
	}
	if len(a.DownRevisions) == 1 {
		a.DownRevision = a.DownRevisions[0]
	}
	// A revision that names itself, or a branch label that is also a revision identifier, makes
	// the graph ambiguous for Alembic; the lab never runs it.
	for _, r := range a.StartRevisions() {
		if r == a.Revision {
			a.Problems = append(a.Problems, "revision "+r+" depends on itself")
		}
	}
	for _, l := range a.BranchLabels {
		if l == a.Revision || slices.Contains(a.StartRevisions(), l) {
			a.Problems = append(a.Problems, "branch label "+l+" is also a revision identifier")
		}
	}
	if !seen["revision"] || a.Revision == "" {
		a.Problems = append(a.Problems, "no literal revision identifier")
	}
	if !seen["down_revision"] {
		a.Problems = append(a.Problems, "no down_revision")
	}
	up, ok := bodies["upgrade"]
	if !ok {
		a.Problems = append(a.Problems, "no upgrade() function")
	}
	var upOps int
	a.UpSQL, a.UpUnparsed, upOps = alembicBody(up)
	if ok && upOps == 0 && len(a.UpUnparsed) == 0 {
		a.UpUnparsed = append(a.UpUnparsed, "alembic: upgrade() has no operations")
	}
	if down, ok := bodies["downgrade"]; ok {
		a.DownSQL, a.DownUnparsed, a.DownOps = alembicBody(down)
	}
	return a
}

// alembicBody renders the statements of a function body.
func alembicBody(body []string) (string, []string, int) {
	var sqls, unparsed []string
	ops := 0
	for _, st := range logicalStatements(body) {
		if st == "pass" {
			continue
		}
		if _, ok := pyString(st); ok {
			continue // docstring
		}
		sql, err := alembicOp(st)
		if err != "" {
			unparsed = append(unparsed, "alembic: "+err+": "+firstN(st, 160))
			continue
		}
		ops++
		sqls = append(sqls, sql)
	}
	if len(sqls) == 0 {
		return "", unparsed, ops
	}
	return strings.Join(sqls, ";\n") + ";", unparsed, ops
}

// logicalStatements joins physical lines into statements (open brackets and triple-quoted strings
// continue a statement) and drops comments.
func logicalStatements(body []string) []string {
	var out []string
	var cur strings.Builder
	depth := 0
	quote := ""
	for _, ln := range body {
		if quote == "" && depth == 0 {
			ln = strings.TrimSpace(ln)
		}
		for i := 0; i < len(ln); i++ {
			c := ln[i]
			if quote != "" {
				cur.WriteByte(c)
				if c == '\\' && i+1 < len(ln) {
					i++
					cur.WriteByte(ln[i])
					continue
				}
				if strings.HasPrefix(ln[i:], quote) {
					cur.WriteString(quote[1:])
					i += len(quote) - 1
					quote = ""
				}
				continue
			}
			switch {
			case c == '#':
				i = len(ln)
				continue
			case strings.HasPrefix(ln[i:], `"""`) || strings.HasPrefix(ln[i:], "'''"):
				quote = ln[i : i+3]
				cur.WriteString(quote)
				i += 2
				continue
			case c == '"' || c == '\'':
				quote = string(c)
			case c == '(' || c == '[' || c == '{':
				depth++
			case c == ')' || c == ']' || c == '}':
				depth--
			}
			cur.WriteByte(c)
		}
		if len(quote) == 1 {
			quote = "" // a single-quoted string never continues on the next line
		}
		if quote != "" || depth > 0 {
			cur.WriteByte('\n')
			continue
		}
		if s := strings.TrimSpace(cur.String()); s != "" {
			out = append(out, s)
		}
		cur.Reset()
		depth = 0
	}
	if s := strings.TrimSpace(cur.String()); s != "" {
		out = append(out, s)
	}
	return out
}

// pyNode is a parsed Python literal expression (the subset op.* calls use).
type pyNode struct {
	kind string // str, name, num, call, list
	val  string // string value, name, number or callee
	args []pyNode
	kw   map[string]pyNode
}

type pyParser struct {
	s   string
	pos int
	err string
}

func (p *pyParser) ws() {
	for p.pos < len(p.s) && (p.s[p.pos] == ' ' || p.s[p.pos] == '\t' || p.s[p.pos] == '\n') {
		p.pos++
	}
}

func (p *pyParser) fail(msg string) pyNode {
	if p.err == "" {
		p.err = msg
	}
	p.pos = len(p.s)
	return pyNode{}
}

func isIdentByte(d byte) bool {
	return d == '_' || (d >= '0' && d <= '9') || (d|0x20 >= 'a' && d|0x20 <= 'z')
}

func (p *pyParser) atString() bool {
	if p.pos >= len(p.s) {
		return false
	}
	c := p.s[p.pos]
	if c == '"' || c == '\'' {
		return true
	}
	return (c == 'r' || c == 'R') && p.pos+1 < len(p.s) && (p.s[p.pos+1] == '"' || p.s[p.pos+1] == '\'')
}

func (p *pyParser) expr(depth int) pyNode {
	if depth > 16 {
		return p.fail("expression nested too deeply")
	}
	p.ws()
	if p.pos >= len(p.s) {
		return p.fail("unexpected end")
	}
	c := p.s[p.pos]
	switch {
	case p.atString():
		var parts []string
		for {
			p.ws()
			if !p.atString() {
				break
			}
			end, v, ok := scanPyString(p.s[p.pos:])
			if !ok {
				return p.fail("unterminated string")
			}
			parts = append(parts, v)
			p.pos += end
		}
		return pyNode{kind: "str", val: strings.Join(parts, "")}
	case c == '[' || c == '(':
		closer := byte(']')
		if c == '(' {
			closer = ')'
		}
		p.pos++
		n := pyNode{kind: "list"}
		for {
			p.ws()
			if p.pos < len(p.s) && p.s[p.pos] == closer {
				p.pos++
				return n
			}
			n.args = append(n.args, p.expr(depth+1))
			p.ws()
			if p.pos < len(p.s) && p.s[p.pos] == ',' {
				p.pos++
				continue
			}
			if p.pos < len(p.s) && p.s[p.pos] == closer {
				p.pos++
				return n
			}
			return p.fail("malformed list")
		}
	case c == '-' || (c >= '0' && c <= '9'):
		st := p.pos
		p.pos++
		for p.pos < len(p.s) && ((p.s[p.pos] >= '0' && p.s[p.pos] <= '9') || p.s[p.pos] == '.') {
			p.pos++
		}
		return pyNode{kind: "num", val: p.s[st:p.pos]}
	case c == '_' || (c|0x20 >= 'a' && c|0x20 <= 'z'):
		st := p.pos
		for p.pos < len(p.s) && (isIdentByte(p.s[p.pos]) || p.s[p.pos] == '.') {
			p.pos++
		}
		name := p.s[st:p.pos]
		p.ws()
		if p.pos < len(p.s) && p.s[p.pos] == '(' {
			p.pos++
			return p.call(name, depth)
		}
		return pyNode{kind: "name", val: name}
	}
	return p.fail("unsupported expression")
}

func (p *pyParser) call(name string, depth int) pyNode {
	n := pyNode{kind: "call", val: name, kw: map[string]pyNode{}}
	for {
		p.ws()
		if p.pos < len(p.s) && p.s[p.pos] == ')' {
			p.pos++
			return n
		}
		if p.pos < len(p.s) && p.s[p.pos] == '*' {
			return p.fail("star arguments")
		}
		save := p.pos
		key := ""
		for p.pos < len(p.s) && isIdentByte(p.s[p.pos]) {
			p.pos++
		}
		k := p.pos
		p.ws()
		if k > save && p.pos < len(p.s) && p.s[p.pos] == '=' && (p.pos+1 >= len(p.s) || p.s[p.pos+1] != '=') {
			key = p.s[save:k]
			p.pos++
		} else {
			p.pos = save
		}
		v := p.expr(depth + 1)
		if key != "" {
			n.kw[key] = v
		} else {
			if len(n.kw) > 0 {
				return p.fail("positional argument after keyword")
			}
			n.args = append(n.args, v)
		}
		p.ws()
		if p.pos < len(p.s) && p.s[p.pos] == ',' {
			p.pos++
			continue
		}
		if p.pos < len(p.s) && p.s[p.pos] == ')' {
			p.pos++
			return n
		}
		return p.fail("malformed call")
	}
}

// scanPyString scans one (optionally raw) Python string literal at the start of s.
func scanPyString(s string) (int, string, bool) {
	i, raw := 0, false
	if s[0] == 'r' || s[0] == 'R' {
		raw, i = true, 1
	}
	q := s[i : i+1]
	if strings.HasPrefix(s[i:], q+q+q) {
		q = q + q + q
	}
	i += len(q)
	var b strings.Builder
	for i < len(s) {
		if strings.HasPrefix(s[i:], q) {
			return i + len(q), b.String(), true
		}
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			switch {
			case raw:
				b.WriteByte(c)
				b.WriteByte(s[i+1])
			case s[i+1] == 'n':
				b.WriteByte('\n')
			case s[i+1] == 't':
				b.WriteByte('\t')
			default:
				b.WriteByte(s[i+1])
			}
			i += 2
			continue
		}
		if len(q) == 1 && c == '\n' {
			return 0, "", false
		}
		b.WriteByte(c)
		i++
	}
	return 0, "", false
}

// pyString returns the value of s when s is exactly one (possibly concatenated) string literal.
func pyString(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	p := &pyParser{s: s}
	n := p.expr(0)
	p.ws()
	if p.err != "" || p.pos != len(s) || n.kind != "str" {
		return "", false
	}
	return n.val, true
}

// pyStrings reads a string literal or a tuple or list of string literals, without duplicates.
func pyStrings(s string) ([]string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil, false
	}
	p := &pyParser{s: s}
	n := p.expr(0)
	p.ws()
	if p.err != "" || p.pos != len(s) {
		return nil, false
	}
	if n.kind == "str" {
		return []string{n.val}, true
	}
	if n.kind != "list" {
		return nil, false
	}
	var out []string
	for _, e := range n.args {
		if e.kind != "str" {
			return nil, false
		}
		if !slices.Contains(out, e.val) {
			out = append(out, e.val)
		}
	}
	return out, true
}

func parseCall(st string) (pyNode, string) {
	p := &pyParser{s: st}
	n := p.expr(0)
	p.ws()
	switch {
	case p.err != "":
		return n, p.err
	case p.pos != len(st):
		return n, "trailing text"
	case n.kind != "call":
		return n, "not an op call"
	}
	return n, ""
}

func (n pyNode) str() (string, bool) { return n.val, n.kind == "str" }

func (n pyNode) truth() (bool, bool) {
	if n.kind != "name" {
		return false, false
	}
	switch n.val {
	case "True":
		return true, true
	case "False":
		return false, true
	}
	return false, false
}

func (n pyNode) isNone() bool { return n.kind == "name" && n.val == "None" }

func sqlName(n pyNode) (string, string) {
	s, ok := n.str()
	if !ok {
		return "", "non-literal name"
	}
	if !reSQLName.MatchString(s) {
		return "", "unsupported identifier " + firstN(s, 40)
	}
	return s, ""
}

// alembicTypes maps SQLAlchemy type names to a DDL type. The static model records presence,
// nullability, defaults and identity, so unknown types render as text.
var alembicTypes = map[string]string{
	"integer": "integer", "smallinteger": "smallint", "biginteger": "bigint", "string": "varchar", "text": "text",
	"unicode": "varchar", "unicodetext": "text", "boolean": "boolean", "datetime": "timestamp", "date": "date",
	"time": "time", "numeric": "numeric", "float": "double precision", "json": "json", "jsonb": "jsonb",
	"uuid": "uuid", "largebinary": "bytea", "enum": "text", "interval": "interval",
}

func colType(n pyNode) string {
	name := n.val
	if i := strings.LastIndex(name, "."); i >= 0 {
		name = name[i+1:]
	}
	if t, ok := alembicTypes[strings.ToLower(name)]; ok {
		return t
	}
	return "text"
}

func isCall(n pyNode, name string) bool {
	return n.kind == "call" && strings.HasSuffix("."+n.val, "."+name)
}

// columnDDL renders sa.Column(name, type, ..., nullable=, primary_key=, server_default=).
func columnDDL(n pyNode) (string, string) {
	if !isCall(n, "Column") {
		return "", "not a Column"
	}
	if len(n.args) < 2 {
		return "", "Column without name and type"
	}
	name, e := sqlName(n.args[0])
	if e != "" {
		return "", e
	}
	def := name + " " + colType(n.args[1])
	pk, _ := n.kw["primary_key"].truth()
	nullable := !pk
	if v, ok := n.kw["nullable"]; ok {
		b, ok := v.truth()
		if !ok {
			return "", "non-literal nullable"
		}
		nullable = b
	}
	if v, ok := n.kw["server_default"]; ok && !v.isNone() {
		def += " DEFAULT x"
	}
	if pk {
		def += " PRIMARY KEY"
	}
	if !nullable && !pk {
		def += " NOT NULL"
	}
	if v, ok := n.kw["autoincrement"]; ok {
		if b, _ := v.truth(); b {
			def += " GENERATED BY DEFAULT AS IDENTITY"
		}
	}
	return def, ""
}

// alembicOp renders one op.* call as DDL, or explains why it cannot.
func alembicOp(st string) (string, string) {
	n, e := parseCall(st)
	if e != "" {
		return "", e
	}
	if v, ok := n.kw["schema"]; ok && !v.isNone() {
		return "", "schema-qualified operation"
	}
	arg := func(i int, key string) (pyNode, bool) {
		if i < len(n.args) {
			return n.args[i], true
		}
		v, ok := n.kw[key]
		return v, ok
	}
	names := func(spec ...string) ([]string, string) {
		out := make([]string, 0, len(spec))
		for i, k := range spec {
			v, ok := arg(i, k)
			if !ok {
				return nil, "missing argument " + k
			}
			s, e := sqlName(v)
			if e != "" {
				return nil, e
			}
			out = append(out, s)
		}
		return out, ""
	}
	switch n.val {
	case "op.add_column":
		t, e := names("table_name")
		if e != "" {
			return "", e
		}
		c, ok := arg(1, "column")
		if !ok {
			return "", "missing column"
		}
		def, e := columnDDL(c)
		if e != "" {
			return "", e
		}
		return "ALTER TABLE " + t[0] + " ADD COLUMN " + def, ""
	case "op.drop_column":
		x, e := names("table_name", "column_name")
		if e != "" {
			return "", e
		}
		return "ALTER TABLE " + x[0] + " DROP COLUMN " + x[1], ""
	case "op.create_table":
		t, e := names("table_name")
		if e != "" {
			return "", e
		}
		var cols []string
		for _, c := range n.args[1:] {
			if c.kind == "call" && !isCall(c, "Column") {
				continue // table constraints
			}
			def, e := columnDDL(c)
			if e != "" {
				return "", e
			}
			cols = append(cols, def)
		}
		if len(cols) == 0 {
			return "", "create_table without columns"
		}
		return "CREATE TABLE " + t[0] + " (" + strings.Join(cols, ", ") + ")", ""
	case "op.drop_table":
		t, e := names("table_name")
		if e != "" {
			return "", e
		}
		return "DROP TABLE " + t[0], ""
	case "op.rename_table":
		x, e := names("old_table_name", "new_table_name")
		if e != "" {
			return "", e
		}
		return "ALTER TABLE " + x[0] + " RENAME TO " + x[1], ""
	case "op.alter_column":
		x, e := names("table_name", "column_name")
		if e != "" {
			return "", e
		}
		head := "ALTER TABLE " + x[0] + " "
		keys := make([]string, 0, len(n.kw))
		for k := range n.kw {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			v := n.kw[k]
			switch {
			case strings.HasPrefix(k, "existing_"), k == "new_column_name":
			case k == "nullable":
				b, ok := v.truth()
				if !ok {
					return "", "non-literal nullable"
				}
				if b {
					out = append(out, head+"ALTER COLUMN "+x[1]+" DROP NOT NULL")
				} else {
					out = append(out, head+"ALTER COLUMN "+x[1]+" SET NOT NULL")
				}
			case k == "server_default":
				if v.isNone() {
					out = append(out, head+"ALTER COLUMN "+x[1]+" DROP DEFAULT")
				} else {
					out = append(out, head+"ALTER COLUMN "+x[1]+" SET DEFAULT x")
				}
			default:
				return "", "alter_column " + k + " is not interpreted"
			}
		}
		// The rename comes last: the other changes name the column by its old name.
		if v, ok := n.kw["new_column_name"]; ok {
			nn, e := sqlName(v)
			if e != "" {
				return "", e
			}
			out = append(out, head+"RENAME COLUMN "+x[1]+" TO "+nn)
		}
		if len(out) == 0 {
			return "", "alter_column without interpreted changes"
		}
		return strings.Join(out, ";\n"), ""
	case "op.create_index":
		x, e := names("index_name", "table_name")
		if e != "" {
			return "", e
		}
		cv, ok := arg(2, "columns")
		if !ok || cv.kind != "list" || len(cv.args) == 0 {
			return "", "non-literal index columns"
		}
		var cols []string
		for _, c := range cv.args {
			s, e := sqlName(c)
			if e != "" {
				return "", e
			}
			cols = append(cols, s)
		}
		kw := "INDEX "
		if b, _ := n.kw["unique"].truth(); b {
			kw = "UNIQUE INDEX "
		}
		if b, _ := n.kw["postgresql_concurrently"].truth(); b {
			kw += "CONCURRENTLY "
		}
		return "CREATE " + kw + x[0] + " ON " + x[1] + " (" + strings.Join(cols, ", ") + ")", ""
	case "op.drop_index":
		x, e := names("index_name")
		if e != "" {
			return "", e
		}
		return "DROP INDEX " + x[0], ""
	case "op.execute":
		v, ok := arg(0, "sqltext")
		if ok && isCall(v, "text") && len(v.args) == 1 && len(v.kw) == 0 {
			v = v.args[0]
		}
		s, isStr := v.str()
		if !ok || !isStr {
			return "", "execute with non-literal SQL"
		}
		return strings.TrimRight(strings.TrimSpace(s), ";"), ""
	}
	return "", n.val + " is not interpreted"
}
