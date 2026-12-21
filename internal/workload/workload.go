// Package workload compiles an approved Workload into a deterministic per-step schedule and runs
// it against version-directed lab targets (RL-FR-18). Acknowledged writes are recorded in a ledger
// that the oracle later checks against the database.
package workload

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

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
	// Channel and EventClass describe a publish action (RL-FR-16).
	Channel    string `json:"channel,omitempty"`
	EventClass string `json:"eventClass,omitempty"`
	// Duplicate delivers the event twice with the same message id (only on channels whose
	// contracts allow duplicates); Pending marks an event of a class whose producers are all retired.
	Duplicate bool `json:"duplicate,omitempty"`
	Pending   bool `json:"pending,omitempty"`
	// RPC and Caller describe a unary gRPC call (RL-FR-15): the method and the contract version
	// ("old" or "new") the simulated caller encodes and decodes with.
	RPC    string `json:"rpc,omitempty"`
	Caller string `json:"caller,omitempty"`
	// Reordered marks an event delivered out of production order (only on channels whose contracts
	// allow it); Corpus marks a replayed old-format payload from a contract's corpus (RL-FR-16).
	Reordered bool `json:"reordered,omitempty"`
	Corpus    bool `json:"corpus,omitempty"`
	// SkipReason explains a request planned but not executed (Kind "skip").
	SkipReason string `json:"skipReason,omitempty"`
	decl       *releases.WorkloadAction
	targetSvc  string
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
	// AckStep is the step of the ledger entry a read was compared against (-1: none found). The
	// oracle only counts reads of writes acknowledged before the read's window (RL-FR-23).
	AckStep int `json:"ackStep,omitempty"`
	// Done is when the request completed (orders outcomes around a mid-window fault, RL-FR-19).
	Done time.Time `json:"-"`
	// GRPCCode is the gRPC status code of a grpc action that reached a replica.
	GRPCCode *int `json:"grpcCode,omitempty"`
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
	// Seq is the request sequence number within its step; (Step, Seq) identifies the ledger entry.
	Seq int       `json:"seq"`
	At  time.Time `json:"at"`
	// Channel is set for an acknowledged (routed) event: its effect is applied asynchronously by a
	// consumer, so the oracle treats it as pending while the channel still holds events (RL-FR-16).
	Channel string `json:"channel,omitempty"`
}

// Ref identifies this ledger entry independently of the database id, which a restore can reuse
// after rewinding a sequence (RL-FR-23).
func (a Ack) Ref() string { return fmt.Sprintf("%d/%d/%s", a.Step, a.Seq, a.ID) }

// SortAcks orders acks deterministically by (Step, Seq, ID) so that schedules derived from the
// ledger do not depend on the order concurrent requests completed in (RL-FR-18).
func SortAcks(acks []Ack) {
	sort.SliceStable(acks, func(i, j int) bool {
		if acks[i].Step != acks[j].Step {
			return acks[i].Step < acks[j].Step
		}
		if acks[i].Seq != acks[j].Seq {
			return acks[i].Seq < acks[j].Seq
		}
		return acks[i].ID < acks[j].ID
	})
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

// Get returns the most recent ack for a database id (ids may be reused after a restore).
func (l *Ledger) Get(id string) (Ack, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.Acks) - 1; i >= 0; i-- {
		if l.Acks[i].ID == id {
			return l.Acks[i], true
		}
	}
	return Ack{}, false
}

// Drop removes the acks matching pred (declared loss after a restore) and returns them, so later
// schedules never reference a write that is known to be gone.
func (l *Ledger) Drop(pred func(Ack) bool) []Ack {
	l.mu.Lock()
	defer l.mu.Unlock()
	var kept, dropped []Ack
	for _, a := range l.Acks {
		if pred(a) {
			dropped = append(dropped, a)
		} else {
			kept = append(kept, a)
		}
	}
	l.Acks = kept
	return dropped
}

// LabHosts is the set of lab instance addresses (host:port) a lab client may dial. It is safe for
// concurrent use; the zero value allows nothing.
type LabHosts struct {
	mu sync.RWMutex
	m  map[string]bool
}

