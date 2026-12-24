package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/rolloutlab/rolloutlab/internal/api"
	"github.com/rolloutlab/rolloutlab/internal/boot"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/integrations"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/mcpserver"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
)

func logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func isLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// startMetrics serves reg at GET /metrics on addr until stop is called (RL-NFR-08, §13). Like the
// API it binds only addresses outside lab networks (lab.ControlListeners), so lab guests cannot
// scrape it. The exposition carries project ids and counters, never payloads or secrets; bind it
// to loopback or a private monitoring network. An empty addr serves nothing.
func startMetrics(ctx context.Context, d *lab.DockerRuntime, reg *metrics.Registry, addr string, log *slog.Logger) (stop func(), bound []string, err error) {
	if addr == "" || reg == nil {
		return func() {}, nil, nil
	}
	lns, _, err := lab.ControlListeners(ctx, d, addr)
	if err != nil {
		return nil, nil, err
	}
	mux := http.NewServeMux()
	mux.Handle("/metrics", reg.Handler())
	hs := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	for _, ln := range lns {
		bound = append(bound, ln.Addr().String())
		go func(ln net.Listener) { _ = hs.Serve(ln) }(ln)
	}
	log.Info("metrics listening", "addr", addr, "bound", bound)
	return func() { _ = hs.Close() }, bound, nil
}

func serveCmd(g *globals) *cobra.Command {
	var listen, certFile, keyFile, bootstrapSubject, metricsListen string
	var roots []string
	var worker, plaintextBehindProxy bool
	c := &cobra.Command{
		Use:   "serve",
		Short: "Run the API server (+ Streamable HTTP MCP at /mcp, signed webhooks) and optionally a worker",
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !isLoopback(listen) && certFile == "" && !plaintextBehindProxy {
				return exitf(ExitPolicy, "refusing to listen on %s without TLS; pass --tls-cert/--tls-key (team profile) or --plaintext-behind-proxy when a TLS proxy terminates in front", listen)
			}
			ctx := cmd.Context()
			p, err := boot.Open(ctx, boot.Config{DataDir: g.dataDir, NoLab: g.noLab, RegistryRoots: roots})
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			log := logger()
			if err != nil {
				log.Warn("planner unavailable", "err", err)
			}
			// Team profile: a local Docker socket or plain tcp lab engine stops the server (§17.3).
			if perr := p.ProfileErr(); perr != nil {
				return perr
			}
			_, created, err := p.BootstrapToken(ctx, bootstrapSubject)
			if err != nil {
				return err
			}
			if created {
				// The token itself never goes to stderr (container logs are collected and kept): it is
				// read from the 0600 file (§17.3).
				fmt.Fprintf(os.Stderr, "bootstrap admin token for %s created; it is stored 0600 in %s (use --token-file with that path; it is not logged)\n",
					bootstrapSubject, filepath.Join(p.Cfg.DataDir, "bootstrap-token"))
			}
			hooks := &integrations.Receiver{App: p.App, Store: p.Store, Log: log}
			// Campaign endings reach the integrations that started them through the outbox (RL-NFR-09).
			p.Engine.Sinks = append(p.Engine.Sinks, &integrations.Notifier{Store: p.Store})
			// Load shedding (RL-NFR-08): a bound on concurrently served requests over the whole mux
			// (API, /mcp, webhooks; /healthz and SSE streams exempt) answers 503 with Retry-After
			// beyond it; reading a request body is bounded so slow clients cannot hold the slots.
			srv := &api.Server{App: p.App, Log: log, Webhook: hooks.Handler(),
				MaxInFlight: p.Cfg.MaxInFlightRequests, OnShed: p.Engine.Metrics.RequestShed,
				BodyReadTimeout: time.Duration(p.Cfg.RequestBodyTimeoutSeconds) * time.Second}
			mux := http.NewServeMux()
			mux.Handle("/mcp", mcpserver.HTTPHandler(p.App, boot.Version))
			mux.Handle("/", srv.Handler())
			hs := &http.Server{Addr: listen, Handler: srv.Shed(mux), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
			// A process that drives Docker labs joins every lab network: bind the API only to the
			// addresses that exist now, outside lab networks, before any lab is created, so lab
			// guests can never reach the API, /mcp or the webhook receiver (RL-FR-11, RL-NFR-12).
			// When the engine cannot list lab networks serve refuses to start (ExitInfra) rather
			// than bind an address it cannot prove is outside every lab.
			lns, addrs, err := lab.ControlListeners(ctx, p.Docker, listen)
			if err != nil {
				return &ExitError{ExitInfra, err}
			}
			stopMetrics, _, err := startMetrics(ctx, p.Docker, p.Metrics, metricsListen, log)
			if err != nil {
				for _, l := range lns {
					_ = l.Close()
				}
				return &ExitError{ExitInfra, err}
			}
			defer stopMetrics()
			if worker {
				startReaper(ctx, p, log)
				// Registered after p.Close, so it runs first: the plane stays open until the
				// worker has released its lease and torn down its lab.
				defer startWorker(ctx, func(ctx context.Context) { p.Engine.Work(ctx, time.Second) }, workerGrace, log)()
			}
			log.Info("listening", "addr", listen, "bound", addrs, "worker", worker, "version", boot.Version)
			return serveListeners(ctx, hs, lns, certFile, keyFile)
		},
	}
	c.Flags().StringVar(&listen, "listen", "127.0.0.1:8480", "listen address (loopback by default)")
	c.Flags().StringVar(&certFile, "tls-cert", "", "TLS certificate")
	c.Flags().StringVar(&keyFile, "tls-key", "", "TLS key")
	c.Flags().BoolVar(&plaintextBehindProxy, "plaintext-behind-proxy", false, "allow non-loopback plaintext when a TLS proxy terminates in front")
	c.Flags().BoolVar(&worker, "worker", true, "run an in-process worker")
	c.Flags().StringSliceVar(&roots, "registry-root", nil, "directories projects may import registries from (default $ROLLOUTLAB_REGISTRY_ROOTS)")
	c.Flags().StringVar(&bootstrapSubject, "bootstrap-subject", "admin@localhost", "subject of the first admin principal")
	c.Flags().StringVar(&metricsListen, "metrics-listen", "", "serve Prometheus metrics at /metrics on this address (empty: off); use loopback or a private monitoring network")
	return c
}

