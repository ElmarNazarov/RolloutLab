// Package oracle evaluates approved invariants against lab observations (RL-FR-20, RL-FR-21). Predicates are
// typed; SQL is generated from validated identifiers and runs read-only. Anything that cannot be
// evaluated is INCONCLUSIVE, never PASS.
package oracle

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/rolloutlab/rolloutlab/internal/fixtures"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/workload"
)

type Status string

const (
	Pass          Status = "PASS"
	Fail          Status = "FAIL"
	Inconclusive  Status = "INCONCLUSIVE"
	NotApplicable Status = "NOT_APPLICABLE"
)

// Querier is the read-only database view.
type Querier interface {
	QueryReadOnly(ctx context.Context, sql string, args ...any) ([][]any, error)
}

// Observations collected for one checkpoint.
type Observations struct {
	Phase         string
	Step          int
	Outcomes      []workload.Outcome
	Ledger        []workload.Ack
	ReadyReplicas map[string]int // service -> ready replicas (minimum over the window)
	DB            Querier
	// ExcludedAcks are acks declared as accepted loss (restore trials only), keyed by
	// workload.Ack.Ref (ledger entry), never by database id: a restore can rewind a sequence so a
	// new acknowledged write reuses a lost id, and that new write must still be checked (RL-FR-23).
	ExcludedAcks map[string]bool
	// Pending is the broker's observed depth (ready plus unacknowledged events) per channel after the
	// window settled; nil means the lab has no broker observation. A negative depth marks a channel
	// whose depth could not be read (RL-FR-16).
	Pending map[string]int
	// Partitions are the per-partition pending events per channel for partitioned brokers (Kafka);
	// nil otherwise (RL-FR-16).
	Partitions map[string][]int
}

type Result struct {
	Invariant string         `json:"invariant"`
	Kind      string         `json:"kind"`
	Phase     string         `json:"phase"`
	Step      int            `json:"step"`
	Status    Status         `json:"status"`
	Detail    string         `json:"detail"`
	Evidence  []string       `json:"evidence,omitempty"`
	Observed  map[string]any `json:"observed,omitempty"`
	// Sparse marks an INCONCLUSIVE window caused only by too few samples in that window.
	Sparse bool `json:"sparse,omitempty"`
}

func q(s string) string { return fixtures.QuoteIdent(s) }

func str(m map[string]any, k string) string { s, _ := m[k].(string); return s }

func num(m map[string]any, k string) float64 {
	switch v := m[k].(type) {
	case float64:
		return v
	case int:
		return float64(v)
	case int64:
		return float64(v)
	}
	return 0
}

