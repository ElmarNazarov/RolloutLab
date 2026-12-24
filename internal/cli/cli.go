// Package cli implements the rolloutlab command line (§9). Exit codes (§17.1): 0 operation
// completed as expected (not universal safety), 2 policy/validation/block, 3 known failed
// condition / unsafe, 4 incomplete/inconclusive/unsupported, 5 infrastructure error,
// 130 cancelled by signal.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/rolloutlab/rolloutlab/examples"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/boot"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/integrations"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/plugins"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

const (
	ExitOK           = 0
	ExitPolicy       = 2
	ExitUnsafe       = 3
	ExitInconclusive = 4
	ExitInfra        = 5
	ExitCancelled    = 130
)

// ExitError carries a documented exit code.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string { return e.Err.Error() }

func exitf(code int, format string, a ...any) error {
	return &ExitError{Code: code, Err: fmt.Errorf(format, a...)}
}

// CodeFor maps an error to an exit code.
func CodeFor(err error) int {
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	if errors.Is(err, context.Canceled) {
		return ExitCancelled
	}
	switch domain.CodeOf(err) {
	case domain.CodeInvalidInput, domain.CodePolicyDenied, domain.CodeApprovalRequired, domain.CodeConflict, domain.CodeNotFound, domain.CodeUnauthenticated:
		return ExitPolicy
	case domain.CodeInconclusive, domain.CodeUnsupported, domain.CodeResourceLimit:
		return ExitInconclusive
	}
	return ExitInfra
}

type globals struct {
	output  string
	dataDir string
	project string
	server  string
	token   string
	// tokenFile names a file holding the remote API token (--token-file); see remoteToken.
	tokenFile string
	noLab     bool
	out       io.Writer
}

func (g *globals) json() bool { return g.output == "json" }

func (g *globals) emit(v any, text func(w io.Writer)) {
	if g.json() || text == nil {
		enc := json.NewEncoder(g.out)
		enc.SetIndent("", "  ")
		_ = enc.Encode(v)
		return
	}
	text(g.out)
}

func (g *globals) open(ctx context.Context) (*boot.Plane, context.Context, error) {
	p, err := boot.Open(ctx, boot.Config{DataDir: g.dataDir, NoLab: g.noLab})
	if p == nil {
		return nil, ctx, err
	}
	if err != nil {
		// The planner is required for everything that plans; surface it but keep read paths working.
		fmt.Fprintln(os.Stderr, "warning:", err)
	}
	return p, auth.WithPrincipal(ctx, boot.LocalPrincipal()), nil
}

// NewRoot builds the command tree.
func NewRoot(out io.Writer) *cobra.Command {
	g := &globals{out: out}
	root := &cobra.Command{
		Use:           "rolloutlab",
		Short:         "Rehearse release rollouts in an isolated lab and export evidence-qualified plans",
		Long:          "RolloutLab models a release as a state machine, searches safe rollout orders, rehearses them in a disposable local lab and exports signed, replayable plan bundles.\nIt never deploys anything and never reports UNKNOWN or INCONCLUSIVE as a pass.",
		SilenceUsage:  true,
		SilenceErrors: true,
		Version:       boot.Version,
		PersistentPreRun: func(*cobra.Command, []string) {
			cfg := boot.Config{DataDir: g.dataDir}
			cfg.FromEnv()
			releases.SetPluginResolver(plugins.Open(cfg.DataDir))
		},
	}
	pf := root.PersistentFlags()
	pf.StringVarP(&g.output, "output", "o", "text", "output format: text|json")
	pf.StringVar(&g.dataDir, "data-dir", "", "local data directory (default $ROLLOUTLAB_HOME or ~/.rolloutlab)")
	pf.StringVarP(&g.project, "project", "p", "", "project id (defaults to the registry's project or a unique match)")
	pf.StringVar(&g.server, "server", os.Getenv("ROLLOUTLAB_SERVER"), "API server URL for remote mode; only status, matrix, gate, recover-check, report, cancel, export and token use it (other commands, retry included, always use the local data dir)")
	pf.StringVar(&g.token, "token", "", "API token for remote mode (deprecated: visible in the process list; use --token-file or ROLLOUTLAB_TOKEN_FILE)")
	pf.StringVar(&g.tokenFile, "token-file", "", "file holding the API token for remote mode (default $ROLLOUTLAB_TOKEN_FILE, then $ROLLOUTLAB_TOKEN)")
	_ = pf.MarkDeprecated("token", "a token on the command line is visible to every local user in the process list; use --token-file or ROLLOUTLAB_TOKEN_FILE")
	pf.BoolVar(&g.noLab, "no-lab", false, "never use a container runtime (model-only)")
	root.AddCommand(initCmd(g), doctorCmd(g), releaseCmd(g), planCmd(g), rehearseCmd(g), approveCmd(g), statusCmd(g), matrixCmd(g),
		recoverCheckCmd(g), recoveryTrialsCmd(g), retryCmd(g), cancelCmd(g), artifactsCmd(g), exportCmd(g), inspectCmd(g), replayCmd(g), gateCmd(g), serveCmd(g), workerCmd(g), mcpCmd(g), tokenCmd(g), keysCmd(g), reportCmd(g), pluginCmd(g), dbCmd(g))
	return root
}

// dbCmd inspects and rolls back the digest-pinned metadata schema of a PostgreSQL install
// (Master §13 signed migrations, RL-NFR-20; docs/operations/upgrade.md). Upgrades happen at
// start-up of serve/worker; there is no separate upgrade command.
func dbCmd(g *globals) *cobra.Command {
	dsn := func() (string, error) {
		cfg := boot.Config{DataDir: g.dataDir}
		cfg.FromEnv()
		if err := cfg.Err(); err != nil {
			return "", &ExitError{ExitInfra, err}
		}
		if cfg.DatabaseURL == "" {
			return "", exitf(ExitPolicy, "no PostgreSQL metadata store configured (ROLLOUTLAB_DATABASE_URL or ROLLOUTLAB_DATABASE_URL_FILE); the file-backed store has no schema migrations")
		}
		return cfg.DatabaseURL, nil
	}
	status := &cobra.Command{
		Use:   "status",
		Short: "List the pinned metadata migrations, which are applied, and whether start-up would accept the database",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			d, err := dsn()
			if err != nil {
				return err
			}
			st, verr, err := storage.MigrationStatus(cmd.Context(), d)
			if err != nil {
				return &ExitError{ExitInfra, err}
			}
			res := map[string]any{"migrations": st, "accepted": verr == nil}
			if verr != nil {
				res["error"] = verr.Error()
			}
			g.emit(res, func(w io.Writer) {
				for _, m := range st {
					state := "pending"
					if m.Applied {
						state = "applied"
					}
					fmt.Fprintf(w, "%05d  %-8s  sha256:%s  %s\n", m.Version, state, m.SHA256, m.Name)
				}
			})
			if verr != nil {
				return exitf(ExitPolicy, "%v", verr)
			}
			return nil
		},
	}
	var to int64
	var yes bool
	down := &cobra.Command{
		Use:   "downgrade --to <version> --yes",
		Short: "Roll the metadata schema back to a version with the migrations' Down sections (stop every server and worker first; see docs/operations/upgrade.md)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("to") {
				return exitf(ExitPolicy, "--to <version> is required")
			}
			if !yes {
				return exitf(ExitPolicy, "downgrade changes the metadata schema: take a backup, stop every server and worker, then pass --yes")
			}
			d, err := dsn()
			if err != nil {
				return err
			}
			if err := storage.MigrateDown(cmd.Context(), d, to); err != nil {
				return err
			}
			g.emit(map[string]any{"version": to}, func(w io.Writer) { fmt.Fprintf(w, "metadata schema rolled back to %05d\n", to) })
			return nil
		},
	}
	down.Flags().Int64Var(&to, "to", 0, "target schema version")
	down.Flags().BoolVar(&yes, "yes", false, "confirm the schema change")
	c := &cobra.Command{Use: "db", Short: "Metadata schema status and rollback (PostgreSQL installs)"}
	c.AddCommand(status, down)
	return c
}

// shutdownSignals end the context of every command: Ctrl-C and SIGTERM. Kubernetes, Docker and
// systemd stop a process with SIGTERM; without it the process would die at once, and a worker would
// leave its campaign to lease expiry instead of releasing the lease and tearing down its lab
// (RL-NFR-10, specification 17.4 graceful drain).
var shutdownSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// notifyShutdown returns a context cancelled by the first shutdown signal.
func notifyShutdown(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, shutdownSignals...)
}

// Main runs the CLI and returns the process exit code.
func Main(args []string) int {
	ctx, stop := notifyShutdown(context.Background())
	defer stop()
	root := NewRoot(os.Stdout)
	root.SetArgs(args)
	if err := root.ExecuteContext(ctx); err != nil {
		code := CodeFor(err)
		if ctx.Err() != nil {
			code = ExitCancelled
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		return code
	}
	return ExitOK
}

// ---------- init / doctor ----------

func initCmd(g *globals) *cobra.Command {
	var example string
	c := &cobra.Command{
		Use:   "init [dir]",
		Short: "Create a project registry from a reference example (offline)",
		Long: "Create a project registry from one of the embedded reference projects (RL-FR-12):\n" + exampleList() +
			"The directory defaults to rolloutlab-<example>; an existing registry is never overwritten.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ex, ok := examples.Lookup(example)
			if !ok {
				return exitf(ExitPolicy, "unknown example %q (one of %s)", example, strings.Join(examples.Names(), ", "))
			}
			dir := "rolloutlab-" + ex.Name
			if len(args) == 1 {
				dir = args[0]
			}
			if _, err := os.Stat(filepath.Join(dir, releases.ProjectFileNm)); err == nil {
				return exitf(ExitPolicy, "%s already contains a registry", dir)
			}
			if err := examples.Write(ex.Name, dir); err != nil {
				if errors.Is(err, fs.ErrExist) {
					return exitf(ExitPolicy, "%s: %v (choose an empty directory)", dir, err)
				}
				return err
			}
			next := initSteps(ex, dir)
			g.emit(map[string]any{"created": dir, "example": ex.Name, "next": next}, func(w io.Writer) {
				fmt.Fprintf(w, "Created %s (%s: %s).\nNext:\n", dir, ex.Name, ex.Description)
				for _, s := range next {
					fmt.Fprintf(w, "  %s\n", s)
				}
			})
			return nil
		},
	}
	c.Flags().StringVar(&example, "example", "warehouse", "reference project: "+strings.Join(examples.Names(), "|"))
	return c
}