// serveListeners serves hs on every listener until ctx ends (graceful shutdown of all of them) or
// one listener fails (every other one is closed). Leased campaigns are re-queued when leases expire.
func serveListeners(ctx context.Context, hs *http.Server, lns []net.Listener, certFile, keyFile string) error {
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_ = hs.Shutdown(sctx)
	}()
	errc := make(chan error, len(lns))
	for _, ln := range lns {
		go func(ln net.Listener) {
			if certFile != "" {
				errc <- hs.ServeTLS(ln, certFile, keyFile)
			} else {
				errc <- hs.Serve(ln)
			}
		}(ln)
	}
	var first error
	for range lns {
		if err := <-errc; err != nil && !errors.Is(err, http.ErrServerClosed) && first == nil {
			first = err
			_ = hs.Close()
			for _, l := range lns { // a listener that never reached Serve is not tracked by hs
				_ = l.Close()
			}
		}
	}
	return first
}

func workerCmd(g *globals) *cobra.Command {
	var metricsListen string
	c := &cobra.Command{
		Use:   "worker",
		Short: "Run a campaign worker (claims queued campaigns, holds leases, reaps orphaned labs)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			p, err := boot.Open(ctx, boot.Config{DataDir: g.dataDir, NoLab: g.noLab})
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			log := logger()
			// Team profile: a local Docker socket or plain tcp lab engine stops the worker (§17.3),
			// whatever else failed to open: the refusal is the reason the operator must act on.
			if perr := p.ProfileErr(); perr != nil {
				return perr
			}
			if err != nil {
				return &ExitError{ExitInfra, err}
			}
			ok, detail := p.LabStatus()
			transport, _ := p.LabTransport()
			log.Info("worker started", "lab", ok, "detail", detail, "transport", transport, "profile", p.Cfg.Engine.Profile, "worker", p.Cfg.Worker)
			stopMetrics, _, err := startMetrics(ctx, p.Docker, p.Metrics, metricsListen, log)
			if err != nil {
				return &ExitError{ExitInfra, err}
			}
			defer stopMetrics()
			startReaper(ctx, p, log)
			p.Engine.Work(ctx, time.Second)
			return nil
		},
	}
	c.Flags().StringVar(&metricsListen, "metrics-listen", "", "serve Prometheus metrics at /metrics on this address (empty: off); use loopback or a private monitoring network")
	return c
}

func mcpCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "mcp",
		Short: "Run the MCP server over stdio for the local user (lab-only tools; no approvals)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			p, err := boot.Open(ctx, boot.Config{DataDir: g.dataDir, NoLab: g.noLab})
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			log := logger()
			startReaper(ctx, p, log)
			defer startWorker(ctx, func(ctx context.Context) { p.Engine.Work(ctx, time.Second) }, workerGrace, log)()
			s := mcpserver.New(p.App, boot.LocalPrincipal(), boot.Version)
			return s.Run(ctx, &mcp.StdioTransport{})
		},
	}
}

// workerGrace bounds how long serve --worker and mcp wait, after their context ends, for the
// in-process worker to finish its graceful shutdown (lease release, lab teardown) before the
// plane is closed.
const workerGrace = 90 * time.Second

