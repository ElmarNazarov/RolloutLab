// Package rehearsaltest is an in-memory lab runtime for tests of the rehearsal and campaign packages
// without a container engine (RL-NFR-17). It simulates the warehouse example (examples/warehouse):
// one PostgreSQL-like orders table whose columns follow the approved migrations, and HTTP replicas of
// the old (v1: orders.status) and new (v2: orders.shipping_status) revision served on loopback. It
// never runs a container, a shell or SQL text: the migration SQL is only matched against the
// warehouse example's statements.
package rehearsaltest

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/labdb"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Runtime is a lab.Runtime whose labs live in this process. The knobs make individual operations
// fail so tests reach error and infrastructure paths. Instance maps of one lab are only changed by
// calls the rehearsal makes one at a time (no worker-interrupt faults).
type Runtime struct {
	lab.Runtime // nil: methods not overridden here panic (none are used by the rehearsal)

	mu   sync.Mutex
	labs map[string]*state
	// Ops records every runtime operation as "op decl-or-instance".
	Ops []string

	// UpErr fails Up; ConnectErr fails ConnectDB; StartErr fails StartReplica of the named declaration
	// ("api-new") after StartOK successful starts of it; ExecErr fails Exec; DownErr fails Down;
	// StopErr fails StopReplica; KillErr fails Kill.
	UpErr, ConnectErr, ExecErr, DownErr, StopErr, KillErr error
	// UpOK is the number of labs Up provisions before UpErr applies.
	UpOK     int
	ups      int
	StartErr map[string]error
	StartOK  map[string]int
	// Unhealthy makes replicas of the named declarations answer 503 on their health path.
	Unhealthy map[string]bool
	// DumpExit makes pg_dump and pg_restore exit with this code.
	DumpExit int
	// FailSQL makes Exec of SQL containing the substring fail (a failing approved step).
	FailSQL string
	// V1Rejects makes old-revision replicas answer 500 on every order request.
	V1Rejects bool
	starts    map[string]int
}

// state is one lab: its database and the HTTP servers of its replicas.
type state struct {
	db      *DB
	servers map[string]*httptest.Server
}

// Name is the runtime profile name.
func (r *Runtime) Name() string { return "fake" }

// StallsThroughProxy reports false: faults pause instances in place.
func (r *Runtime) StallsThroughProxy() bool { return false }

func (r *Runtime) rec(op string) {
	r.mu.Lock()
	r.Ops = append(r.Ops, op)
	r.mu.Unlock()
}

// Count returns how many recorded operations start with prefix.
func (r *Runtime) Count(prefix string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, o := range r.Ops {
		if strings.HasPrefix(o, prefix) {
			n++
		}
	}
	return n
}

// Open returns the number of labs that are up.
func (r *Runtime) Open() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.labs)
}

func (r *Runtime) state(l *lab.Lab) *state {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.labs[l.ID]
}

// Up provisions a lab with its database instance.
func (r *Runtime) Up(_ context.Context, m lab.Manifest) (*lab.Lab, error) {
	r.rec("up " + m.LabID)
	r.mu.Lock()
	r.ups++
	n := r.ups
	r.mu.Unlock()
	if r.UpErr != nil && n > r.UpOK {
		return nil, r.UpErr
	}
	l := &lab.Lab{ID: m.LabID, Project: m.Project, Network: "fake-" + m.LabID, Manifest: m, Instances: map[string]*lab.Instance{}}
	for _, c := range m.Containers {
		if c.Role == "database" {
			l.Instances[m.LabID+"-"+c.Name] = &lab.Instance{Name: m.LabID + "-" + c.Name, Role: c.Role, Host: "127.0.0.1", Alias: c.Name, Port: c.Port, Engine: c.Engine}
		}
	}
	r.mu.Lock()
	if r.labs == nil {
		r.labs = map[string]*state{}
	}
	r.labs[m.LabID] = &state{db: NewDB(), servers: map[string]*httptest.Server{}}
	r.mu.Unlock()
	return l, nil
}

// StartReplica starts one replica of a declaration as a loopback HTTP server.
func (r *Runtime) StartReplica(_ context.Context, l *lab.Lab, decl string, index int) (*lab.Instance, error) {
	r.rec("start " + decl)
	r.mu.Lock()
	if r.starts == nil {
		r.starts = map[string]int{}
	}
	r.starts[decl]++
	n := r.starts[decl]
	r.mu.Unlock()
	if err := r.StartErr[decl]; err != nil && n > r.StartOK[decl] {
		return nil, err
	}
	d, ok := l.Decl(decl)
	if !ok {
		return nil, fmt.Errorf("no declaration %s", decl)
	}
	st := r.state(l)
	if st == nil {
		return nil, fmt.Errorf("lab %s is down", l.ID)
	}
	app := &app{db: st.db, v1: d.Version == "old", unhealthy: r.Unhealthy[decl], health: d.Health, rejects: r.V1Rejects && d.Version == "old"}
	srv := httptest.NewServer(app)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "http://"))
	p, _ := strconv.Atoi(port)
	in := &lab.Instance{Name: fmt.Sprintf("%s-%s-%d", l.ID, decl, index), Role: d.Role, Service: d.Service, Version: d.Version, Index: index,
		Host: "127.0.0.1", Port: p, Alias: fmt.Sprintf("%s-%d", decl, index), Aliases: []string{d.Service}}
	r.mu.Lock()
	st.servers[in.Name] = srv
	r.mu.Unlock()
	l.Instances[in.Name] = in
	return in, nil
}