func exampleList() string {
	var b strings.Builder
	for _, e := range examples.Examples {
		fmt.Fprintf(&b, "  %-24s %s\n", e.Name, e.Description)
	}
	return b.String()
}

// initSteps are the commands that take a fresh example to a rehearsal: build the images the
// registry declares with a build context (plus the example's own hints), pin, inspect, rehearse.
func initSteps(ex examples.Example, dir string) []string {
	var out []string
	if reg, err := releases.LoadDir(dir); err == nil {
		for _, im := range reg.Project.Images {
			if im.Build != nil {
				out = append(out, "docker build -t "+im.Image+" "+filepath.ToSlash(filepath.Join(dir, filepath.FromSlash(im.Build.Context))))
			}
		}
	}
	for _, h := range ex.Hints {
		out = append(out, strings.ReplaceAll(h, "{dir}", filepath.ToSlash(dir)))
	}
	return append(out,
		"rolloutlab release pin --dir "+dir,
		"rolloutlab release inspect --dir "+dir+" --spec release.yaml",
		"rolloutlab rehearse --dir "+dir+" --spec release.yaml")
}

type check struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fatal  bool   `json:"fatal"`
}

func doctorCmd(g *globals) *cobra.Command {
	var dir string
	var requireLab bool
	c := &cobra.Command{
		Use:   "doctor",
		Short: "Check planner, container runtime, data dir, pinned digests and permissions",
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			var checks []check
			p, _, err := g.open(ctx)
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			checks = append(checks, check{"data-dir", true, p.Cfg.DataDir, true})
			// RL-NFR-20, RL-T-30: team installs must run on PostgreSQL; the compose smoke asserts this.
			store := "file (state.json)"
			if p.Cfg.DatabaseURL != "" {
				store = "postgres"
			}
			checks = append(checks, check{"metadata-store", true, store, false})
			checks = append(checks, check{"cas", true, p.Cfg.CASBackend(), false})
			if p.Engine.Planner.Binary == "" {
				checks = append(checks, check{"planner", false, "rolloutlab-planner not found (ROLLOUTLAB_PLANNER)", true})
			} else {
				v, err := p.Engine.Planner.Version(ctx)
				checks = append(checks, check{"planner", err == nil, strings.TrimSpace(v + errText(err)), true})
			}
			// Master §17.3: the team profile never uses a local Docker socket; the lab transport check
			// is fatal there (and with --require-lab), a warning in the personal profile.
			team := p.Cfg.Engine.Profile == lab.ProfileTeam
			checks = append(checks, check{"profile", true, p.Cfg.Engine.Profile, false})
			tr, terr := p.LabTransport()
			switch {
			case terr != nil:
				tr += ": " + terr.Error()
			case p.Docker != nil:
				if info, err := p.Docker.C.Info(ctx); err == nil {
					tr += map[bool]string{true: " (rootless engine ", false: " (rootful engine "}[info.Rootless()] + info.ServerVersion + ")"
				}
			}
			checks = append(checks, check{"lab-transport", terr == nil, tr, team || requireLab})
			ok, detail := p.LabStatus()
			checks = append(checks, check{"lab-runtime", ok, detail, requireLab})
			if dir != "" {
				reg, err := releases.LoadDir(dir)
				if err != nil {
					checks = append(checks, check{"registry", false, err.Error(), true})
				} else {
					checks = append(checks, check{"registry", true, reg.Project.ID, true})
					for _, im := range reg.Project.Images {
						pin := reg.Images[im.Ref].Digest
						if pin == "" {
							checks = append(checks, check{"pin:" + im.Ref, false, "not pinned; run `rolloutlab release pin`", false})
							continue
						}
						if p.Docker != nil {
							if ii, err := p.Docker.C.ImageInspect(ctx, im.Image); err != nil || ii.ID != pin {
								checks = append(checks, check{"pin:" + im.Ref, false, "local image does not match pinned digest " + pin, false})
								continue
							}
						}
						checks = append(checks, check{"pin:" + im.Ref, true, pin, false})
					}
				}
			}
			code := ExitOK
			for _, c := range checks {
				if !c.OK && c.Fatal {
					code = ExitInfra
				}
			}
			g.emit(map[string]any{"checks": checks, "version": boot.Version}, func(w io.Writer) {
				for _, c := range checks {
					mark := "ok  "
					if !c.OK {
						mark = "FAIL"
						if !c.Fatal {
							mark = "warn"
						}
					}
					fmt.Fprintf(w, "[%s] %-22s %s\n", mark, c.Name, c.Detail)
				}
			})
			if code != ExitOK {
				return exitf(code, "doctor found blocking problems")
			}
			return nil
		},
	}
	c.Flags().StringVar(&dir, "dir", "", "registry directory to check pins for")
	c.Flags().BoolVar(&requireLab, "require-lab", false, "fail (exit 5) when no isolated lab runtime is reachable (use for lab installs)")
	return c
}

func errText(err error) string {
	if err != nil {
		return " " + err.Error()
	}
	return ""
}

// ---------- release ----------

func releaseCmd(g *globals) *cobra.Command {
	c := &cobra.Command{Use: "release", Short: "Inspect and pin release specs"}
	var dir, spec string
	inspect := &cobra.Command{
		Use:   "inspect",
		Short: "Resolve a release spec: inputs, digests, missing inputs, approvals, inventory gaps",
		RunE: func(cmd *cobra.Command, _ []string) error {
			reg, err := releases.LoadDir(dir)
			if err != nil {
				return err
			}
			rs, ok := reg.Releases[spec]
			if !ok {
				return exitf(ExitPolicy, "%s is not listed in %s", spec, releases.ProjectFileNm)
			}
			res, missing, err := releases.Resolve(rs, reg)
			if err != nil {
				return err
			}
			inv, err := inventory.Build(reg, rs, inventory.Options{})
			if err != nil {
				return err
			}
			out := map[string]any{"project": reg.Project.ID, "release": spec, "digest": res.Digest, "inputs": res.Inputs,
				"approvables": res.Approvables, "missing": missing, "excluded": res.Excluded, "inventoryGaps": inv.Unknowns}
			g.emit(out, func(w io.Writer) {
				fmt.Fprintf(w, "Release %s (project %s)\nDigest  %s\n\nApprovals required (%d):\n", spec, reg.Project.ID, res.Digest, len(res.Approvables))
				for _, a := range res.Approvables {
					fmt.Fprintf(w, "  %-34s %-12s %s\n", a.Resource, a.Class, a.Digest)
				}
				if len(missing) > 0 {
					fmt.Fprintln(w, "\nMissing inputs (campaign will wait):")
					for _, m := range missing {
						fmt.Fprintf(w, "  %s %s: %s\n", m.Kind, m.Ref, m.Need)
					}
				}
				if len(res.Excluded) > 0 {
					fmt.Fprintln(w, "\nExcluded from verification:")
					for _, m := range res.Excluded {
						fmt.Fprintf(w, "  %s %s: %s\n", m.Kind, m.Ref, m.Need)
					}
				}
				if len(inv.Unknowns) > 0 {
					fmt.Fprintln(w, "\nInventory gaps (modeled as unknown):")
					for _, gp := range inv.Unknowns {
						b, _ := json.Marshal(gp)
						fmt.Fprintf(w, "  %s\n", b)
					}
				}
			})
			if len(missing) > 0 {
				return exitf(ExitPolicy, "%d missing inputs", len(missing))
			}
			return nil
		},
	}
	inspect.Flags().StringVar(&dir, "dir", ".", "registry directory")
	inspect.Flags().StringVar(&spec, "spec", "release.yaml", "release spec file listed in rolloutlab.yaml")
	var pinDir string
	pin := &cobra.Command{
		Use:   "pin",
		Short: "Pin every declared image to its local content digest (rolloutlab.lock.json)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			reg, err := releases.LoadDir(pinDir)
			if err != nil {
				return err
			}
			p, _, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			if p.Docker == nil {
				return exitf(ExitInfra, "no reachable container runtime to read image digests")
			}
			// Each pin records the image's VOLUME paths too: the Kubernetes lab cannot read image
			// configuration and takes them from here (RL-FR-35).
			lock := releases.Lock{Images: map[string]string{}, Volumes: map[string][]releases.PinnedVolume{}}
			for _, im := range reg.Project.Images {
				id, vols, err := p.Docker.PinImage(cmd.Context(), im.Image)
				if err != nil {
					if domain.CodeOf(err) == domain.CodeNotFound {
						return exitf(ExitPolicy, "image %s (%s) is not available locally: build it first", im.Ref, im.Image)
					}
					return exitf(ExitInfra, "image %s (%s): %v", im.Ref, im.Image, err)
				}
				lock.Images[im.Ref] = id
				lock.Volumes[im.Ref] = vols
			}
			if err := releases.WriteLock(reg.Root, lock); err != nil {
				return err
			}
			g.emit(lock, func(w io.Writer) {
				for ref, d := range lock.Images {
					fmt.Fprintf(w, "%s -> %s\n", ref, d)
				}
				fmt.Fprintf(w, "wrote %s\n", filepath.Join(reg.Root, releases.LockFileNm))
			})
			return nil
		},
	}
	pin.Flags().StringVar(&pinDir, "dir", ".", "registry directory")
	c.AddCommand(inspect, pin)
	return c
}