// Allow adds a lab instance, given as a base URL ("http://host:port") or as "host:port".
func (h *LabHosts) Allow(target string) {
	addr := labAddr(target)
	if addr == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.m == nil {
		h.m = map[string]bool{}
	}
	h.m[addr] = true
}

func (h *LabHosts) allowed(addr string) bool {
	if h == nil {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.m[strings.ToLower(addr)]
}

// labAddr normalises a base URL or host:port to the "host:port" form the transport dials.
func labAddr(target string) string {
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil || u.Host == "" {
			return ""
		}
		port := u.Port()
		if port == "" {
			port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
		}
		if port == "" {
			return ""
		}
		return strings.ToLower(net.JoinHostPort(u.Hostname(), port))
	}
	host, port, err := net.SplitHostPort(target)
	if err != nil || host == "" || port == "" {
		return ""
	}
	return strings.ToLower(net.JoinHostPort(host, port))
}

// NewLabClient returns an HTTP client for lab traffic (SD-05). It never follows redirects (a 3xx is
// the observed outcome), never uses an environment proxy (a proxy would answer instead of the
// service under test and lab request bodies would leave the lab), and dials only the lab instance
// addresses in hosts: any other address, including one reached through URL userinfo in a workload
// path, is refused before a connection is made. A nil hosts allows nothing.
func NewLabClient(timeout time.Duration, hosts *LabHosts) *http.Client {
	return &http.Client{Timeout: timeout, Transport: labTransport(timeout, hosts),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// NewLabGRPCClient is NewLabClient for unary gRPC calls: HTTP/2 without TLS (h2c) only, with the
// same lab-only dialing, no proxy and no redirects (RL-FR-15, SD-05).
func NewLabGRPCClient(timeout time.Duration, hosts *LabHosts) *http.Client {
	tr := labTransport(timeout, hosts)
	p := new(http.Protocols)
	p.SetUnencryptedHTTP2(true)
	tr.Protocols = p
	return &http.Client{Timeout: timeout, Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func labTransport(timeout time.Duration, hosts *LabHosts) *http.Transport {
	d := &net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second}
	return &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			if !hosts.allowed(addr) {
				return nil, fmt.Errorf("refusing to dial %s: not a lab instance (SD-05)", addr)
			}
			return d.DialContext(ctx, network, addr)
		},
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   timeout,
		ExpectContinueTimeout: time.Second,
	}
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
	ledger = append([]Ack(nil), ledger...)
	SortAcks(ledger)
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
				if act.Kind == "grpc" {
					req.RPC, req.Caller = act.RPC, act.Caller
					if req.Caller == "" {
						req.Caller = "old"
					}
				}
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
						if ref != "" {
							req.LedgerRef = ref
						}
						path = strings.Replace(path, seg, fmt.Sprint(v), 1)
					}
				}
				req.Path = path
				fields := act.Body
				if act.Kind == "publish" {
					// An event's payload is materialised like a request body (RL-FR-16).
					fields = act.Payload
					req.Channel, req.EventClass = act.Channel, act.EventClass
				}
				if len(fields) > 0 {
					req.Body = map[string]any{}
					keys := make([]string, 0, len(fields))
					for k := range fields {
						keys = append(keys, k)
					}
					sort.Strings(keys)
					for _, k := range keys {
						v, ref, good := generate(fields[k], r, ledger)
						if !good {
							ok = false
						}
						if ref != "" && act.Kind == "grpc" && req.LedgerRef == "" {
							// A gRPC call has no path: an acknowledged id it reads comes from the
							// body, so the read is compared against that ledger entry (RL-FR-15).
							req.LedgerRef = ref
						}
						req.Body[k] = v
					}
				}
				if !ok {
					req.Kind, req.SkipReason = "skip", "no acknowledged write to reference yet"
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
	// Publisher delivers publish actions to the lab broker; nil means the lab has no broker and
	// publish actions are UNSUPPORTED outcomes (RL-FR-16).
	Publisher Publisher
	// GRPC returns the codec for a target service's gRPC contracts; nil (or a nil codec) means the
	// release has no old and new grpc contract for it and grpc actions are UNSUPPORTED (RL-FR-15).
	GRPC       func(service string) GRPCCodec
	GRPCClient *http.Client
	// Codec encodes event payloads per channel and class; nil means JSON (RL-FR-16).
	Codec EventCodec
	hosts *LabHosts
	mu    sync.Mutex
	rr    map[string]int
}