func (r *Runtime) remove(l *lab.Lab, in *lab.Instance) {
	r.mu.Lock()
	var srv *httptest.Server
	if st := r.labs[l.ID]; st != nil {
		srv = st.servers[in.Name]
		delete(st.servers, in.Name)
	}
	r.mu.Unlock()
	if srv != nil {
		srv.CloseClientConnections()
		srv.Close()
	}
	delete(l.Instances, in.Name)
}

// StopReplica stops a replica gracefully.
func (r *Runtime) StopReplica(_ context.Context, l *lab.Lab, in *lab.Instance) error {
	r.rec("stop " + in.Name)
	if r.StopErr != nil {
		return r.StopErr
	}
	r.remove(l, in)
	return nil
}

// Kill stops a replica abruptly.
func (r *Runtime) Kill(_ context.Context, l *lab.Lab, in *lab.Instance) error {
	r.rec("kill " + in.Name)
	if r.KillErr != nil {
		return r.KillErr
	}
	r.remove(l, in)
	return nil
}

// Exec answers pg_dump and pg_restore in the database instance with a dump of the lab database.
func (r *Runtime) Exec(_ context.Context, l *lab.Lab, in *lab.Instance, argv []string, stdin []byte) (*lab.ExecResult, error) {
	r.rec("exec " + strings.Join(argv, " "))
	if r.ExecErr != nil {
		return nil, r.ExecErr
	}
	st := r.state(l)
	if st == nil || in == nil || in.Role != "database" || len(argv) == 0 {
		return &lab.ExecResult{ExitCode: 127, Stderr: []byte("not a database instance")}, nil
	}
	if r.DumpExit != 0 {
		return &lab.ExecResult{ExitCode: r.DumpExit, Stderr: []byte(argv[0] + ": simulated failure")}, nil
	}
	switch argv[0] {
	case "pg_dump":
		b, err := st.db.dump()
		return &lab.ExecResult{Stdout: b}, err
	case "pg_restore":
		if err := st.db.load(stdin); err != nil {
			return &lab.ExecResult{ExitCode: 1, Stderr: []byte(err.Error())}, nil
		}
		return &lab.ExecResult{}, nil
	}
	return &lab.ExecResult{ExitCode: 127, Stderr: []byte(argv[0] + ": not found")}, nil
}

// Logs returns a fixed log line.
func (r *Runtime) Logs(context.Context, *lab.Lab, *lab.Instance) (string, error) {
	return "fake replica log", nil
}

// Partition records a network partition.
func (r *Runtime) Partition(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	r.rec("partition " + in.Name)
	return nil
}

// Heal records a healed partition.
func (r *Runtime) Heal(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	r.rec("heal " + in.Name)
	return nil
}

// Freeze records a freeze.
func (r *Runtime) Freeze(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	r.rec("freeze " + in.Name)
	return nil
}

// Thaw records a thaw.
func (r *Runtime) Thaw(_ context.Context, _ *lab.Lab, in *lab.Instance) error {
	r.rec("thaw " + in.Name)
	return nil
}

// SetLatency records a latency change.
func (r *Runtime) SetLatency(_ context.Context, _ *lab.Lab, in *lab.Instance, ms, _ int) error {
	r.rec(fmt.Sprintf("latency %s %d", in.Name, ms))
	return nil
}

// Down removes a lab and stops its replicas.
func (r *Runtime) Down(_ context.Context, l *lab.Lab) error {
	r.rec("down " + l.ID)
	r.mu.Lock()
	st := r.labs[l.ID]
	delete(r.labs, l.ID)
	r.mu.Unlock()
	if st != nil {
		for _, s := range st.servers {
			s.CloseClientConnections()
			s.Close()
		}
	}
	return r.DownErr
}

// Reap removes nothing: labs of this runtime never outlive the process.
func (r *Runtime) Reap(context.Context, time.Time, func(string) bool) ([]string, error) {
	return nil, nil
}