func strs(m map[string]any, k string) []string {
	var out []string
	if xs, ok := m[k].([]any); ok {
		for _, x := range xs {
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}

// Evaluate one invariant at one checkpoint.
func Evaluate(ctx context.Context, inv releases.Invariant, o Observations) Result {
	r := Result{Invariant: inv.ID, Phase: o.Phase, Step: o.Step}
	if inv.Precondition != nil && len(inv.Precondition.Phases) > 0 && !slices.Contains(inv.Precondition.Phases, o.Phase) {
		r.Status, r.Detail = NotApplicable, "phase "+o.Phase+" outside precondition"
		return r
	}
	for kind, args := range inv.Expect {
		r.Kind = kind
		switch kind {
		case "ackedPresent":
			ackedPresent(ctx, &r, args, o)
		case "errorRate":
			errorRate(&r, inv, args, o)
		case "readAfterWrite":
			readAfterWrite(&r, o)
		case "p95LatencyMs":
			latency(&r, inv, args, o)
		case "queueLag":
			queueLag(&r, args, o)
		case "readyReplicas":
			ready(&r, args, o)
		case "notNull":
			sqlCount(ctx, &r, o, fmt.Sprintf("SELECT count(*) FROM %s WHERE %s IS NULL", q(str(args, "table")), q(str(args, "column"))),
				"rows with NULL "+str(args, "table")+"."+str(args, "column"))
		case "unique":
			cols := strs(args, "columns")
			qc := make([]string, len(cols))
			for i, c := range cols {
				qc[i] = q(c)
			}
			sqlCount(ctx, &r, o, fmt.Sprintf("SELECT count(*) FROM (SELECT 1 FROM %s GROUP BY %s HAVING count(*) > 1) d", q(str(args, "table")), strings.Join(qc, ", ")),
				"duplicate groups on "+str(args, "table")+"("+strings.Join(cols, ",")+")")
		case "noDuplicateEffects":
			sqlCount(ctx, &r, o, fmt.Sprintf("SELECT count(*) FROM (SELECT 1 FROM %s GROUP BY %s HAVING count(*) > 1) d", q(str(args, "table")), q(str(args, "key"))),
				"duplicate effects on "+str(args, "table")+"."+str(args, "key"))
		case "noOrphans":
			sqlCount(ctx, &r, o, fmt.Sprintf("SELECT count(*) FROM %s c WHERE c.%s IS NOT NULL AND NOT EXISTS (SELECT 1 FROM %s p WHERE p.%s = c.%s)",
				q(str(args, "table")), q(str(args, "column")), q(str(args, "refTable")), q(str(args, "refColumn")), q(str(args, "column"))), "orphan rows")
		case "sqlScalar":
			sqlScalar(ctx, &r, args, o)
		default:
			r.Status, r.Detail = Inconclusive, "observation "+kind+" is not supported by this runtime"
		}
	}
	return r
}

func ackedPresent(ctx context.Context, r *Result, args map[string]any, o Observations) {
	if o.DB == nil {
		r.Status, r.Detail = Inconclusive, "no database observation"
		return
	}
	table, key := str(args, "table"), str(args, "key")
	var ids []string
	seen := map[string]bool{}
	// channelOf maps an id acknowledged as a routed event to its channel: its effect is written
	// asynchronously by a consumer, so while the channel still holds events it may be pending, not lost.
	channelOf := map[string]string{}
	for _, a := range o.Ledger {
		// Only acks recorded for this table (legacy acks without a table are assumed to be).
		if a.Table != "" && a.Table != table {
			continue
		}
		if o.ExcludedAcks[a.Ref()] || seen[a.ID] {
			continue
		}
		seen[a.ID] = true
		ids = append(ids, a.ID)
		if a.Channel != "" {
			channelOf[a.ID] = a.Channel
		}
	}
	if len(ids) == 0 {
		r.Status, r.Detail = Inconclusive, "no acknowledged writes to check"
		r.Sparse = true
		return
	}
	rows, err := ackedRows(ctx, o.DB, table, key, ids)
	if err != nil {
		r.Status, r.Detail = Inconclusive, "query failed: "+err.Error()
		return
	}
	present := map[string]bool{}
	for _, row := range rows {
		present[fmt.Sprint(row[0])] = true
	}
	var missing, pending []string
	for _, id := range ids {
		if !present[id] {
			if ch := channelOf[id]; ch != "" && o.Pending != nil && o.Pending[ch] != 0 {
				pending = append(pending, id)
				continue
			}
			missing = append(missing, id)
		}
	}
	r.Observed = map[string]any{"acked": len(ids), "missing": len(missing), "pending": len(pending), "excluded": len(o.ExcludedAcks)}
	if len(missing) > 0 {
		sort.Strings(missing)
		r.Status = Fail
		r.Detail = fmt.Sprintf("%d of %d acknowledged writes missing from %s", len(missing), len(ids), table)
		r.Evidence = append(r.Evidence, "missing ids: "+strings.Join(missing[:min(20, len(missing))], ","))
		return
	}
	if len(pending) > 0 {
		sort.Strings(pending)
		r.Status = Inconclusive
		r.Detail = fmt.Sprintf("%d acknowledged events not yet applied to %s while their channel still holds events", len(pending), table)
		r.Evidence = append(r.Evidence, "pending ids: "+strings.Join(pending[:min(20, len(pending))], ","))
		return
	}
	r.Status, r.Detail = Pass, fmt.Sprintf("%d acknowledged writes present", len(ids))
}

// Dialecter is implemented by queriers whose SQL dialect is not PostgreSQL (labdb.MySQLDB).
type Dialecter interface {
	Dialect() string
}

// mysqlAckBatch bounds the ids per MySQL query (the values are inline literals).
const mysqlAckBatch = 500

// ackedRows returns the acknowledged ids present in table. PostgreSQL binds the ids as one array
// parameter; MySQL gets them as hexadecimal literals compared byte-exactly, in bounded batches, so
// no id can change the query (RL-FR-20, RL-NFR-12).
func ackedRows(ctx context.Context, db Querier, table, key string, ids []string) ([][]any, error) {
	if d, ok := db.(Dialecter); !ok || d.Dialect() != "mysql" {
		return db.QueryReadOnly(ctx, fmt.Sprintf("SELECT %s::text FROM %s WHERE %s::text = ANY($1)", q(key), q(table), q(key)), ids)
	}
	var out [][]any
	for start := 0; start < len(ids); start += mysqlAckBatch {
		batch := ids[start:min(start+mysqlAckBatch, len(ids))]
		lits := make([]string, len(batch))
		for i, id := range batch {
			lits[i] = labdb.HexLiteral(id)
		}
		rows, err := db.QueryReadOnly(ctx, fmt.Sprintf("SELECT CAST(%s AS CHAR) FROM %s WHERE CAST(%s AS BINARY) IN (%s)", q(key), q(table), q(key), strings.Join(lits, ", ")))
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
	}
	return out, nil
}

func phaseOutcomes(o Observations) []workload.Outcome {
	var out []workload.Outcome
	for _, x := range o.Outcomes {
		if x.Class != workload.Skipped && x.Class != workload.Unsupported {
			out = append(out, x)
		}
	}
	return out
}

func errorRate(r *Result, inv releases.Invariant, args map[string]any, o Observations) {
	outs := phaseOutcomes(o)
	minActions := 1
	if inv.Precondition != nil && inv.Precondition.MinActions > 0 {
		minActions = inv.Precondition.MinActions
	}
	if len(outs) < minActions {
		r.Status, r.Detail = Inconclusive, fmt.Sprintf("only %d actions observed, precondition needs %d", len(outs), minActions)
		r.Sparse = true
		return
	}
	intentional := map[int]bool{}
	for _, s := range strs(args, "intentionalStatuses") {
		var v int
		fmt.Sscan(s, &v)
		intentional[v] = true
	}
	errs := 0
	var ev []string
	for _, x := range outs {
		bad := x.Class == workload.ServerError || x.Class == workload.Transport || x.Class == workload.Unexpected
		if bad && intentional[x.Status] {
			bad = false
		}
		if bad {
			errs++
			if len(ev) < 10 {
				ev = append(ev, fmt.Sprintf("seq %d %s %s %s@%s -> %d %s", x.Seq, x.Method, x.Path, x.Actor, x.Replica, x.Status, x.Detail))
			}
		}
	}
	rate := float64(errs) / float64(len(outs))
	r.Observed = map[string]any{"actions": len(outs), "errors": errs, "rate": rate}
	r.Evidence = ev
	if rate > num(args, "max")+1e-12 {
		r.Status, r.Detail = Fail, fmt.Sprintf("error rate %.3f > %.3f (%d/%d)", rate, num(args, "max"), errs, len(outs))
		return
	}
	r.Status, r.Detail = Pass, fmt.Sprintf("error rate %.3f over %d actions", rate, len(outs))
}

// readAfterWrite judges reads of acknowledged writes. Only reads compared against a write that
// was acknowledged before this window started (Outcome.AckStep < Outcome.Step) are evidence: a read
// of a write from the same window could pass on the replica's own fresh write and says nothing
// about what the versions under test wrote earlier. Violations fail whichever window wrote the
// ack (RL-FR-23; recovery windows additionally plan only pre-recovery writes, see planLedger).
func readAfterWrite(r *Result, o Observations) {
	reads, bad, same := 0, 0, 0
	var ev []string
	for _, x := range phaseOutcomes(o) {
		if x.LedgerRef == "" {
			continue
		}
		if x.Class == workload.Mismatch || x.Class == workload.LostAck {
			bad++
			if len(ev) < 10 {
				ev = append(ev, fmt.Sprintf("seq %d %s via %s: %s", x.Seq, x.Path, x.Replica, x.Detail))
			}
			continue
		}
		if x.AckStep < 0 || x.AckStep >= x.Step {
			same++
			continue
		}
		reads++
	}
	r.Observed = map[string]any{"reads": reads, "violations": bad, "sameWindow": same}
	r.Evidence = ev
	switch {
	case bad > 0:
		r.Status, r.Detail = Fail, fmt.Sprintf("%d of %d reads did not return the acknowledged write", bad, reads+bad+same)
	case reads == 0:
		r.Status, r.Detail = Inconclusive, "no reads of writes acknowledged before this window"
		r.Sparse = true
	default:
		r.Status, r.Detail = Pass, fmt.Sprintf("%d reads of earlier writes consistent", reads)
	}
}

// queueLag judges the events still pending per channel after the window settled (RL-FR-16).
func queueLag(r *Result, args map[string]any, o Observations) {
	if len(o.Pending) == 0 {
		r.Status, r.Detail = Inconclusive, "no broker observation (no event channel observed in the lab)"
		return
	}
	max := int(num(args, "max"))
	chs := make([]string, 0, len(o.Pending))
	for ch := range o.Pending {
		chs = append(chs, ch)
	}
	sort.Strings(chs)
	r.Observed = map[string]any{"pending": o.Pending}
	if len(o.Partitions) > 0 {
		r.Observed["partitions"] = o.Partitions
	}
	var over, unknown []string
	for _, ch := range chs {
		switch n := o.Pending[ch]; {
		case n < 0:
			unknown = append(unknown, ch)
		case n > max:
			s := fmt.Sprintf("%s=%d", ch, n)
			if pp := o.Partitions[ch]; len(pp) > 0 {
				var lag []string
				for p, v := range pp {
					if v > 0 {
						lag = append(lag, fmt.Sprintf("p%d=%d", p, v))
					}
				}
				s += " [" + strings.Join(lag, " ") + "]"
			}
			over = append(over, s)
		}
	}
	switch {
	case len(over) > 0:
		r.Status, r.Detail = Fail, fmt.Sprintf("pending events above %d: %s", max, strings.Join(over, ", "))
	case len(unknown) > 0:
		r.Status, r.Detail = Inconclusive, "queue depth not observable for "+strings.Join(unknown, ", ")
	default:
		r.Status, r.Detail = Pass, fmt.Sprintf("%d channels at most %d pending events", len(chs), max)
	}
}

func latency(r *Result, inv releases.Invariant, args map[string]any, o Observations) {
	var ls []float64
	for _, x := range phaseOutcomes(o) {
		if x.Class == workload.OK || x.Class == workload.Intentional {
			ls = append(ls, float64(x.LatencyMs))
		}
	}
	if len(ls) < 20 {
		r.Status, r.Detail = Inconclusive, fmt.Sprintf("%d samples is too few for a p95", len(ls))
		r.Sparse = true
		return
	}
	sort.Float64s(ls)
	p95 := ls[int(math.Ceil(0.95*float64(len(ls))))-1]
	r.Observed = map[string]any{"p95Ms": p95, "samples": len(ls)}
	if p95 > num(args, "max") {
		r.Status, r.Detail = Fail, fmt.Sprintf("p95 %.0fms > %.0fms", p95, num(args, "max"))
		return
	}
	r.Status, r.Detail = Pass, fmt.Sprintf("p95 %.0fms", p95)
}

func ready(r *Result, args map[string]any, o Observations) {
	if len(o.ReadyReplicas) == 0 {
		r.Status, r.Detail = Inconclusive, "no readiness observation"
		return
	}
	want := int(num(args, "min"))
	r.Observed = map[string]any{"ready": o.ReadyReplicas}
	for svc, n := range o.ReadyReplicas {
		if n < want {
			r.Status, r.Detail = Fail, fmt.Sprintf("%s had %d ready replicas (< %d)", svc, n, want)
			return
		}
	}
	r.Status, r.Detail = Pass, "readiness held"
}

func sqlCount(ctx context.Context, r *Result, o Observations, query, what string) {
	if o.DB == nil {
		r.Status, r.Detail = Inconclusive, "no database observation"
		return
	}
	rows, err := o.DB.QueryReadOnly(ctx, query)
	if err != nil || len(rows) != 1 {
		r.Status, r.Detail = Inconclusive, fmt.Sprintf("predicate not evaluable: %v", err)
		return
	}
	n, ok := toInt(rows[0][0])
	if !ok {
		// A count that is not a number is no evidence of zero violations.
		r.Status, r.Detail = Inconclusive, fmt.Sprintf("predicate not evaluable: count %v is not a number", rows[0][0])
		return
	}
	r.Observed = map[string]any{"count": n}
	r.Evidence = []string{query}
	if n > 0 {
		r.Status, r.Detail = Fail, fmt.Sprintf("%d %s", n, what)
		return
	}
	r.Status, r.Detail = Pass, "0 "+what
}

func sqlScalar(ctx context.Context, r *Result, args map[string]any, o Observations) {
	if o.DB == nil {
		r.Status, r.Detail = Inconclusive, "no database observation"
		return
	}
	rows, err := o.DB.QueryReadOnly(ctx, str(args, "query"))
	if err != nil || len(rows) != 1 || len(rows[0]) != 1 {
		r.Status, r.Detail = Inconclusive, fmt.Sprintf("scalar not evaluable: %v", err)
		return
	}
	got, want := fmt.Sprint(rows[0][0]), fmt.Sprint(args["equals"])
	r.Observed = map[string]any{"value": got}
	if got != want {
		r.Status, r.Detail = Fail, fmt.Sprintf("got %s, want %s", got, want)
		return
	}
	r.Status, r.Detail = Pass, "scalar matched"
}

// toInt reads a count in the driver's type: integers, float64, or decimal text (string or []byte,
// as text-protocol clients return it). ok is false for anything else, including NULL.
func toInt(v any) (int64, bool) {
	switch x := v.(type) {
	case int64:
		return x, true
	case int32:
		return int64(x), true
	case int:
		return int64(x), true
	case float64:
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	case []byte:
		n, err := strconv.ParseInt(strings.TrimSpace(string(x)), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// Aggregate folds checkpoint results: any FAIL fails; otherwise any INCONCLUSIVE is inconclusive;
// all NOT_APPLICABLE is inconclusive (the invariant never ran).
func Aggregate(rs []Result) Status {
	ran, inc := false, false
	for _, r := range rs {
		switch r.Status {
		case Fail:
			return Fail
		case Inconclusive:
			inc = true
		case Pass:
			ran = true
		}
	}
	if inc || !ran {
		return Inconclusive
	}
	return Pass
}

// AggregateWindows folds one invariant's results over all windows of a run: any FAIL fails; a
// window that could not be evaluated (not merely sparse) makes the run INCONCLUSIVE; otherwise the
// invariant must have passed in at least one window.
func AggregateWindows(rs []Result) Status {
	passed, inc := false, false
	for _, r := range rs {
		switch r.Status {
		case Fail:
			return Fail
		case Inconclusive:
			if !r.Sparse {
				inc = true
			}
		case Pass:
			passed = true
		}
	}
	if inc || !passed {
		return Inconclusive
	}
	return Pass
}
