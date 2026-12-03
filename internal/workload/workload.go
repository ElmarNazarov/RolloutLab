// Package workload compiles an approved Workload into a deterministic per-step schedule and runs
// it against version-directed lab targets (RL-FR-18). Acknowledged writes are recorded in a ledger
// that the oracle later checks against the database.
package workload

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Phases a step's traffic can belong to (invariants may restrict themselves to phases).
const (
	PhaseBaseline   = "baseline"
	PhaseTransition = "transition"
	PhaseMixed      = "mixed"
	PhaseFinal      = "final"
	PhaseRecovery   = "recovery"
)

// Target is one reachable replica.
type Target struct {
	Service string `json:"service"`
	Version string `json:"version"`
	Replica string `json:"replica"`
	BaseURL string `json:"baseUrl"`
}

// Request is a fully materialised action (deterministic for seed+step).
type Request struct {
	Seq       int            `json:"seq"`
	Step      int            `json:"step"`
	Phase     string         `json:"phase"`
	Actor     string         `json:"actor"`
	Action    string         `json:"action"`
	Kind      string         `json:"kind"`
	Version   string         `json:"version,omitempty"` // requested version ("" = any)
	Method    string         `json:"method,omitempty"`
	Path      string         `json:"path,omitempty"`
	Body      map[string]any `json:"body,omitempty"`
	LedgerRef string         `json:"ledgerRef,omitempty"`
	decl      *releases.WorkloadAction
	targetSvc string
}

// Outcome classifications.
const (
	OK          = "ok"
	Intentional = "intentional-reject"
	ServerError = "server-error"
	Unexpected  = "unexpected-status"
	Transport   = "transport-error"
	Mismatch    = "read-mismatch"
	LostAck     = "lost-ack"
	Skipped     = "skipped"
	Unsupported = "unsupported"
)

type Outcome struct {
	Request
	Replica   string `json:"replica,omitempty"`
	Served    string `json:"servedVersion,omitempty"`
	Status    int    `json:"status"`
	Class     string `json:"class"`
	LatencyMs int64  `json:"latencyMs"`
	Detail    string `json:"detail,omitempty"`
	AckID     string `json:"ackId,omitempty"`
}

// Ack is an acknowledged write.
type Ack struct {
	ID      string         `json:"id"`
	Table   string         `json:"table,omitempty"`
	Key     string         `json:"key,omitempty"`
	Fields  map[string]any `json:"fields"`
	Version string         `json:"version"`
	Step    int            `json:"step"`
	Phase   string         `json:"phase"`
	Action  string         `json:"action"`
	At      time.Time      `json:"at"`
}

// Ledger is the append-only acknowledged-write ledger.
type Ledger struct {
	mu   sync.Mutex
	Acks []Ack `json:"acks"`
}

func (l *Ledger) Add(a Ack) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.Acks = append(l.Acks, a)
}

func (l *Ledger) Snapshot() []Ack {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Ack(nil), l.Acks...)
}

func (l *Ledger) Get(id string) (Ack, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, a := range l.Acks {
		if a.ID == id {
			return a, true
		}
	}
	return Ack{}, false
}

// rng: splitmix64 seeded from (seed, parts).
type rng struct{ s uint64 }

func newRng(seed int64, parts ...any) *rng {
	h := domain.SHA256([]byte(fmt.Sprint(seed, parts)))
	v, _ := strconv.ParseUint(h[len(h)-16:], 16, 64)
	return &rng{s: v}
}

