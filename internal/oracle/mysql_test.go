package oracle

import (
	"context"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

// mysqlQuerier records queries and answers with the configured present ids.
type mysqlQuerier struct {
	queries []string
	present map[string]bool
	args    int
}

func (m *mysqlQuerier) Dialect() string { return "mysql" }

func (m *mysqlQuerier) QueryReadOnly(ctx context.Context, sql string, args ...any) ([][]any, error) {
	m.queries = append(m.queries, sql)
	m.args += len(args)
	var rows [][]any
	for id := range m.present {
		if strings.Contains(sql, "X'"+hexOf(id)+"'") {
			rows = append(rows, []any{id})
		}
	}
	return rows, nil
}

func hexOf(s string) string {
	const digits = "0123456789abcdef"
	b := make([]byte, 0, 2*len(s))
	for i := 0; i < len(s); i++ {
		b = append(b, digits[s[i]>>4], digits[s[i]&15])
	}
	return string(b)
}

// RL-FR-20, RL-T-17: acknowledged writes are checked on MySQL with inline hex literals (no
// arguments, no injection through ids) in bounded batches; a missing write still fails.
func TestAckedPresentMySQL(t *testing.T) {
	inv := releases.Invariant{ID: "acked", Expect: map[string]map[string]any{"ackedPresent": {"table": "orders", "key": "id"}}}
	var ledger []workload.Ack
	present := map[string]bool{}
	for i := 0; i < 1203; i++ {
		id := strings.Repeat("9", i%3+1) + "-" + string(rune('a'+i%26)) + "-" + itoa(i)
		ledger = append(ledger, workload.Ack{ID: id, Table: "orders"})
		present[id] = true
	}
	evil := "1') OR ('1'='1"
	ledger = append(ledger, workload.Ack{ID: evil, Table: "orders"})
	q := &mysqlQuerier{present: present}
	r := Evaluate(context.Background(), inv, Observations{Phase: "p", Ledger: ledger, DB: q})
	if r.Status != Fail || !strings.Contains(r.Detail, "1 of 1204") {
		t.Fatalf("missing write not detected: %+v", r)
	}
	if q.args != 0 || len(q.queries) != 3 {
		t.Fatalf("batches %d args %d", len(q.queries), q.args)
	}
	for _, s := range q.queries {
		if strings.Contains(s, "'1'='1") || strings.Contains(s, "::text") || strings.Contains(s, "ANY(") ||
			!strings.HasPrefix(s, "SELECT CAST(\"id\" AS CHAR) FROM \"orders\" WHERE CAST(\"id\" AS BINARY) IN (X'") {
			t.Fatalf("unsafe or non-MySQL query: %.200s", s)
		}
	}
	present[evil] = true
	if r := Evaluate(context.Background(), inv, Observations{Phase: "p", Ledger: ledger, DB: &mysqlQuerier{present: present}}); r.Status != Pass {
		t.Fatalf("all present: %+v", r)
	}
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b []byte
	for ; i > 0; i /= 10 {
		b = append([]byte{byte('0' + i%10)}, b...)
	}
	return string(b)
}