// ---------- campaigns (local) ----------

type runOpts struct {
	dir, spec, release, key string
	approve                 bool
	wait                    bool
	timeout                 time.Duration
}

func (o *runOpts) flags(c *cobra.Command) {
	c.Flags().StringVar(&o.dir, "dir", ".", "registry directory")
	c.Flags().StringVar(&o.spec, "spec", "", "release spec file (imports a new immutable release)")
	c.Flags().StringVar(&o.release, "release", "", "existing release id")
	c.Flags().StringVar(&o.key, "idempotency-key", "", "same key and inputs return the same campaign")
	c.Flags().BoolVar(&o.approve, "approve", false, "record your approval of every digest-bound resource of this release (you are the reviewer)")
	c.Flags().BoolVar(&o.wait, "wait", true, "run the campaign to completion in this process")
	c.Flags().DurationVar(&o.timeout, "timeout", 2*time.Hour, "local wait limit")
}

func (g *globals) startLocal(cmd *cobra.Command, o *runOpts, mode string) error {
	ctx := cmd.Context()
	p, ctx, err := g.open(ctx)
	if p == nil {
		return &ExitError{ExitInfra, err}
	}
	defer p.Close()
	project := g.project
	if o.release == "" {
		if o.spec == "" {
			return exitf(ExitPolicy, "--spec or --release is required")
		}
		reg, err := releases.LoadDir(o.dir)
		if err != nil {
			return err
		}
		if project == "" {
			project = reg.Project.ID
		}
		if err := p.EnsureLocalProject(ctx, project, reg.Root); err != nil {
			return err
		}
		rel, err := p.App.CreateRelease(ctx, project, o.spec)
		if err != nil {
			return err
		}
		o.release = rel.ID
	} else if project == "" {
		if project, err = g.findProject(ctx, p, storage.KindRelease, o.release); err != nil {
			return err
		}
	}
	c, _, err := p.App.StartCampaign(ctx, project, o.release, campaign.Options{Mode: mode, IdempotencyKey: o.key})
	if err != nil {
		return err
	}
	if c.State == domain.StateWaitingApproval && o.approve {
		for _, a := range c.PendingApproval {
			if c, err = p.App.Approve(ctx, project, c.ID, a.Resource, a.Digest, "approved via CLI --approve"); err != nil {
				return err
			}
		}
	}
	if c.State == domain.StateWaitingApproval || c.State == domain.StateWaitingInput {
		g.emit(c, func(w io.Writer) { printCampaign(w, c) })
		return exitf(ExitPolicy, "campaign %s is %s", c.ID, c.State)
	}
	return g.driveLocal(ctx, p, project, c, o)
}

// driveLocal runs a queued campaign to completion in this process (or only reports it without
// --wait) and reports its result.
func (g *globals) driveLocal(ctx context.Context, p *boot.Plane, project string, c *campaign.Campaign, o *runOpts) error {
	if !o.wait {
		g.emit(c, func(w io.Writer) { printCampaign(w, c) })
		return nil
	}
	if !g.json() {
		fmt.Fprintf(os.Stderr, "campaign %s queued; running locally (Ctrl-C cancels)\n", c.ID)
	}
	// Personal mode has no separate worker: the reaper runs next to the in-process engine so labs
	// of finished, cancelled or abandoned campaigns never outlive this process (RL-NFR-10, RL-FR-34).
	reapCtx, stopReaper := context.WithCancel(ctx)
	defer stopReaper()
	startLocalReaper(reapCtx, p)
	rctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	id := c.ID
	stopWatch := watchEvents(rctx, p, project, id, g.json())
	c, err := p.Engine.RunToCompletion(rctx, project, id)
	stopWatch()
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return cancelLocal(ctx, p, project, id)
		}
		return err
	}
	return g.report(ctx, p, c)
}

func watchEvents(ctx context.Context, p *boot.Plane, project, id string, quiet bool) func() {
	if quiet {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		var after int64
		for ctx.Err() == nil {
			evs, _ := p.Store.Events(context.WithoutCancel(ctx), project, id, after, 200)
			for _, ev := range evs {
				after = ev.Seq
				if ev.Type == "lab" {
					continue
				}
				fmt.Fprintf(os.Stderr, "  [%s] %s %s\n", ev.At.Format("15:04:05"), ev.Type, compact(ev.Data))
			}
			select {
			case <-ctx.Done():
			case <-time.After(500 * time.Millisecond):
			}
		}
	}()
	return func() { cancel(); <-done }
}

func compact(b json.RawMessage) string {
	s := string(b)
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

func (g *globals) report(ctx context.Context, p *boot.Plane, c *campaign.Campaign) error {
	res, err := p.Engine.Result(ctx, c)
	if err != nil {
		g.emit(c, func(w io.Writer) { printCampaign(w, c) })
		if c.State == domain.StateCancelled {
			return &ExitError{ExitCancelled, fmt.Errorf("campaign cancelled")}
		}
		return exitf(ExitInfra, "campaign %s ended %s without a result", c.ID, c.State)
	}
	res.State, res.Verdict = c.State, c.Verdict
	// A stored passing gate counts only for a COMPLETED TESTED_PASS campaign (RL-FR-22, RL-FR-28);
	// a blocking or advisory decision keeps its recorded exit code.
	if passed, code := policy.CampaignGate(c.State, c.Verdict, &res.Gate); res.Gate.Passed && !passed {
		res.Gate = policy.GateDecision{Passed: false, ExitCode: code, Mode: res.Gate.Mode, Outcome: "CAMPAIGN_NOT_PASSED",
			Reason: fmt.Sprintf("the stored gate passed but the campaign is %s with verdict %s", c.State, c.Verdict)}
	}
	g.emit(res, func(w io.Writer) { printCampaign(w, c); printMatrix(w, res) })
	return gateExit(res.Gate)
}

func gateExit(d policy.GateDecision) error {
	if d.ExitCode != ExitOK {
		return exitf(d.ExitCode, "gate %s: %s", d.Outcome, d.Reason)
	}
	return nil
}

func planCmd(g *globals) *cobra.Command {
	o := &runOpts{}
	c := &cobra.Command{
		Use:   "plan",
		Short: "Model-check a release and rank candidate rollout plans (no lab; verdict MODEL_ONLY at best)",
		RunE:  func(cmd *cobra.Command, _ []string) error { return g.startLocal(cmd, o, "model") },
	}
	o.flags(c)
	return c
}

func rehearseCmd(g *globals) *cobra.Command {
	o := &runOpts{}
	c := &cobra.Command{
		Use:   "rehearse",
		Short: "Plan, rehearse candidates in the isolated lab, test recovery and package evidence",
		RunE:  func(cmd *cobra.Command, _ []string) error { return g.startLocal(cmd, o, "full") },
	}
	o.flags(c)
	return c
}

func approveCmd(g *globals) *cobra.Command {
	var all bool
	var resource, digest, comment string
	c := &cobra.Command{
		Use:   "approve <campaign>",
		Short: "Approve digest-bound resources of a waiting campaign (human reviewer)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			project, c, err := g.campaign(ctx, p, args[0])
			if err != nil {
				return err
			}
			targets := []struct{ r, d string }{}
			if all {
				for _, a := range c.PendingApproval {
					targets = append(targets, struct{ r, d string }{a.Resource, a.Digest})
				}
			} else if resource != "" && digest != "" {
				targets = append(targets, struct{ r, d string }{resource, digest})
			} else {
				return exitf(ExitPolicy, "use --all or --resource with --digest")
			}
			for _, t := range targets {
				if c, err = p.App.Approve(ctx, project, c.ID, t.r, t.d, comment); err != nil {
					return err
				}
			}
			g.emit(c, func(w io.Writer) { printCampaign(w, c) })
			return nil
		},
	}
	c.Flags().BoolVar(&all, "all", false, "approve every pending resource")
	c.Flags().StringVar(&resource, "resource", "", "resource to approve")
	c.Flags().StringVar(&digest, "digest", "", "digest the approval binds to")
	c.Flags().StringVar(&comment, "comment", "", "review comment")
	return c
}

func (g *globals) findProject(ctx context.Context, p *boot.Plane, kind storage.Kind, id string) (string, error) {
	ids, err := p.Auth.ProjectsOf(ctx, auth.FromContext(ctx))
	if err != nil {
		return "", err
	}
	for _, pr := range ids {
		if _, err := p.Store.Get(ctx, kind, pr, id); err == nil {
			return pr, nil
		}
	}
	return "", domain.E(domain.CodeNotFound, "%s not found in your projects", id)
}

func (g *globals) campaign(ctx context.Context, p *boot.Plane, id string) (string, *campaign.Campaign, error) {
	project := g.project
	if project == "" {
		var err error
		if project, err = g.findProject(ctx, p, storage.KindCampaign, id); err != nil {
			return "", nil, err
		}
	}
	c, err := p.App.GetCampaign(ctx, project, id)
	return project, c, err
}

func statusCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "status <campaign>",
		Short: "Show campaign job state, verdict and gate (job state is separate from verdict)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if g.server != "" {
				var c campaign.Campaign
				if err := g.remote(cmd.Context()).get("/campaigns/"+args[0], &c); err != nil {
					return err
				}
				g.emit(c, func(w io.Writer) { printCampaign(w, &c) })
				return nil
			}
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			_, c, err := g.campaign(ctx, p, args[0])
			if err != nil {
				return err
			}
			g.emit(c, func(w io.Writer) { printCampaign(w, c) })
			return nil
		},
	}
}

func (g *globals) result(cmd *cobra.Command, id string) (*campaign.Result, func(), error) {
	if g.server != "" {
		var r campaign.Result
		return &r, func() {}, g.remote(cmd.Context()).get("/campaigns/"+id+"/results", &r)
	}
	p, ctx, err := g.open(cmd.Context())
	if p == nil {
		return nil, func() {}, &ExitError{ExitInfra, err}
	}
	project, _, err := g.campaign(ctx, p, id)
	if err != nil {
		p.Close()
		return nil, func() {}, err
	}
	r, err := p.App.Result(ctx, project, id)
	return r, func() { p.Close() }, err
}

// gateResult loads a campaign result for the gate. In local mode it also reports whether the
// forward-only exception holds (policy allowForwardOnly AND a recorded approval bound to the release
// spec digest), read from the local store. Remote results never carry that proof, so in --server mode
// forwardOK is always false and the builtin rollback floor applies (fail closed).
func (g *globals) gateResult(cmd *cobra.Command, id string) (res *campaign.Result, forwardOK bool, done func(), err error) {
	if g.server != "" {
		res, done, err = g.result(cmd, id)
		return res, false, done, err
	}
	p, ctx, err := g.open(cmd.Context())
	if p == nil {
		return nil, false, func() {}, &ExitError{ExitInfra, err}
	}
	done = func() { p.Close() }
	project, c, err := g.campaign(ctx, p, id)
	if err != nil {
		return nil, false, done, err
	}
	if res, err = p.App.Result(ctx, project, id); err != nil {
		return nil, false, done, err
	}
	if _, in, perr := p.Engine.CampaignGateInput(ctx, c, res); perr == nil {
		forwardOK = in.ForwardOnlyOK
	}
	return res, forwardOK, done, nil
}

func matrixCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "matrix <campaign>",
		Short: "Candidate × verdict × recovery matrix with coverage statement",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, done, err := g.result(cmd, args[0])
			defer done()
			if err != nil {
				return err
			}
			g.emit(res, func(w io.Writer) { printMatrix(w, res) })
			return nil
		},
	}
}

func recoverCheckCmd(g *globals) *cobra.Command {
	var checkpoint int
	var candidate string
	c := &cobra.Command{
		Use:   "recover-check <campaign>",
		Short: "Show the tested recovery verdict after N steps of the selected (or given) candidate",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, done, err := g.result(cmd, args[0])
			defer done()
			if err != nil {
				return err
			}
			if candidate == "" && res.SelectedCandidate != nil {
				candidate = *res.SelectedCandidate
			}
			for _, cr := range res.Candidates {
				if cr.ID != candidate {
					continue
				}
				for _, rv := range cr.Recovery {
					if rv.AfterSteps == checkpoint {
						g.emit(rv, func(w io.Writer) {
							fmt.Fprintf(w, "candidate %s after %d steps: %s", cr.ID, rv.AfterSteps, rv.Verdict)
							if rv.Method != "" {
								fmt.Fprintf(w, " (via %s)", rv.Method)
							}
							fmt.Fprintln(w)
							for _, t := range rv.Trials {
								b, _ := json.Marshal(t)
								fmt.Fprintf(w, "  trial %s\n", b)
							}
							if len(rv.DeclaredLoss) > 0 {
								fmt.Fprintf(w, "  declared loss: %s\n", strings.Join(rv.DeclaredLoss, ", "))
							}
						})
						switch rv.Verdict {
						case domain.RecoveryUnsafe:
							return exitf(ExitUnsafe, "recovery UNSAFE at checkpoint %d", checkpoint)
						case domain.RecoveryUnknown:
							return exitf(ExitInconclusive, "recovery UNKNOWN at checkpoint %d", checkpoint)
						}
						return nil
					}
				}
				g.emit(map[string]any{"candidate": cr.ID, "afterSteps": checkpoint, "verdict": domain.RecoveryUnknown, "reason": "checkpoint was not tested"}, func(w io.Writer) {
					fmt.Fprintf(w, "candidate %s after %d steps: UNKNOWN (checkpoint not tested in this campaign)\n", cr.ID, checkpoint)
				})
				return exitf(ExitInconclusive, "checkpoint %d not tested", checkpoint)
			}
			return exitf(ExitInconclusive, "no candidate %q in this campaign", candidate)
		},
	}
	c.Flags().IntVar(&checkpoint, "checkpoint", 0, "number of completed steps")
	c.Flags().StringVar(&candidate, "candidate", "", "candidate id (default: selected)")
	_ = c.MarkFlagRequired("checkpoint")
	return c
}

// recoveryTrialsCmd starts on-demand recovery trials for a candidate of a finished campaign
// (RL-FR-29). Locally it runs them to completion and reports each checkpoint like recover-check:
// exit 3 for an UNSAFE recovery, 4 for UNKNOWN or untested, 0 when every checkpoint was tested.
// The trial never produces a passing rollout gate.
func recoveryTrialsCmd(g *globals) *cobra.Command {
	var checkpoints []int
	var key string
	var timeout time.Duration
	c := &cobra.Command{
		Use:   "recovery-trials <campaign> <candidate>",
		Short: "Re-run a candidate of a finished campaign in the lab and test recovery at the given checkpoints",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if g.server != "" {
				var out campaign.Campaign
				body := map[string]any{"checkpoints": checkpoints}
				if err := g.remote(cmd.Context()).post("/campaigns/"+url.PathEscape(args[0])+"/candidates/"+url.PathEscape(args[1])+"/recovery-trials", body, &out); err != nil {
					return err
				}
				g.emit(out, func(w io.Writer) {
					printCampaign(w, &out)
					fmt.Fprintf(w, "follow it with: rolloutlab status %s, then rolloutlab recover-check %s --candidate %s --checkpoint N\n", out.ID, out.ID, args[1])
				})
				return nil
			}
			ctx := cmd.Context()
			p, ctx, err := g.open(ctx)
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			project, _, err := g.campaign(ctx, p, args[0])
			if err != nil {
				return err
			}
			if key != "" {
				key = "trial:" + args[0] + ":" + args[1] + ":" + key
			}
			c, _, err := p.App.StartRecoveryTrials(ctx, project, args[0], args[1], checkpoints, key)
			if err != nil {
				return err
			}
			if c.State == domain.StateWaitingApproval || c.State == domain.StateWaitingInput {
				g.emit(c, func(w io.Writer) { printCampaign(w, c) })
				return exitf(ExitPolicy, "recovery trials %s are %s", c.ID, c.State)
			}
			reapCtx, stopReaper := context.WithCancel(ctx)
			defer stopReaper()
			startLocalReaper(reapCtx, p)
			rctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			id := c.ID
			stopWatch := watchEvents(rctx, p, project, id, g.json())
			c, err = p.Engine.RunToCompletion(rctx, project, id)
			stopWatch()
			if err != nil {
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return cancelLocal(ctx, p, project, id)
				}
				return err
			}
			res, err := p.Engine.Result(ctx, c)
			if err != nil {
				return exitf(ExitInfra, "recovery trials %s ended %s without a result", c.ID, c.State)
			}
			return g.emitTrial(res, args[1])
		},
	}
	c.Flags().IntSliceVar(&checkpoints, "checkpoint", nil, "completed steps to test recovery after (repeatable; default: the candidate's default checkpoints)")
	c.Flags().StringVar(&key, "idempotency-key", "", "same key and inputs return the same trial campaign")
	c.Flags().DurationVar(&timeout, "timeout", 2*time.Hour, "local wait limit")
	return c
}

// emitTrial prints the recovery verdicts of a recovery-trials result and maps them to an exit code.
func (g *globals) emitTrial(res *campaign.Result, candidate string) error {
	var cr *campaign.CandidateResult
	for i := range res.Candidates {
		if res.Candidates[i].ID == candidate {
			cr = &res.Candidates[i]
		}
	}
	g.emit(res, func(w io.Writer) {
		fmt.Fprintf(w, "recovery trials %s of candidate %s (gate %s: never a pass)\n", res.CampaignID, candidate, res.Gate.Outcome)
		if cr == nil || len(cr.Recovery) == 0 {
			fmt.Fprintln(w, "  no checkpoint was tested")
			for _, u := range res.Coverage.Untested {
				fmt.Fprintf(w, "  untested: %s\n", u)
			}
			if cr != nil {
				for _, n := range cr.Notes {
					fmt.Fprintf(w, "  note: %s\n", n)
				}
			}
			return
		}
		for _, rv := range cr.Recovery {
			fmt.Fprintf(w, "  after %d steps: %s", rv.AfterSteps, rv.Verdict)
			if rv.Method != "" {
				fmt.Fprintf(w, " (via %s)", rv.Method)
			}
			fmt.Fprintln(w)
		}
	})
	if cr == nil || len(cr.Recovery) == 0 {
		return exitf(ExitInconclusive, "no checkpoint was tested")
	}
	worst := ExitOK
	for _, rv := range cr.Recovery {
		switch rv.Verdict {
		case domain.RecoveryUnsafe:
			worst = ExitUnsafe
		case domain.RecoveryUnknown:
			if worst == ExitOK {
				worst = ExitInconclusive
			}
		}
	}
	if worst != ExitOK {
		return exitf(worst, "recovery trials found an UNSAFE or UNKNOWN checkpoint")
	}
	return nil
}