func (r *rng) next() uint64 {
	r.s += 0x9e3779b97f4a7c15
	z := r.s
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (r *rng) intn(n int) int {
	if n <= 0 {
		return 0
	}
	return int(r.next() % uint64(n))
}

// Generate materialises a template value: "$pick:a|b", "$int:min|max", "$ledger.<field>", literal.
func generate(v string, r *rng, ledger []Ack) (any, string, bool) {
	switch {
	case strings.HasPrefix(v, "$pick:"):
		opts := strings.Split(strings.TrimPrefix(v, "$pick:"), "|")
		return opts[r.intn(len(opts))], "", true
	case strings.HasPrefix(v, "$int:"):
		lo, hi, _ := strings.Cut(strings.TrimPrefix(v, "$int:"), "|")
		a, _ := strconv.Atoi(lo)
		b, _ := strconv.Atoi(hi)
		if b < a {
			b = a
		}
		return a + r.intn(b-a+1), "", true
	case strings.HasPrefix(v, "$ledger."):
		if len(ledger) == 0 {
			return nil, "", false
		}
		a := ledger[r.intn(len(ledger))]
		field := strings.TrimPrefix(v, "$ledger.")
		if field == "id" {
			return a.ID, a.ID, true
		}
		return a.Fields[field], a.ID, true
	}
	return v, "", true
}

// Plan materialises the requests of one step. versions are the versions currently serving the
// actor target; perVersion actors get traffic for each version (RL-FR-12: version-directed).
func Plan(w *releases.Workload, seed int64, step int, phase string, versions map[string][]string, ledger []Ack, count int) []Request {
	if count <= 0 {
		count = w.Schedule.PerStep
	}
	var out []Request
	seq := 0
	for ai, actor := range w.Actors {
		vs := []string{""}
		if actor.PerVersion {
			vs = append([]string(nil), versions[actor.Target]...)
			sort.Strings(vs)
		}
		total := 0
		for _, a := range actor.Actions {
			total += max(a.Weight, 1)
		}
		for _, ver := range vs {
			r := newRng(seed, step, phase, ai, ver)
			n := count
			if actor.PerVersion && w.Schedule.MinActionsPerVersion > n {
				n = w.Schedule.MinActionsPerVersion
			}
			for i := 0; i < n; i++ {
				pick := r.intn(total)
				var act *releases.WorkloadAction
				for k := range actor.Actions {
					pick -= max(actor.Actions[k].Weight, 1)
					if pick < 0 {
						act = &actor.Actions[k]
						break
					}
				}
				req := Request{Seq: seq, Step: step, Phase: phase, Actor: actor.ID, Action: act.ID, Kind: act.Kind,
					Version: ver, Method: act.Method, decl: act, targetSvc: actor.Target}
				seq++
				ok := true
				path := act.Path
				for _, seg := range strings.Split(path, "/") {
					if strings.HasPrefix(seg, "$") {
						v, ref, good := generate(seg, r, ledger)
						if !good {
							ok = false
							break
						}
						req.LedgerRef = ref
						path = strings.Replace(path, seg, fmt.Sprint(v), 1)
					}
				}
				req.Path = path
				if len(act.Body) > 0 {
					req.Body = map[string]any{}
					keys := make([]string, 0, len(act.Body))
					for k := range act.Body {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						v, _, good := generate(act.Body[k], r, ledger)
						if !good {
							ok = false
						}
						req.Body[k] = v
					}
				}
				if !ok {
					req.Kind = "skip"
				}
				out = append(out, req)
			}
		}
	}
	return out
}

// Runner executes requests with bounded concurrency and rate.
type Runner struct {
	Client      *http.Client
	Concurrency int
	MaxRPS      float64
	Targets     func(service, version string) []Target
	Ledger      *Ledger
	mu          sync.Mutex
	rr          map[string]int
}

func NewRunner(w *releases.Workload, targets func(service, version string) []Target, ledger *Ledger) *Runner {
	c := w.Schedule.Concurrency
	if c <= 0 {
		c = 1
	}
	return &Runner{Client: &http.Client{Timeout: 10 * time.Second}, Concurrency: min(c, 32), MaxRPS: w.Schedule.MaxRPS,
		Targets: targets, Ledger: ledger, rr: map[string]int{}}
}

func (r *Runner) pickTarget(svc, ver string) (Target, bool) {
	ts := r.Targets(svc, ver)
	if len(ts) == 0 {
		return Target{}, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	k := svc + "@" + ver
	t := ts[r.rr[k]%len(ts)]
	r.rr[k]++
	return t, true
}

// Run executes the requests and returns outcomes ordered by Seq.
func (r *Runner) Run(ctx context.Context, reqs []Request) []Outcome {
	out := make([]Outcome, len(reqs))
	sem := make(chan struct{}, r.Concurrency)
	var tick <-chan time.Time
	if r.MaxRPS > 0 {
		t := time.NewTicker(time.Duration(float64(time.Second) / r.MaxRPS))
		defer t.Stop()
		tick = t.C
	}
	var wg sync.WaitGroup
	for i := range reqs {
		if tick != nil {
			select {
			case <-tick:
			case <-ctx.Done():
			}
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			out[i] = r.one(ctx, reqs[i])
		}(i)
	}
	wg.Wait()
	return out
}

func (r *Runner) one(ctx context.Context, q Request) Outcome {
	o := Outcome{Request: q}
	switch q.Kind {
	case "skip":
		o.Class, o.Detail = Skipped, "no acknowledged write to reference yet"
		return o
	case "http":
	default:
		o.Class, o.Detail = Unsupported, "action kind "+q.Kind+" is not executed by the HTTP runner"
		return o
	}
	t, ok := r.pickTarget(q.targetSvc, q.Version)
	if !ok {
		o.Class, o.Detail = Transport, "no ready replica for "+q.targetSvc+"@"+q.Version
		return o
	}
	o.Replica = t.Replica
	var body io.Reader
	if q.Body != nil {
		b, _ := json.Marshal(q.Body)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, q.Method, t.BaseURL+q.Path, body)
	if err != nil {
		o.Class, o.Detail = Transport, err.Error()
		return o
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	start := time.Now()
	resp, err := r.Client.Do(req)
	o.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		o.Class, o.Detail = Transport, err.Error()
		return o
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	o.Status = resp.StatusCode
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	_ = dec.Decode(&doc)
	if v, ok := doc["version"].(string); ok {
		o.Served = v
	} else {
		o.Served = t.Version
	}
	d := q.decl
	switch {
	case contains(d.ExpectStatus, o.Status):
		o.Class = OK
	case contains(d.IntentionalReject, o.Status):
		o.Class = Intentional
	case o.Status == 404 && q.LedgerRef != "":
		o.Class, o.Detail = LostAck, "acknowledged id "+q.LedgerRef+" not found"
	case o.Status >= 500:
		o.Class, o.Detail = ServerError, truncate(string(data), 300)
	default:
		o.Class, o.Detail = Unexpected, fmt.Sprintf("status %d not in %v", o.Status, d.ExpectStatus)
	}
	if o.Class == OK && d.Ack != nil {
		if id, ok := doc[d.Ack.IDField]; ok {
			o.AckID = fmt.Sprint(id)
			fields := map[string]any{}
			for _, f := range d.Ack.Fields {
				fields[f] = q.Body[f]
			}
			r.Ledger.Add(Ack{ID: o.AckID, Table: d.Ack.Table, Key: d.Ack.IDField, Fields: fields, Version: t.Version,
				Step: q.Step, Phase: q.Phase, Action: q.Action, At: domain.Now()})
		}
	}
	if o.Class == OK && len(d.Compare) > 0 && q.LedgerRef != "" {
		if a, ok := r.Ledger.Get(q.LedgerRef); ok {
			for _, f := range d.Compare {
				if fmt.Sprint(a.Fields[f]) != fmt.Sprint(doc[f]) {
					o.Class = Mismatch
					o.Detail = fmt.Sprintf("field %s: acked %v, read %v", f, a.Fields[f], doc[f])
					break
				}
			}
		}
	}
	return o
}

func contains(xs []int, v int) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
