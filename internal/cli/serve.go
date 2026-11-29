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
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/rolloutlab/rolloutlab/internal/api"
	"github.com/rolloutlab/rolloutlab/internal/boot"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/integrations"
	"github.com/rolloutlab/rolloutlab/internal/mcpserver"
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

func serveCmd(g *globals) *cobra.Command {
	var listen, certFile, keyFile, bootstrapSubject string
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
			tok, created, err := p.BootstrapToken(ctx, bootstrapSubject)
			if err != nil {
				return err
			}
			if created {
				fmt.Fprintf(os.Stderr, "bootstrap admin token for %s (stored 0600 in %s/bootstrap-token):\n%s\n", bootstrapSubject, p.Cfg.DataDir, tok)
			}
			hooks := &integrations.Receiver{App: p.App, Store: p.Store, Log: log}
			srv := &api.Server{App: p.App, Log: log, Webhook: hooks.Handler()}
			mux := http.NewServeMux()
			mux.Handle("/mcp", mcpserver.HTTPHandler(p.App, boot.Version))
			mux.Handle("/", srv.Handler())
			hs := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
			if worker {
				go p.Engine.Work(ctx, time.Second)
			}
			go func() {
				<-ctx.Done()
				sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				defer cancel()
				_ = hs.Shutdown(sctx) // graceful drain; leased campaigns are re-queued when leases expire
			}()
			log.Info("listening", "addr", listen, "worker", worker, "version", boot.Version)
			if certFile != "" {
				err = hs.ListenAndServeTLS(certFile, keyFile)
			} else {
				err = hs.ListenAndServe()
			}
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		},
	}
	c.Flags().StringVar(&listen, "listen", "127.0.0.1:8480", "listen address (loopback by default)")
	c.Flags().StringVar(&certFile, "tls-cert", "", "TLS certificate")
	c.Flags().StringVar(&keyFile, "tls-key", "", "TLS key")
	c.Flags().BoolVar(&plaintextBehindProxy, "plaintext-behind-proxy", false, "allow non-loopback plaintext when a TLS proxy terminates in front")
	c.Flags().BoolVar(&worker, "worker", true, "run an in-process worker")
	c.Flags().StringSliceVar(&roots, "registry-root", nil, "directories projects may import registries from (default $ROLLOUTLAB_REGISTRY_ROOTS)")
	c.Flags().StringVar(&bootstrapSubject, "bootstrap-subject", "admin@localhost", "subject of the first admin principal")
	return c
}

func workerCmd(g *globals) *cobra.Command {
	return &cobra.Command{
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
			if err != nil {
				return &ExitError{ExitInfra, err}
			}
			ok, detail := p.LabStatus()
			log.Info("worker started", "lab", ok, "detail", detail, "worker", p.Cfg.Worker)
			if p.Docker != nil {
				go func() { // orphan reaper: expired leases only (§17.3 cleanup drills)
					for ctx.Err() == nil {
						if n, err := p.Docker.Reap(ctx, time.Now(), nil); err == nil && len(n) > 0 {
							log.Info("reaped orphaned labs", "labs", n)
						}
						select {
						case <-ctx.Done():
						case <-time.After(time.Minute):
						}
					}
				}()
			}
			p.Engine.Work(ctx, time.Second)
			return nil
		},
	}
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
			go p.Engine.Work(ctx, time.Second)
			s := mcpserver.New(p.App, boot.LocalPrincipal(), boot.Version)
			return s.Run(ctx, &mcp.StdioTransport{})
		},
	}
}

// ---------- remote mode ----------

type remoteClient struct {
	ctx     context.Context
	base    string
	token   string
	project string
}

func (g *globals) remote(ctx context.Context) *remoteClient {
	tok := g.token
	if tok == "" {
		tok = os.Getenv("ROLLOUTLAB_TOKEN")
	}
	return &remoteClient{ctx: ctx, base: strings.TrimRight(g.server, "/"), token: tok, project: g.project}
}

func (r *remoteClient) raw(method, path string, body any) ([]byte, error) {
	if r.project == "" {
		return nil, exitf(ExitPolicy, "--project is required in remote mode")
	}
	u, err := url.Parse(r.base + "/v1/projects/" + url.PathEscape(r.project) + path)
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