// retryCmd re-runs a failed, budget-exhausted or INFRA_ERROR campaign as a new attempt with the same
// inputs (for example after a lost lab node returned, RL-T-29, RL-NFR-10). Terminal records stay as
// they are: the retry is a new campaign linked to the original (retryOf, attempt + 1), and
// repeating the command returns the same retry.
func retryCmd(g *globals) *cobra.Command {
	o := &runOpts{wait: true}
	c := &cobra.Command{
		Use:   "retry <campaign>",
		Short: "Retry a failed or INFRA_ERROR campaign as a new attempt with the same inputs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			project, orig, err := g.campaign(ctx, p, args[0])
			if err != nil {
				return err
			}
			nc, err := p.App.Retry(ctx, project, orig.ID)
			if err != nil {
				return err
			}
			if !g.json() {
				fmt.Fprintf(os.Stderr, "campaign %s retries %s (attempt %d)\n", nc.ID, orig.ID, nc.Attempt)
			}
			return g.driveLocal(ctx, p, project, nc, o)
		},
	}
	c.Flags().BoolVar(&o.wait, "wait", true, "run the retry to completion in this process")
	c.Flags().DurationVar(&o.timeout, "timeout", 2*time.Hour, "local wait limit")
	return c
}

func cancelCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <campaign>",
		Short: "Cancel a campaign (idempotent; lab resources are reaped)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if g.server != "" {
				var c campaign.Campaign
				if err := g.remote(cmd.Context()).post("/campaigns/"+args[0]+"/cancel", nil, &c); err != nil {
					return err
				}
				g.emit(c, func(w io.Writer) { printCampaign(w, &c) })
				return nil
			}
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			project, c, err := g.campaign(ctx, p, args[0])
			if err != nil {
				return err
			}
			if c, err = p.App.Cancel(ctx, project, c.ID); err != nil {
				return err
			}
			g.emit(c, func(w io.Writer) { printCampaign(w, c) })
			return nil
		},
	}
}

// artifactsCmd deletes a finished campaign's evidence or places a legal hold on it (RL-FR-34).
func artifactsCmd(g *globals) *cobra.Command {
	root := &cobra.Command{Use: "artifacts", Short: "Delete a finished campaign's evidence, or hold it (project owners)"}
	var reason string
	run := func(op string, hold bool) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, args []string) error {
			id := url.PathEscape(args[0])
			if g.server != "" {
				var b []byte
				var err error
				if op == "delete" {
					b, err = g.remote(cmd.Context()).raw("POST", "/campaigns/"+id+"/artifacts:delete", map[string]any{"reason": reason})
				} else {
					b, err = g.remote(cmd.Context()).raw("PUT", "/campaigns/"+id+"/legal-hold", map[string]any{"hold": hold, "reason": reason})
				}
				if err != nil {
					return err
				}
				var c campaign.Campaign
				if err := json.Unmarshal(b, &c); err != nil {
					return err
				}
				g.emit(c, func(w io.Writer) { printArtifacts(w, &c) })
				return nil
			}
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			project, c, err := g.campaign(ctx, p, args[0])
			if err != nil {
				return err
			}
			if op == "delete" {
				c, err = p.App.DeleteArtifacts(ctx, project, c.ID, reason)
			} else {
				c, err = p.App.SetLegalHold(ctx, project, c.ID, hold, reason)
			}
			if err != nil {
				return err
			}
			g.emit(c, func(w io.Writer) { printArtifacts(w, c) })
			return nil
		}
	}
	mk := func(use, short, op string, hold bool) *cobra.Command {
		c := &cobra.Command{Use: use + " <campaign>", Short: short, Args: cobra.ExactArgs(1), RunE: run(op, hold)}
		c.Flags().StringVar(&reason, "reason", "", "why (required, audited)")
		return c
	}
	root.AddCommand(
		mk("delete", "Delete the result, lab traces, bundles, evidence records and event data; metadata and audit stay", "delete", false),
		mk("hold", "Place a legal hold: blocks deletion and the retention sweep", "hold", true),
		mk("release", "Release a legal hold", "hold", false))
	return root
}

func printArtifacts(w io.Writer, c *campaign.Campaign) {
	printCampaign(w, c)
	switch {
	case c.ArtifactsDeleted != nil:
		fmt.Fprintf(w, "artifacts deleted %s by %s: %s\n", c.ArtifactsDeleted.At.Format(time.RFC3339), c.ArtifactsDeleted.By, c.ArtifactsDeleted.Reason)
		if n := len(c.ArtifactsDeleted.Pending); n > 0 {
			fmt.Fprintf(w, "  %d blobs still pending removal (retried by the retention sweep)\n", n)
		}
	case c.LegalHold != nil:
		fmt.Fprintf(w, "legal hold since %s by %s: %s\n", c.LegalHold.At.Format(time.RFC3339), c.LegalHold.By, c.LegalHold.Reason)
	default:
		fmt.Fprintln(w, "no legal hold")
	}
}

func exportCmd(g *globals) *cobra.Command {
	var out string
	c := &cobra.Command{
		Use:   "export <campaign>",
		Short: "Write the signed plan bundle of a campaign to a zip file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var data []byte
			var name string
			if g.server != "" {
				rc := g.remote(cmd.Context())
				var c campaign.Campaign
				if err := rc.get("/campaigns/"+args[0], &c); err != nil {
					return err
				}
				if c.BundleID == "" {
					return exitf(ExitInconclusive, "campaign %s has no bundle (state %s)", c.ID, c.State)
				}
				b, err := rc.raw("GET", "/bundles/"+c.BundleID+"/download", nil)
				if err != nil {
					return err
				}
				data, name = b, c.BundleID
			} else {
				p, ctx, err := g.open(cmd.Context())
				if p == nil {
					return &ExitError{ExitInfra, err}
				}
				defer p.Close()
				project, c, err := g.campaign(ctx, p, args[0])
				if err != nil {
					return err
				}
				if c.BundleID == "" {
					return exitf(ExitInconclusive, "campaign %s has no bundle (state %s)", c.ID, c.State)
				}
				_, b, err := p.App.GetBundle(ctx, project, c.BundleID, true)
				if err != nil {
					return err
				}
				data, name = b, c.BundleID
			}
			if out == "" {
				out = name + ".zip"
			}
			if err := os.WriteFile(out, data, 0o644); err != nil {
				return err
			}
			g.emit(map[string]any{"file": out, "bytes": len(data), "sha256": domain.SHA256(data)}, func(w io.Writer) {
				fmt.Fprintf(w, "wrote %s (%d bytes, %s)\n", out, len(data), domain.SHA256(data))
			})
			return nil
		},
	}
	c.Flags().StringVarP(&out, "file", "f", "", "output file (default <bundle-id>.zip)")
	return c
}

func readBundle(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if st.Size() > bundle.MaxBundleBytes {
		return nil, exitf(ExitPolicy, "bundle larger than %d bytes", bundle.MaxBundleBytes)
	}
	return os.ReadFile(path)
}

func (g *globals) trusted(ctx context.Context) []string {
	p, _, _ := g.open(ctx)
	if p == nil {
		return nil
	}
	defer p.Close()
	keys := append([]string{}, p.Cfg.TrustedKeys...)
	return append(keys, p.Engine.Signer.VerifyKeyIDs()...)
}

func inspectCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "inspect <bundle.zip>",
		Short: "Verify a bundle's checksums, signature, expiry and safety without executing anything",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := readBundle(args[0])
			if err != nil {
				return err
			}
			rep := bundle.Inspect(b, g.trusted(cmd.Context()), domain.Now())
			g.emit(rep, func(w io.Writer) {
				fmt.Fprintf(w, "valid: %v  trusted: %v  key: %s\n", rep.Valid, rep.Trusted, rep.KeyID)
				if rep.Manifest != nil {
					fmt.Fprintf(w, "project %s  spec %s  verdict %s  candidate %s\n", rep.Manifest.Project, rep.Manifest.ReleaseSpecDigest, rep.Manifest.Verdict, rep.Manifest.CandidateID)
				}
				for _, pr := range rep.Problems {
					fmt.Fprintf(w, "  problem: %s\n", pr)
				}
			})
			if !rep.Valid {
				return exitf(ExitPolicy, "bundle is not valid")
			}
			if !rep.Trusted {
				return exitf(ExitPolicy, "bundle signing key is not trusted")
			}
			return nil
		},
	}
}