// startWorker runs work in a goroutine and returns a wait function that stops it (cancels its
// context) and blocks until work returns or grace has passed. It reports whether work returned.
// Callers defer the wait after deferring the plane's Close, so the store and data-dir lock outlive
// the worker's graceful shutdown (lease release, lab teardown) and a restart of serve --worker or
// of an MCP client is not counted as a worker crash.
func startWorker(ctx context.Context, work func(context.Context), grace time.Duration, log *slog.Logger) func() bool {
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		work(wctx)
	}()
	return func() bool {
		cancel()
		t := time.NewTimer(grace)
		defer t.Stop()
		select {
		case <-done:
			return true
		case <-t.C:
			if log != nil {
				log.Warn("worker did not stop within the shutdown grace period; closing anyway", "grace", grace.String())
			}
			return false
		}
	}
}

// startReaper runs the orphan-lab reaper next to every engine worker (serve --worker, worker,
// mcp). It consults the campaign store: labs of finished, cancelled or abandoned campaigns are
// removed at once, labs of campaigns under a live lease never, unowned labs after their lease
// (RL-NFR-10, RL-FR-34, §17.3 cleanup drills).
func startReaper(ctx context.Context, p *boot.Plane, log *slog.Logger) {
	go runRetention(ctx, p, time.Hour, log)
	r := p.LabReaper()
	if r == nil {
		return
	}
	go lab.RunReaper(ctx, r, p.Store, time.Minute, log)
}

// runRetention deletes the evidence of finished campaigns whose retention expired, honouring legal
// holds, once at start and then every interval (RL-FR-34, Master §17 retention).
func runRetention(ctx context.Context, p *boot.Plane, interval time.Duration, log *slog.Logger) {
	for {
		n, err := p.Engine.SweepRetention(ctx, time.Now().UTC())
		if log != nil && (n > 0 || err != nil) {
			log.Info("retention sweep", "campaigns", n, "error", errString(err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ---------- remote mode ----------

type remoteClient struct {
	ctx     context.Context
	base    string
	token   string
	project string
	err     error // the token file could not be read
}

// remoteToken resolves the API token for remote mode without putting it on a command line
// (§17.3): --token-file, then ROLLOUTLAB_TOKEN_FILE (a mounted CI or secret-manager file), then
// ROLLOUTLAB_TOKEN; the deprecated --token flag still wins when given. A named but unreadable or
// empty file fails loudly instead of silently sending no token.
func (g *globals) remoteToken() (string, error) {
	if g.token != "" {
		return g.token, nil
	}
	for _, f := range []struct{ name, path string }{{"--token-file", g.tokenFile}, {"ROLLOUTLAB_TOKEN_FILE", os.Getenv("ROLLOUTLAB_TOKEN_FILE")}} {
		if f.path == "" {
			continue
		}
		b, err := os.ReadFile(f.path)
		if err != nil {
			return "", exitf(ExitPolicy, "%s %s cannot be read: %v", f.name, f.path, errors.Unwrap(err))
		}
		if tok := strings.TrimSpace(string(b)); tok != "" {
			return tok, nil
		}
		return "", exitf(ExitPolicy, "%s %s is empty", f.name, f.path)
	}
	return os.Getenv("ROLLOUTLAB_TOKEN"), nil
}

func (g *globals) remote(ctx context.Context) *remoteClient {
	tok, err := g.remoteToken()
	return &remoteClient{ctx: ctx, base: strings.TrimRight(g.server, "/"), token: tok, project: g.project, err: err}
}

func (r *remoteClient) raw(method, path string, body any) ([]byte, error) {
	if r.project == "" {
		return nil, exitf(ExitPolicy, "--project is required in remote mode")
	}
	return r.rawV1(method, "/projects/"+url.PathEscape(r.project)+path, body)
}

// rawV1 calls a /v1 path that is not under a project (for example /v1/tokens).
func (r *remoteClient) rawV1(method, path string, body any) ([]byte, error) {
	if r.err != nil {
		return nil, r.err
	}
	u, err := url.Parse(r.base + "/v1" + path)
	if err != nil || (u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Host))) {
		return nil, exitf(ExitPolicy, "server must be https:// (or http:// on loopback)")
	}
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequestWithContext(r.ctx, method, u.String(), rd)
	req.Header.Set("Authorization", "Bearer "+r.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 2 * time.Minute}).Do(req)
	if err != nil {
		return nil, exitf(ExitInfra, "server unreachable: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 300<<20))
	if err != nil {
		return nil, exitf(ExitInfra, "reading response: %v", err)
	}
	if resp.StatusCode >= 300 {
		var pr api.Problem
		if json.Unmarshal(b, &pr) == nil && pr.Code != "" {
			return nil, domain.E(pr.Code, "%s (request %s)", pr.Detail, pr.RequestID)
		}
		return nil, exitf(ExitInfra, "server returned %d", resp.StatusCode)
	}
	return b, nil
}

func (r *remoteClient) get(path string, out any) error {
	b, err := r.raw("GET", path, nil)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (r *remoteClient) post(path string, body, out any) error {
	b, err := r.raw("POST", path, body)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}