// ConnectDB hands the worker its connection to the lab database (rehearsal.DBConnector).
func (r *Runtime) ConnectDB(_ context.Context, l *lab.Lab) (labdb.Conn, error) {
	r.rec("connect " + l.ID)
	if r.ConnectErr != nil {
		return nil, r.ConnectErr
	}
	st := r.state(l)
	if st == nil {
		return nil, fmt.Errorf("lab %s is down", l.ID)
	}
	return &Conn{db: st.db, failSQL: r.FailSQL}, nil
}

// DBOf returns the database of an open lab (nil when it is down).
func (r *Runtime) DBOf(labID string) *DB {
	r.mu.Lock()
	defer r.mu.Unlock()
	if st := r.labs[labID]; st != nil {
		return st.db
	}
	return nil
}

// ---------- database ----------

type order struct {
	ID       int64   `json:"id"`
	SKU      string  `json:"sku"`
	Qty      int     `json:"qty"`
	Status   *string `json:"status,omitempty"`
	Shipping *string `json:"shipping,omitempty"`
}

// DB is the warehouse orders table: which of the status columns exist and the rows.
type DB struct {
	mu          sync.Mutex
	HasTable    bool            `json:"hasTable"`
	HasStatus   bool            `json:"hasStatus"`
	HasShipping bool            `json:"hasShipping"`
	Orders      []order         `json:"orders"`
	NextID      int64           `json:"nextId"`
	Flags       map[string]bool `json:"flags"`
	// Statements counts executed statements (baseline, fixture, migrations, flags).
	Statements int `json:"statements"`
}

// NewDB returns an empty database.
func NewDB() *DB { return &DB{NextID: 1, Flags: map[string]bool{}} }

func (d *DB) dump() ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return json.Marshal(d)
}

func (d *DB) load(b []byte) error {
	var x DB
	if err := json.Unmarshal(b, &x); err != nil {
		return fmt.Errorf("pg_restore: not a dump: %w", err)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.HasTable, d.HasStatus, d.HasShipping, d.Orders, d.NextID, d.Flags = x.HasTable, x.HasStatus, x.HasShipping, x.Orders, x.NextID, x.Flags
	return nil
}

// Rows returns the number of orders.
func (d *DB) Rows() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.Orders)
}

// Columns reports which status columns exist.
func (d *DB) Columns() (status, shipping bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.HasStatus, d.HasShipping
}

var errNoColumn = errors.New("column does not exist")

func (d *DB) exec(sql string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.Statements++
	if strings.Contains(sql, "CREATE TABLE orders") {
		d.HasTable, d.HasStatus = true, true
	}
	if strings.Contains(sql, "ADD COLUMN shipping_status") {
		d.HasShipping = true
	}
	if strings.Contains(sql, "DROP COLUMN status") {
		if !d.HasStatus {
			return errNoColumn
		}
		d.HasStatus = false
		for i := range d.Orders {
			d.Orders[i].Status = nil
		}
	}
	if strings.Contains(sql, "ADD COLUMN status") {
		d.HasStatus = true
	}
	return nil
}

func (d *DB) insert(sku string, qty int, v1 bool) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	o := order{ID: d.NextID, SKU: sku, Qty: qty}
	s := "new"
	switch {
	case v1 && !d.HasStatus, !v1 && !d.HasShipping:
		return 0, errNoColumn
	case v1:
		o.Status = &s
	default:
		o.Shipping = &s
	}
	d.NextID++
	d.Orders = append(d.Orders, o)
	return o.ID, nil
}

func (d *DB) get(id int64, v1 bool) (*order, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if (v1 && !d.HasStatus) || (!v1 && !d.HasShipping) {
		return nil, errNoColumn
	}
	for _, o := range d.Orders {
		if o.ID == id {
			return &o, nil
		}
	}
	return nil, nil
}

// Conn is the worker's connection to a fake lab database (labdb.Conn). Its Script method makes it
// a backfill.MySQLScripter, so the warehouse backfill recipe runs against it.
type Conn struct {
	db      *DB
	failSQL string
	closed  bool
}

// Dialect is PostgreSQL.
func (c *Conn) Dialect() string { return labdb.Postgres }

// Exec applies the warehouse statements it recognises.
func (c *Conn) Exec(_ context.Context, sql string) error {
	if c.failSQL != "" && strings.Contains(sql, c.failSQL) {
		return fmt.Errorf("ERROR: simulated failure of %q", c.failSQL)
	}
	return c.db.exec(sql)
}