func replayCmd(g *globals) *cobra.Command {
	var approve bool
	c := &cobra.Command{
		Use:   "replay <bundle.zip>",
		Short: "Freshly re-run a trusted bundle from its own inputs (no model) and compare",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			b, err := readBundle(args[0])
			if err != nil {
				return err
			}
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			rep := bundle.Inspect(b, nil, domain.Now())
			if rep.Manifest == nil {
				return exitf(ExitPolicy, "not a RolloutLab bundle: %v", rep.Problems)
			}
			project := g.project
			if project == "" {
				project = rep.Manifest.Project
			}
			if err := p.EnsureLocalProject(ctx, project, filepath.Join(p.Cfg.DataDir, "replay-registries", project)); err != nil && domain.CodeOf(err) != domain.CodeConflict {
				_ = os.MkdirAll(filepath.Join(p.Cfg.DataDir, "replay-registries", project), 0o700)
				if err := p.EnsureLocalProject(ctx, project, filepath.Join(p.Cfg.DataDir, "replay-registries", project)); err != nil {
					return err
				}
			}
			c, _, err := p.App.Replay(ctx, project, b)
			if err != nil {
				return err
			}
			if c.State == domain.StateWaitingApproval && approve {
				for _, a := range c.PendingApproval {
					if c, err = p.App.Approve(ctx, project, c.ID, a.Resource, a.Digest, "replay approved via CLI"); err != nil {
						return err
					}
				}
			}
			if c.State == domain.StateWaitingApproval || c.State == domain.StateWaitingInput {
				g.emit(c, func(w io.Writer) { printCampaign(w, c) })
				return exitf(ExitPolicy, "replay campaign %s is %s", c.ID, c.State)
			}
			stop := watchEvents(ctx, p, project, c.ID, g.json())
			c, err = p.Engine.RunToCompletion(ctx, project, c.ID)
			stop()
			if err != nil {
				return err
			}
			res, err := p.Engine.Result(ctx, c)
			if err != nil {
				return exitf(ExitInfra, "replay ended %s without result", c.State)
			}
			g.emit(res, func(w io.Writer) {
				printCampaign(w, c)
				if res.Replay != nil {
					fmt.Fprintf(w, "replay matches: %v (ir %v, plan %v, verdict %v)\n", res.Replay.Matches, res.Replay.IRDigestMatch, res.Replay.PlanMatch, res.Replay.VerdictMatch)
					for _, d := range res.Replay.Differences {
						fmt.Fprintf(w, "  difference: %s\n", d)
					}
				}
			})
			if res.Replay == nil || !res.Replay.Matches {
				return exitf(ExitInconclusive, "replay does not match the bundle")
			}
			return gateExit(res.Gate)
		},
	}
	c.Flags().BoolVar(&approve, "approve", false, "approve the bundle's digest-bound inputs as reviewer")
	return c
}

// gateEvidence is what the CLI gate decides on. Stored is the gate the engine computed when the
// campaign finished, with the campaign's own (project) policy; when it is nil or incomplete the
// gate fails closed with NO_GATE_DECISION (never a fallback to builtin rules).
type gateEvidence struct {
	SignatureValid bool
	ScopeProblem   string // non-empty: the evidence is not bound to the release under review
	Verdict        domain.Verdict
	Recovery       []domain.RecoveryVerdict
	Stored         *policy.GateDecision
	// ForwardOnlyOK is true only when the campaign's policy sets recovery.allowForwardOnly AND a human
	// approval of forward-only risk is recorded for exactly this release spec digest. It is read from
	// the local store (campaign.Engine.CampaignGateInput), never from a flag, a bundle or a server reply.
	ForwardOnlyOK bool
}

// outcomeExit maps a gate outcome to its documented exit code (used when a stored decision was
// recorded in advisory mode, whose exit code is always 0).
func outcomeExit(outcome string) int {
	switch outcome {
	case "INVALID_EVIDENCE", "INVALID_POLICY":
		return ExitPolicy
	case string(domain.VerdictModelUnsafe), string(domain.VerdictObservedUnsafe), "RECOVERY_UNSAFE":
		return ExitUnsafe
	case string(domain.VerdictInfraError):
		return ExitInfra
	default:
		return ExitInconclusive
	}
}

// decideGate is the CLI gate (RL-FR-28). It is never weaker than the stored gate computed with the
// campaign's policy, and it applies the builtin policy as a floor that no registry policy and no CLI
// input can relax: the verdict must be TESTED_PASS, an UNSAFE or UNKNOWN recovery experiment never
// passes, and a passing rollback experiment is required (builtin recovery.requireRollbackTested). The
// registry policy is author input, so a policy with requireRollbackTested:false does not waive that
// floor. Only a recorded, digest-bound forward-only approval under a policy that sets allowForwardOnly
// (ev.ForwardOnlyOK) waives the rollback requirement (RL-FR-22, §8.4); it never waives UNSAFE/UNKNOWN.
func decideGate(mode string, ev gateEvidence) policy.GateDecision {
	pol := policy.Builtin()
	if mode != "strict" && mode != "advisory" {
		return policy.GateDecision{Mode: mode, ExitCode: ExitPolicy, Outcome: "INVALID_POLICY", Reason: "gate --policy must be strict or advisory"}
	}
	pol.Gate.Mode = mode
	fail := func(code int, outcome, reason string) policy.GateDecision {
		d := policy.GateDecision{Mode: mode, ExitCode: code, Outcome: outcome, Reason: reason}
		if mode == "advisory" {
			d.ExitCode, d.Outcome = ExitOK, "ADVISORY_"+outcome
		}
		return d
	}
	if !ev.SignatureValid {
		return fail(ExitPolicy, "INVALID_EVIDENCE", "bundle signature is invalid, untrusted or the evidence is unreadable")
	}
	if ev.ScopeProblem != "" {
		return fail(ExitPolicy, "INVALID_EVIDENCE", ev.ScopeProblem)
	}
	in := policy.GateInput{Verdict: ev.Verdict, Recovery: ev.Recovery, ForwardOnlyOK: ev.ForwardOnlyOK, SignatureValid: true, ScopeMatches: true}
	stored := policy.GateDecision{} // no recorded gate: fails closed below (NO_GATE_DECISION), never builtin rules
	if ev.Stored != nil {
		stored = *ev.Stored
	}
	// Floor: the builtin recovery rules (rollback tested; UNSAFE and UNKNOWN block). The forward-only
	// waiver applies only with a recorded approval; stricter campaign rules (e.g. restore) come from
	// the stored decision.
	floor := pol
	floor.Recovery.AllowForwardOnly = ev.ForwardOnlyOK
	t := true
	floor.Gate.UnknownIsFailure = &t
	d := floor.Decide(in)
	if !d.Passed {
		return d
	}
	st := stored.FailClosed() // an incomplete stored decision blocks (NO_GATE_DECISION)
	if st.Mode != "strict" && st.Mode != "advisory" {
		return fail(ExitInconclusive, "NO_GATE_DECISION", fmt.Sprintf("the recorded gate decision has an unknown mode %q", st.Mode))
	}
	// policy.Decide reports Passed=true only when every check of the campaign policy passed, also in
	// advisory mode (advisory failures are ADVISORY_* with Passed=false), so a consistent stored pass
	// in either mode is a pass of the campaign policy.
	if st.Passed && st.ExitCode == ExitOK && st.Outcome == "TESTED_PASS" {
		return d
	}
	outcome := strings.TrimPrefix(st.Outcome, "ADVISORY_")
	if outcome == "TESTED_PASS" {
		return fail(ExitInconclusive, "NO_GATE_DECISION", "the recorded gate decision is inconsistent (TESTED_PASS without passed=true and exit 0)")
	}
	code := st.ExitCode
	if code == ExitOK {
		code = outcomeExit(outcome)
	}
	reason := st.Reason
	if reason == "" {
		reason = "blocked by the campaign policy"
	}
	return fail(code, outcome, "campaign policy: "+reason)
}