// GRPCCodec encodes requests and decodes responses of unary RPCs with the contract a caller is
// built against ("old" or "new").
type GRPCCodec interface {
	EncodeRequest(caller, rpc string, body map[string]any) ([]byte, error)
	DecodeResponse(caller, rpc string, msg []byte) (map[string]any, error)
}

// Event is one message a publish action delivers to a lab channel.
type Event struct {
	ID    string // message id, identical for a duplicate delivery
	Class string // event class (schema version) the simulated producer writes
	Body  []byte // encoded payload
	// ContentType is ContentJSON or ContentAvro; Key is the record key ("" = ID); Seq is the
	// production order of the event within its window.
	ContentType string
	Key         string
	Seq         int
}

// Publisher delivers events to a lab channel. routed is false when the broker accepted the event
// but no queue received it.
type Publisher interface {
	Publish(ctx context.Context, channel string, ev Event) (routed bool, err error)
}

func NewRunner(w *releases.Workload, targets func(service, version string) []Target, ledger *Ledger) *Runner {
	c := w.Schedule.Concurrency
	if c <= 0 {
		c = 1
	}
	hosts := &LabHosts{}
	return &Runner{Client: NewLabClient(10*time.Second, hosts), GRPCClient: NewLabGRPCClient(10*time.Second, hosts),
		Concurrency: min(c, 32), MaxRPS: w.Schedule.MaxRPS, Targets: targets, Ledger: ledger, hosts: hosts, rr: map[string]int{}}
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
	if r.hosts != nil {
		// Only the picked replica's own address becomes dialable (SD-05).
		r.hosts.Allow(t.BaseURL)
	}
	return t, true
}

// Run executes the requests and returns outcomes ordered by Seq. Publish actions are delivered one
// at a time in slice order on a lane of their own, so the delivery order of events is the plan's
// (reproducible, and out-of-order delivery is exactly what the plan says, RL-FR-16, RL-FR-18).
func (r *Runner) Run(ctx context.Context, reqs []Request) []Outcome {
	return r.RunHooked(ctx, reqs, 0, nil)
}

// RunHooked is Run with a hook started once `after` requests have completed, while the remaining
// requests keep running (a fault inside the traffic window, RL-FR-19). The hook runs in its own
// goroutine; RunHooked returns when both the requests and the hook have finished.
func (r *Runner) RunHooked(ctx context.Context, reqs []Request, after int, hook func(context.Context)) []Outcome {
	out := make([]Outcome, len(reqs))
	var hookWG sync.WaitGroup
	var once sync.Once
	fire := func() {
		if hook == nil {
			return
		}
		once.Do(func() {
			hookWG.Add(1)
			go func() {
				defer hookWG.Done()
				hook(ctx)
			}()
		})
	}
	var doneMu sync.Mutex
	done := 0
	after = min(max(after, 0), len(reqs))
	if after == 0 {
		fire()
	}
	sem := make(chan struct{}, r.Concurrency)
	lane := make(chan int, len(reqs))
	laneDone := make(chan struct{})
	finish := func(i int) {
		out[i].Done = time.Now()
		doneMu.Lock()
		done++
		reached := done == after
		doneMu.Unlock()
		if reached {
			fire()
		}
	}
	go func() {
		defer close(laneDone)
		for i := range lane {
			out[i] = r.one(ctx, reqs[i])
			finish(i)
		}
	}()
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
		if reqs[i].Kind == "publish" {
			lane <- i
			continue
		}
		sem <- struct{}{}
		wg.Add(1)
		go func(i int) {
			defer func() { <-sem; wg.Done() }()
			out[i] = r.one(ctx, reqs[i])
			finish(i)
		}(i)
	}
	close(lane)
	wg.Wait()
	<-laneDone
	hookWG.Wait()
	return out
}