// QueryReadOnly answers the oracle's acknowledged-writes and NOT NULL queries.
func (c *Conn) QueryReadOnly(_ context.Context, sql string, args ...any) ([][]any, error) {
	d := c.db
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.Contains(sql, "= ANY($1)") && len(args) == 1:
		ids, _ := args[0].([]string)
		want := map[string]bool{}
		for _, id := range ids {
			want[id] = true
		}
		var rows [][]any
		for _, o := range d.Orders {
			if s := strconv.FormatInt(o.ID, 10); want[s] {
				rows = append(rows, []any{s})
			}
		}
		return rows, nil
	case strings.Contains(sql, "IS NULL") && strings.Contains(sql, "shipping_status"):
		if !d.HasShipping {
			return nil, errNoColumn
		}
		n := 0
		for _, o := range d.Orders {
			if o.Shipping == nil {
				n++
			}
		}
		return [][]any{{int64(n)}}, nil
	}
	return nil, fmt.Errorf("fake database: unsupported query %q", sql)
}

// Close closes the connection.
func (c *Conn) Close() { c.closed = true }

// Script answers the statements of the MySQL backfill runner for the warehouse backfill
// (shipping_status from status, legacy-unknown for NULL), all rows in one batch.
func (c *Conn) Script(_ context.Context, sql string) ([][]any, error) {
	d := c.db
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case strings.Contains(sql, "information_schema.columns"):
		return [][]any{{"bigint", "bigint", nil, nil}}, nil
	case strings.Contains(sql, "SELECT @rl_n"):
		if !d.HasShipping {
			return nil, errNoColumn
		}
		var n, maxID int64
		for i := range d.Orders {
			o := &d.Orders[i]
			if o.Shipping != nil {
				continue
			}
			v := "legacy-unknown"
			if o.Status != nil {
				v = *o.Status
			}
			o.Shipping = &v
			n++
			maxID = max(maxID, o.ID)
		}
		if n == 0 {
			return [][]any{{"0", ""}}, nil
		}
		return [][]any{{strconv.FormatInt(n, 10), hex.EncodeToString([]byte(strconv.FormatInt(maxID, 10)))}}, nil
	case strings.Contains(sql, "SELECT COUNT(*) FROM"):
		n := 0
		for _, o := range d.Orders {
			if o.Shipping == nil {
				n++
			}
		}
		return [][]any{{strconv.Itoa(n)}}, nil
	}
	return nil, nil
}

// ---------- application replicas ----------

// app serves the warehouse API of one revision.
type app struct {
	db        *DB
	v1        bool
	unhealthy bool
	rejects   bool
	health    string
}

func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	health := a.health
	if health == "" {
		health = "/"
	}
	switch {
	case r.URL.Path == health:
		if a.unhealthy {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"ok":true}`))
	case a.rejects:
		http.Error(w, "internal error", http.StatusInternalServerError)
	case r.Method == http.MethodPost && r.URL.Path == "/orders":
		var in struct {
			SKU string `json:"sku"`
			Qty int    `json:"qty"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if in.Qty <= 0 {
			http.Error(w, `{"detail":"qty must be positive"}`, http.StatusUnprocessableEntity)
			return
		}
		id, err := a.db.insert(in.SKU, in.Qty, a.v1)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "sku": in.SKU, "qty": in.Qty})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/orders/"):
		id, err := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/orders/"), 10, 64)
		if err != nil {
			http.Error(w, "bad id", http.StatusUnprocessableEntity)
			return
		}
		o, err := a.db.get(id, a.v1)
		switch {
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case o == nil:
			http.Error(w, "not found", http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": o.ID, "sku": o.SKU, "qty": o.Qty})
		}
	default:
		http.NotFound(w, r)
	}
}

// ---------- warehouse example ----------

// WarehouseDir copies examples/warehouse (relative to a package directory two levels below the
// repository root) into a temporary directory, pins its images to fixed digests and speeds up its
// workload. edit, when set, may change the copy before it is returned.
func WarehouseDir(t testing.TB, edit func(dir string)) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../../examples/warehouse")); err != nil {
		t.Fatal(err)
	}
	pins := releases.Lock{Images: map[string]string{}, Volumes: map[string][]releases.PinnedVolume{}}
	for i, ref := range []string{"api-v1", "api-v2", "postgres-17"} {
		pins.Images[ref] = "sha256:" + strings.Repeat(string(rune('a'+i)), 64)
		pins.Volumes[ref] = []releases.PinnedVolume{}
	}
	if err := releases.WriteLock(dir, pins); err != nil {
		t.Fatal(err)
	}
	Replace(t, filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml"), "perStep: 12", "perStep: 6")
	Replace(t, filepath.Join(dir, "workloads", "warehouse-flow-v1.yaml"), "maxRps: 50", "maxRps: 1000")
	if edit != nil {
		edit(dir)
	}
	return dir
}

// Replace rewrites one exact substring of a file (fails the test when it is absent).
func Replace(t testing.TB, path, old, next string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), old) {
		t.Fatalf("%s: %q not found", path, old)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, next, 1)), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Images returns the image digest references of a registry (image name -> digest).
func Images(reg *releases.Registry) map[string]string {
	out := map[string]string{}
	for _, im := range reg.Images {
		out[im.Image] = im.Digest
	}
	return out
}