func gateCmd(g *globals) *cobra.Command {
	var mode, bundlePath, expectDigest string
	var forwardOnly bool
	c := &cobra.Command{
		Use:   "gate [campaign]",
		Short: "Deterministic CI gate: exit 0 only for a tested pass that satisfies the policy",
		Long: "Decides from a campaign result or a signed bundle, using the gate the engine recorded with the campaign's policy.\n" +
			"UNKNOWN, INCONCLUSIVE, MODEL_ONLY, NO_TESTED_PLAN and UNSAFE/UNKNOWN recovery never pass. Forward-only risk is\n" +
			"accepted only when approved inside RolloutLab under policy, never by a CLI flag; the builtin rollback-tested\n" +
			"floor applies whatever the registry policy says, and only a recorded forward-only approval in the local data\n" +
			"dir waives it (never in --bundle or --server mode).\n" +
			"--bundle requires --expect-spec-digest (and checks --project when given).\n" +
			"Exit codes: 0 pass, 2 invalid evidence/policy, 3 unsafe, 4 inconclusive/untested, 5 infrastructure error.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if forwardOnly {
				return exitf(ExitPolicy, "--forward-only-approved was removed: forward-only risk must be approved in RolloutLab under policy (allowForwardOnly), not by a CLI flag")
			}
			ev := gateEvidence{SignatureValid: true}
			var subject string
			if bundlePath != "" {
				b, err := readBundle(bundlePath)
				if err != nil {
					return err
				}
				rep := bundle.Inspect(b, g.trusted(cmd.Context()), domain.Now())
				ev.SignatureValid = rep.Valid && rep.Trusted && rep.Manifest != nil
				if rep.Manifest != nil {
					m := rep.Manifest
					ev.Verdict = domain.Verdict(m.Verdict)
					for _, r := range m.Recovery {
						ev.Recovery = append(ev.Recovery, domain.RecoveryVerdict(r.Verdict))
					}
					switch {
					case expectDigest == "":
						ev.ScopeProblem = "--expect-spec-digest is required with --bundle: a bundle must be bound to the release under review"
					case expectDigest != m.ReleaseSpecDigest:
						ev.ScopeProblem = "bundle release spec digest does not match the release under review"
					case g.project != "" && g.project != m.Project:
						ev.ScopeProblem = fmt.Sprintf("bundle project %q does not match --project %q", m.Project, g.project)
					}
					// result.json is covered by the signed manifest's file digests. A bundle without it
					// carries no recorded gate and fails closed (NO_GATE_DECISION).
					ev.Stored = &policy.GateDecision{}
					if rb, ok := rep.Files["result.json"]; ok {
						var res struct {
							Verdict domain.Verdict       `json:"verdict"`
							Gate    *policy.GateDecision `json:"gate"`
						}
						if err := json.Unmarshal(rb, &res); err != nil || res.Gate == nil || res.Verdict != ev.Verdict {
							ev.Stored = &policy.GateDecision{} // unreadable or inconsistent: never a pass
						} else {
							ev.Stored = res.Gate
						}
					}
					subject = m.BundleID
				}
			} else {
				if len(args) != 1 {
					return exitf(ExitPolicy, "give a campaign id or --bundle")
				}
				res, forwardOK, done, err := g.gateResult(cmd, args[0])
				defer done()
				if err != nil {
					return err
				}
				ev.ForwardOnlyOK = forwardOK
				ev.Verdict = res.Verdict
				if expectDigest != "" && expectDigest != res.Digests["releaseSpec"] {
					ev.ScopeProblem = "campaign release spec digest does not match the release under review"
				}
				if res.SelectedCandidate != nil {
					for _, cr := range res.Candidates {
						if cr.ID == *res.SelectedCandidate {
							for _, rv := range cr.Recovery {
								ev.Recovery = append(ev.Recovery, rv.Verdict)
							}
						}
					}
				}
				st := res.Gate
				ev.Stored = &st
				subject = res.CampaignID
			}
			d := decideGate(mode, ev)
			g.emit(map[string]any{"subject": subject, "verdict": ev.Verdict, "decision": d}, func(w io.Writer) {
				state := "BLOCK"
				if d.Passed {
					state = "PASS"
				}
				fmt.Fprintf(w, "gate %s (%s): %s — verdict %s, outcome %s\n%s\n", state, d.Mode, subject, ev.Verdict, d.Outcome, d.Reason)
			})
			return gateExit(d)
		},
	}
	c.Flags().StringVar(&mode, "policy", "strict", "strict|advisory (advisory never blocks and never reports pass)")
	c.Flags().StringVar(&bundlePath, "bundle", "", "decide from a signed bundle instead of a campaign (requires --expect-spec-digest)")
	c.Flags().StringVar(&expectDigest, "expect-spec-digest", "", "require evidence for exactly this release spec digest")
	c.Flags().BoolVar(&forwardOnly, "forward-only-approved", false, "removed: forward-only must be approved in RolloutLab under policy")
	_ = c.Flags().MarkHidden("forward-only-approved")
	return c
}

// emitRotated prints a rotated token once, with what happens to the old one (RL-FR-01).
func (g *globals) emitRotated(tok any, old string, grace time.Duration) {
	note := "the old token " + old + " is revoked"
	if grace > 0 {
		note = "the old token " + old + " keeps working for " + grace.String()
	}
	g.emit(map[string]any{"token": tok, "rotated": old, "graceSeconds": int(grace.Seconds()), "note": note}, func(w io.Writer) {
		fmt.Fprintf(w, "%v\n(%s; store the new token in your CI secret manager; it is not shown again)\n", tok, note)
	})
}

func tokenCmd(g *globals) *cobra.Command {
	var name string
	var scopes []string
	var ttl time.Duration
	var user bool
	var grace time.Duration
	const usage = "usage: rolloutlab token create|list|revoke|rotate --project p [principal-id]  |  token list|revoke --user [principal-id]"
	c := &cobra.Command{
		Use:   "token create|list|revoke|rotate [principal-id]",
		Short: "Create (shown once), list, revoke or rotate project-bound service tokens for CI, or (--user) list and revoke user tokens such as the bootstrap admin token (local data dir, or the server with --server)",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			sub := args[0]
			if user {
				return g.userTokens(cmd.Context(), args)
			}
			switch {
			case sub == "create" || sub == "list":
				if len(args) != 1 {
					return exitf(ExitPolicy, "%s", usage)
				}
			case sub == "revoke" || sub == "rotate":
				if len(args) != 2 || strings.TrimSpace(args[1]) == "" {
					return exitf(ExitPolicy, "usage: rolloutlab token %s --project p <principal-id>", sub)
				}
			default:
				return exitf(ExitPolicy, "%s", usage)
			}
			if g.project == "" {
				return exitf(ExitPolicy, "--project is required")
			}
			if g.server != "" {
				// Remote mode (RL-FR-28): tokens live in the server's store and are managed by a
				// project admin through /v1/projects/{p}/tokens.
				rc := g.remote(cmd.Context())
				switch sub {
				case "create":
					var out map[string]any
					body := map[string]any{"name": name, "scopes": scopes, "ttlSeconds": int(ttl.Seconds())}
					if err := rc.post("/tokens", body, &out); err != nil {
						return err
					}
					g.emit(out, func(w io.Writer) {
						fmt.Fprintf(w, "%v\n(store it in your CI secret manager; it is not shown again)\n", out["token"])
					})
				case "list":
					var out struct {
						Items []auth.Principal `json:"items"`
					}
					if err := rc.get("/tokens", &out); err != nil {
						return err
					}
					g.emitTokens(out.Items)
				case "revoke":
					if _, err := rc.raw("DELETE", "/tokens/"+url.PathEscape(args[1]), nil); err != nil {
						return err
					}
					g.emitRevoked(args[1])
				case "rotate":
					var out map[string]any
					if err := rc.post("/tokens/"+url.PathEscape(args[1])+"/rotate", map[string]any{"graceSeconds": int(grace.Seconds())}, &out); err != nil {
						return err
					}
					g.emitRotated(out["token"], args[1], grace)
				}
				return nil
			}
			p, ctx, err := g.open(cmd.Context())
			if p == nil {
				return &ExitError{ExitInfra, err}
			}
			defer p.Close()
			switch sub {
			case "create":
				tok, sp, err := p.App.CreateServiceToken(ctx, g.project, name, scopes, ttl)
				if err != nil {
					return err
				}
				g.emit(map[string]any{"token": tok, "principal": sp}, func(w io.Writer) {
					fmt.Fprintf(w, "%s\n(store it in your CI secret manager; it is not shown again)\n", tok)
				})
			case "list":
				items, err := p.App.ListServiceTokens(ctx, g.project)
				if err != nil {
					return err
				}
				g.emitTokens(items)
			case "revoke":
				if err := p.App.RevokeServiceToken(ctx, g.project, args[1]); err != nil {
					return err
				}
				g.emitRevoked(args[1])
			case "rotate":
				tok, _, err := p.App.RotateServiceToken(ctx, g.project, args[1], grace)
				if err != nil {
					return err
				}
				g.emitRotated(tok, args[1], grace)
			}
			return nil
		},
	}
	c.Flags().DurationVar(&grace, "grace", 0, "rotate: how long the old token keeps working (0: revoked at once; at most 168h)")
	c.Flags().StringVar(&name, "name", "ci", "token name (create)")
	c.Flags().StringSliceVar(&scopes, "scope", []string{"read", "start"}, "scopes: read,start,webhook (create)")
	c.Flags().DurationVar(&ttl, "ttl", 30*24*time.Hour, "lifetime (create)")
	c.Flags().BoolVar(&user, "user", false, "manage user (global) tokens instead of project service tokens (list, revoke)")
	return c
}

// userTokens lists or revokes user (global) tokens (RL-FR-01): a user manages its own tokens, an
// installation admin (the bootstrap principal, or the local OS user on the data dir) any user
// token. User tokens are not issued here; the bootstrap token is rotated by the server on restart.
func (g *globals) userTokens(ctx context.Context, args []string) error {
	sub := args[0]
	switch {
	case sub == "list" && len(args) == 1:
	case sub == "revoke" && len(args) == 2 && strings.TrimSpace(args[1]) != "":
	default:
		return exitf(ExitPolicy, "usage: rolloutlab token list --user  |  token revoke --user <principal-id>")
	}
	if g.server != "" {
		rc := g.remote(ctx)
		if sub == "list" {
			b, err := rc.rawV1("GET", "/tokens", nil)
			if err != nil {
				return err
			}
			var out struct {
				Items []auth.Principal `json:"items"`
			}
			if err := json.Unmarshal(b, &out); err != nil {
				return err
			}
			g.emitTokens(out.Items)
			return nil
		}
		if _, err := rc.rawV1("DELETE", "/tokens/"+url.PathEscape(args[1]), nil); err != nil {
			return err
		}
		g.emitUserRevoked(args[1])
		return nil
	}
	p, ctx, err := g.open(ctx)
	if p == nil {
		return &ExitError{ExitInfra, err}
	}
	defer p.Close()
	if sub == "list" {
		items, err := p.App.ListUserTokens(ctx)
		if err != nil {
			return err
		}
		g.emitTokens(items)
		return nil
	}
	if err := p.App.RevokeUserToken(ctx, args[1]); err != nil {
		return err
	}
	g.emitUserRevoked(args[1])
	return nil
}

func (g *globals) emitUserRevoked(id string) {
	g.emit(map[string]any{"principal": id, "revoked": true}, func(w io.Writer) {
		fmt.Fprintf(w, "user token %s revoked\n", id)
	})
}

// emitTokens prints service principals. auth.Principal carries no token material, so the list
// never shows a secret (RL-FR-01).
func (g *globals) emitTokens(items []auth.Principal) {
	if items == nil {
		items = []auth.Principal{}
	}
	g.emit(items, func(w io.Writer) {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "ID\tNAME\tSCOPES\tREVOKED\tEXPIRES")
		for _, sp := range items {
			exp := "-"
			if sp.ExpiresAt != nil {
				exp = sp.ExpiresAt.UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%s\n", sp.ID, sp.Name, strings.Join(sp.Scopes, ","), sp.Revoked, exp)
		}
		_ = tw.Flush()
	})
}