func (r *Runner) one(ctx context.Context, q Request) Outcome {
	o := Outcome{Request: q}
	switch q.Kind {
	case "skip":
		o.Class, o.Detail = Skipped, q.SkipReason
		if o.Detail == "" {
			o.Detail = "no acknowledged write to reference yet"
		}
		return o
	case "publish":
		return r.publish(ctx, q)
	case "grpc":
		return r.grpc(ctx, q)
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
	r.settle(&o, q, doc, t.Version)
	return o
}

// settle records an acknowledged write and compares a read against the ledger (shared by http and
// grpc actions).
func (r *Runner) settle(o *Outcome, q Request, doc map[string]any, version string) {
	d := q.decl
	if o.Class == OK && d.Ack != nil {
		if id, ok := doc[d.Ack.IDField]; ok {
			o.AckID = fmt.Sprint(id)
			fields := map[string]any{}
			for _, f := range d.Ack.Fields {
				fields[f] = q.Body[f]
			}
			r.Ledger.Add(Ack{ID: o.AckID, Table: d.Ack.Table, Key: d.Ack.IDField, Fields: fields, Version: version,
				Step: q.Step, Phase: q.Phase, Action: q.Action, Seq: q.Seq, At: domain.Now()})
		}
	}
	if q.LedgerRef != "" {
		o.AckStep = -1
		if a, ok := r.Ledger.Get(q.LedgerRef); ok {
			o.AckStep = a.Step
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
}

var rpcRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]{0,200}/[A-Za-z_][A-Za-z0-9_]{0,100}$`)

// grpcCodes names the gRPC status codes.
var grpcCodes = []string{"OK", "CANCELLED", "UNKNOWN", "INVALID_ARGUMENT", "DEADLINE_EXCEEDED", "NOT_FOUND",
	"ALREADY_EXISTS", "PERMISSION_DENIED", "RESOURCE_EXHAUSTED", "FAILED_PRECONDITION", "ABORTED", "OUT_OF_RANGE",
	"UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS", "UNAUTHENTICATED"}

func grpcCodeName(c int) string {
	if c >= 0 && c < len(grpcCodes) {
		return grpcCodes[c]
	}
	return "CODE_" + strconv.Itoa(c)
}

// maxGRPCMessage bounds a response message read from a lab replica.
const maxGRPCMessage = 4 << 20

// grpc performs a unary gRPC call against a version-directed replica (RL-FR-15): the request is
// encoded and the response decoded with the contract the simulated caller is built against, so an
// old caller talking to a new replica sees exactly what a deployed old client would. Status codes
// are classified: expected codes are OK, declared intentional codes are intentional rejections,
// UNKNOWN/DEADLINE_EXCEEDED/INTERNAL/UNAVAILABLE/DATA_LOSS are server errors, NOT_FOUND for an
// acknowledged id is a lost ack, anything else (UNIMPLEMENTED included) is unexpected, and a
// response the caller's contract cannot decode is a read mismatch.
func (r *Runner) grpc(ctx context.Context, q Request) Outcome {
	o := Outcome{Request: q}
	var codec GRPCCodec
	if r.GRPC != nil {
		codec = r.GRPC(q.targetSvc)
	}
	if codec == nil {
		o.Class, o.Detail = Unsupported, "grpc action: the release has no old and new grpc contract for "+q.targetSvc
		return o
	}
	if !rpcRe.MatchString(q.RPC) {
		o.Class, o.Detail = Unsupported, fmt.Sprintf("rpc %q is not <package.Service>/<Method>", q.RPC)
		return o
	}
	msg, err := codec.EncodeRequest(q.Caller, q.RPC, q.Body)
	if err != nil {
		o.Class, o.Detail = Unsupported, "request not encodable with the "+q.Caller+" contract: "+err.Error()
		return o
	}
	t, ok := r.pickTarget(q.targetSvc, q.Version)
	if !ok {
		o.Class, o.Detail = Transport, "no ready replica for "+q.targetSvc+"@"+q.Version
		return o
	}
	o.Replica, o.Served = t.Replica, t.Version
	frame := make([]byte, 5+len(msg))
	binary.BigEndian.PutUint32(frame[1:5], uint32(len(msg)))
	copy(frame[5:], msg)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.BaseURL+"/"+q.RPC, bytes.NewReader(frame))
	if err != nil {
		o.Class, o.Detail = Transport, err.Error()
		return o
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	client := r.GRPCClient
	if client == nil {
		client = NewLabGRPCClient(10*time.Second, r.hosts)
	}
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		o.LatencyMs = time.Since(start).Milliseconds()
		o.Class, o.Detail = Transport, err.Error()
		return o
	}
	defer resp.Body.Close()
	data, rerr := io.ReadAll(io.LimitReader(resp.Body, maxGRPCMessage+6))
	o.LatencyMs = time.Since(start).Milliseconds()
	o.Status = resp.StatusCode
	if resp.StatusCode != http.StatusOK {
		o.Class, o.Detail = Unexpected, fmt.Sprintf("HTTP status %d: not a gRPC response", resp.StatusCode)
		return o
	}
	if rerr != nil {
		o.Class, o.Detail = Transport, rerr.Error()
		return o
	}
	st := resp.Trailer.Get("Grpc-Status")
	gm := resp.Trailer.Get("Grpc-Message")
	if st == "" { // trailers-only response
		st, gm = resp.Header.Get("Grpc-Status"), resp.Header.Get("Grpc-Message")
	}
	code, err := strconv.Atoi(st)
	if err != nil || code < 0 {
		o.Class, o.Detail = Transport, "response without a valid grpc-status"
		return o
	}
	o.GRPCCode = &code
	if m, err := url.PathUnescape(gm); err == nil {
		gm = m
	}
	d := q.decl
	expect := d.ExpectCodes
	if len(expect) == 0 {
		expect = []int{0}
	}
	switch {
	case contains(expect, code):
		o.Class = OK
	case contains(d.IntentionalCodes, code):
		o.Class = Intentional
	case code == 5 && q.LedgerRef != "":
		o.Class, o.Detail = LostAck, "acknowledged id "+q.LedgerRef+" not found"
	case code == 2 || code == 4 || code == 13 || code == 14 || code == 15:
		o.Class, o.Detail = ServerError, truncate(grpcCodeName(code)+": "+gm, 300)
	default:
		o.Class, o.Detail = Unexpected, truncate(fmt.Sprintf("grpc status %s not in %v: %s", grpcCodeName(code), expect, gm), 300)
	}
	var doc map[string]any
	if o.Class == OK && code == 0 {
		payload, perr := grpcPayload(data)
		if perr == nil {
			doc, perr = codec.DecodeResponse(q.Caller, q.RPC, payload)
		}
		if perr != nil {
			o.Class, o.Detail = Mismatch, truncate("response not decodable with the "+q.Caller+" contract: "+perr.Error(), 300)
			return o
		}
	}
	r.settle(&o, q, doc, t.Version)
	return o
}

// GRPCHealthCheck asks a lab replica's grpc.health.v1 service for the overall status ("" service)
// and returns nil only for SERVING (RL-FR-15, RL-FR-11). baseURL is http://host:port.
func GRPCHealthCheck(ctx context.Context, client *http.Client, baseURL string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, baseURL+"/grpc.health.v1.Health/Check", bytes.NewReader([]byte{0, 0, 0, 0, 0}))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/grpc")
	req.Header.Set("TE", "trailers")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<10))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("health check: HTTP status %d", resp.StatusCode)
	}
	st := resp.Trailer.Get("Grpc-Status")
	if st == "" {
		st = resp.Header.Get("Grpc-Status")
	}
	if st != "0" {
		return fmt.Errorf("health check: grpc status %q", st)
	}
	msg, err := grpcPayload(data)
	if err != nil {
		return fmt.Errorf("health check: %v", err)
	}
	// HealthCheckResponse{status = 1 (SERVING)}: field 1, varint.
	var status uint64
	for len(msg) > 0 {
		num, typ, n := protowire.ConsumeTag(msg)
		if n < 0 {
			return fmt.Errorf("health check: malformed response")
		}
		msg = msg[n:]
		if num == 1 && typ == protowire.VarintType {
			v, m := protowire.ConsumeVarint(msg)
			if m < 0 {
				return fmt.Errorf("health check: malformed response")
			}
			status, msg = v, msg[m:]
			continue
		}
		m := protowire.ConsumeFieldValue(num, typ, msg)
		if m < 0 {
			return fmt.Errorf("health check: malformed response")
		}
		msg = msg[m:]
	}
	if status != 1 {
		return fmt.Errorf("health check: status %d, not SERVING", status)
	}
	return nil
}

// grpcPayload extracts the single uncompressed message of a unary response body.
func grpcPayload(b []byte) ([]byte, error) {
	if len(b) < 5 {
		return nil, fmt.Errorf("response has no message")
	}
	if b[0] != 0 {
		return nil, fmt.Errorf("compressed response messages are not supported")
	}
	n := binary.BigEndian.Uint32(b[1:5])
	if n > maxGRPCMessage || int(n) != len(b)-5 {
		return nil, fmt.Errorf("response is not exactly one message of %d bytes", n)
	}
	return b[5:], nil
}

// publish delivers an event (twice for a duplicate delivery). A routed event is acknowledged: with an
// ack declaration its id (taken from the payload) enters the ledger with its channel, so the oracle
// checks that a consumer applied it (RL-FR-16).
func (r *Runner) publish(ctx context.Context, q Request) Outcome {
	o := Outcome{Request: q, Served: q.Version}
	if r.Publisher == nil {
		o.Class, o.Detail = Unsupported, "publish to "+q.Channel+": the lab has no event broker"
		return o
	}
	if q.Channel == "" {
		o.Class, o.Detail = Unsupported, "publish action without a channel"
		return o
	}
	var enc EncodedEvent
	var err error
	if r.Codec != nil {
		enc, err = r.Codec.Encode(q.Channel, q.EventClass, q.Body)
	} else {
		enc.Body, err = json.Marshal(q.Body)
		enc.ContentType = ContentJSON
	}
	if err != nil {
		// The event cannot be produced in the declared encoding: never a pass (RL-FR-16).
		o.Class, o.Detail = Unsupported, "publish to "+q.Channel+": "+err.Error()
		return o
	}
	ev := Event{ID: fmt.Sprintf("rl-%d-%d", q.Step, q.Seq), Class: q.EventClass, Body: enc.Body, ContentType: enc.ContentType, Key: enc.Key, Seq: q.Seq}
	if q.Corpus {
		ev.ID = fmt.Sprintf("rl-corpus-%d-%d", q.Step, q.Seq)
	}
	deliveries := 1
	if q.Duplicate {
		deliveries = 2
	}
	start := time.Now()
	for i := 0; i < deliveries; i++ {
		routed, err := r.Publisher.Publish(ctx, q.Channel, ev)
		if err != nil {
			o.Class, o.Detail = Transport, "publish to "+q.Channel+": "+err.Error()
			o.LatencyMs = time.Since(start).Milliseconds()
			return o
		}
		if !routed {
			o.Class, o.Detail = Transport, "event not routed: no queue receives channel "+q.Channel
			o.LatencyMs = time.Since(start).Milliseconds()
			return o
		}
	}
	o.LatencyMs = time.Since(start).Milliseconds()
	o.Class = OK
	var notes []string
	if q.Duplicate {
		notes = append(notes, "delivered twice (duplicate delivery)")
	}
	if q.Reordered {
		notes = append(notes, "delivered out of order")
	}
	if q.Corpus {
		notes = append(notes, "old-format corpus payload")
	}
	o.Detail = strings.Join(notes, "; ")
	if d := q.decl; d != nil && d.Ack != nil {
		if id, ok := q.Body[d.Ack.IDField]; ok && id != nil {
			o.AckID = fmt.Sprint(id)
			fields := map[string]any{}
			for _, f := range d.Ack.Fields {
				fields[f] = q.Body[f]
			}
			r.Ledger.Add(Ack{ID: o.AckID, Table: d.Ack.Table, Key: d.Ack.IDField, Fields: fields, Version: q.Version,
				Step: q.Step, Phase: q.Phase, Action: q.Action, Seq: q.Seq, At: domain.Now(), Channel: q.Channel})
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