func (g *globals) emitRevoked(id string) {
	g.emit(map[string]any{"principal": id, "revoked": true}, func(w io.Writer) {
		fmt.Fprintf(w, "service token %s revoked\n", id)
	})
}

// pluginCmd manages administrator-installed extensions (RL-FR-33). There is no remote install,
// no download and no issue- or message-triggered installation: the operator points at a local
// directory they reviewed.
func pluginCmd(g *globals) *cobra.Command {
	c := &cobra.Command{Use: "plugin", Short: "Verify, install and list declarative plugins (local administrator only)"}
	printCases := func(w io.Writer, res []plugins.CaseResult) {
		for _, r := range res {
			mark := "ok  "
			if !r.Pass {
				mark = "FAIL"
			}
			fmt.Fprintf(w, "[%s] %-10s %-9s %-26s %s\n", mark, r.Adapter, r.Kind, r.Case, r.Detail)
		}
	}
	verify := &cobra.Command{
		Use: "verify <dir>", Short: "Run the plugin contract suite without installing", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			p, err := plugins.Load(args[0])
			if err != nil {
				return err
			}
			res, ok := plugins.Conformance(p)
			g.emit(map[string]any{"name": p.Manifest.Name, "version": p.Manifest.Version, "digest": p.Digest, "pass": ok, "cases": res}, func(w io.Writer) {
				fmt.Fprintf(w, "%s@%s %s\n", p.Manifest.Name, p.Manifest.Version, p.Digest)
				printCases(w, res)
			})
			if !ok {
				return exitf(ExitPolicy, "contract suite failed")
			}
			return nil
		},
	}
	var allowCap bool
	install := &cobra.Command{
		Use: "install <dir>", Short: "Install a reviewed plugin directory into the local data dir", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := boot.Config{DataDir: g.dataDir}
			cfg.FromEnv()
			e, res, err := plugins.Open(cfg.DataDir).Install(args[0], plugins.InstallOptions{By: boot.LocalPrincipal().ID, AllowCapabilityChange: allowCap})
			if err != nil {
				printCases(os.Stderr, res)
				return err
			}
			g.emit(e, func(w io.Writer) {
				fmt.Fprintf(w, "installed %s@%s\n  digest %s\n  kinds  %s\nActivate per project in rolloutlab.yaml:\n  plugins:\n    - {name: %s, version: %s, digest: \"%s\"}\n",
					e.Name, e.Version, e.Digest, strings.Join(e.Kinds, ", "), e.Name, e.Version, e.Digest)
			})
			return nil
		},
	}
	install.Flags().BoolVar(&allowCap, "allow-capability-change", false, "accept an update that changes capabilities or recipe kinds")
	list := &cobra.Command{
		Use: "list", Short: "List installed plugins", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			cfg := boot.Config{DataDir: g.dataDir}
			cfg.FromEnv()
			es, err := plugins.Open(cfg.DataDir).List()
			if err != nil {
				return err
			}
			g.emit(map[string]any{"items": es}, func(w io.Writer) {
				for _, e := range es {
					fmt.Fprintf(w, "%s@%s  %s  kinds=%s  license=%s\n", e.Name, e.Version, e.Digest, strings.Join(e.Kinds, ","), e.License)
				}
			})
			return nil
		},
	}
	c.AddCommand(verify, install, list)
	return c
}

// ---------- printing ----------

func printCampaign(w io.Writer, c *campaign.Campaign) {
	fmt.Fprintf(w, "Campaign %s  project %s  release %s\n", c.ID, c.Project, c.Release)
	fmt.Fprintf(w, "  state   %s (attempt %d, mode %s)\n  verdict %s\n", c.State, c.Attempt, c.Mode, c.Verdict)
	if c.Summary != nil {
		fmt.Fprintf(w, "  gate    %s exit=%d %s\n", c.Summary.Gate.Outcome, c.Summary.Gate.ExitCode, c.Summary.Gate.Reason)
		if c.Summary.SelectedCandidate != "" {
			fmt.Fprintf(w, "  selected candidate %s\n", c.Summary.SelectedCandidate)
		}
	}
	if c.Error != nil {
		fmt.Fprintf(w, "  error   %s: %s\n", c.Error.Code, c.Error.Message)
	}
	if len(c.PendingApproval) > 0 {
		fmt.Fprintf(w, "  waiting for approval of %d resources (rolloutlab approve %s --all):\n", len(c.PendingApproval), c.ID)
		for _, a := range c.PendingApproval {
			fmt.Fprintf(w, "    %-34s %s\n", a.Resource, a.Digest)
		}
	}
	for _, m := range c.WaitingFor {
		fmt.Fprintf(w, "  waiting for %s %s: %s\n", m.Kind, m.Ref, m.Need)
	}
	if c.BundleID != "" {
		fmt.Fprintf(w, "  bundle  %s (rolloutlab export %s)\n", c.BundleID, c.ID)
	}
}

func printMatrix(w io.Writer, r *campaign.Result) {
	fmt.Fprintf(w, "\nVerdict %s   negative control %s\n", r.Verdict, r.NegativeControl)
	tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "CANDIDATE\tORIGIN\tMODEL\tLAB\tRECOVERY\tACTIONS")
	cands := append([]campaign.CandidateResult{}, r.Candidates...)
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Origin != cands[j].Origin {
			return cands[i].Origin == "model"
		}
		return cands[i].Rank < cands[j].Rank
	})
	for _, c := range cands {
		var rec []string
		for _, rv := range c.Recovery {
			rec = append(rec, fmt.Sprintf("@%d:%s", rv.AfterSteps, rv.Verdict))
		}
		mark := ""
		if r.SelectedCandidate != nil && *r.SelectedCandidate == c.ID {
			mark = " *"
		}
		fmt.Fprintf(tw, "%s%s\t%s\t%s\t%s\t%s\t%s\n", c.ID, mark, c.Origin, c.ModelVerdict, orDash(c.LabVerdict), orDash(strings.Join(rec, " ")), strings.Join(c.Actions, " → "))
	}
	tw.Flush()
	for _, c := range r.Candidates {
		for _, n := range c.Notes {
			fmt.Fprintf(w, "  %s: %s\n", c.ID, n)
		}
	}
	fmt.Fprintf(w, "\nCoverage: %s\n", r.Coverage.Statement)
	for _, u := range r.Coverage.Untested {
		fmt.Fprintf(w, "  untested: %s\n", u)
	}
	for _, x := range r.Coverage.Excluded {
		fmt.Fprintf(w, "  excluded: %s %s (%s)\n", x.Kind, x.Ref, x.Need)
	}
	fmt.Fprintf(w, "Gate (%s): %s exit=%d\n", r.Gate.Mode, r.Gate.Outcome, r.Gate.ExitCode)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

func reportCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "report <campaign>",
		Short: "Render the CI review comment (Markdown) with exact digests; posting it is up to your CI job",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			res, done, err := g.result(cmd, args[0])
			defer done()
			if err != nil {
				return err
			}
			fmt.Fprint(g.out, integrations.MarkdownReport(res))
			return nil
		},
	}
}

// localReapTimeout bounds the reap pass a cancelled local campaign runs before the CLI exits.
const localReapTimeout = 2 * time.Minute

// startLocalReaper and reapLocalOnce are the lab-reaper hooks of a local (personal mode) campaign.
// They are variables so unit tests, which have no container runtime, can observe them.
var (
	startLocalReaper = func(ctx context.Context, p *boot.Plane) { startReaper(ctx, p, logger()) }
	reapLocalOnce    = reapLabsOnce
)

// reapLabsOnce runs one reaper pass with the campaign store as ownership oracle (RL-NFR-10). The
// store snapshot is taken after the runtime listed its lab objects, as lab.Reaper requires.
func reapLabsOnce(ctx context.Context, p *boot.Plane) error {
	if p == nil || p.LabReaper() == nil {
		return nil
	}
	log := logger()
	var owner func(string) lab.Ownership
	_, err := p.LabReaper().ReapOwned(ctx, domain.Now(), func(id string) lab.Ownership {
		if owner == nil {
			o, err := lab.StoreOwnership(ctx, p.Store, domain.Now())
			if err != nil {
				log.Warn("reaper: campaign store unavailable; reaping expired leases only", "err", err)
				o = func(string) lab.Ownership { return lab.OwnerUnknown }
			}
			owner = o
		}
		return owner(id)
	})
	return err
}

// cancelLocal cancels a local campaign after Ctrl-C or the --timeout and, because personal mode
// has no separate worker, runs one bounded reap pass for its lab before the CLI exits
// (RL-NFR-10, RL-FR-34).
func cancelLocal(ctx context.Context, p *boot.Plane, project, id string) error {
	bg := context.WithoutCancel(ctx)
	if id != "" {
		_, _ = p.Engine.Cancel(bg, project, id, "local-cli")
	}
	fctx, fcancel := context.WithTimeout(bg, localReapTimeout)
	defer fcancel()
	if err := reapLocalOnce(fctx, p); err != nil {
		return &ExitError{ExitCancelled, fmt.Errorf("cancelled; removing this campaign's lab resources failed (%v); a later rolloutlab run, worker or serve process reaps it", err)}
	}
	return &ExitError{ExitCancelled, fmt.Errorf("cancelled; lab resources of this campaign were removed")}
}
