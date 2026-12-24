// Package boot wires configuration into a running control plane (store, CAS, planner, lab
// runtime, signer, service layer). It is shared by the CLI, API server, worker and MCP server.
package boot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/app"
	"github.com/rolloutlab/rolloutlab/internal/auth"
	"github.com/rolloutlab/rolloutlab/internal/bundle"
	"github.com/rolloutlab/rolloutlab/internal/campaign"
	"github.com/rolloutlab/rolloutlab/internal/compiler"
	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
	"github.com/rolloutlab/rolloutlab/internal/metrics"
	"github.com/rolloutlab/rolloutlab/internal/plugins"
	"github.com/rolloutlab/rolloutlab/internal/policy"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/internal/storage"
)

// Version is set at build time with -ldflags "-X .../boot.Version=...".
var Version = "0.1.2"

// Config is read from flags and ROLLOUTLAB_* environment variables (never from imported inputs).
type Config struct {
	DataDir       string   // metadata (personal mode), CAS, signing key
	DatabaseURL   string   // team mode PostgreSQL; empty = file-backed store in DataDir
	RegistryRoots []string // directories projects may import registries from
	TrustedKeys   []string // extra bundle signing keys trusted for replay/gate
	PlannerPath   string
	NoLab         bool // model-only: never touch a container runtime
	// LabRuntime activates an installed runtime-adapter plugin for this worker (RL-FR-33), written
	// "name@version/kind@sha256:<digest>". Empty uses DOCKER_HOST (or the default socket).
	LabRuntime string
	// LabMode selects the lab runtime: "" or "docker" (local Docker engine) or "kube" (the worker
	// pod's own cluster, Helm worker.labMode: kube; RL-FR-35). Read from ROLLOUTLAB_LAB_MODE.
	LabMode      string
	Worker       string
	OIDCIssuer   string
	OIDCClientID string
	// MaxSourceFileBytes and MaxSourceTreeBytes are the analysis hard cap per source file and the cap
	// per source tree (RL-FR-27); zero uses the defaults (64 MiB and 256 MiB). They are read only from
	// the server environment, never from a project or an imported bundle.
	MaxSourceFileBytes int64
	MaxSourceTreeBytes int64
	// MaxSourceReleaseBytes bounds the analysed source bytes of one release (default 128 MiB).
	MaxSourceReleaseBytes int64
	// CASS3 selects the team-profile S3-compatible CAS (ROLLOUTLAB_CAS_S3_*; RL-NFR-20). Nil keeps
	// the file CAS under DataDir/cas.
	CASS3 *storage.S3Config
	// MaxQueuedPerProject bounds a project's backlog of campaigns waiting for a worker (RL-NFR-08);
	// read from ROLLOUTLAB_MAX_QUEUED_PER_PROJECT, zero uses policy.DefaultQueuedCampaigns.
	MaxQueuedPerProject int
	// MaxQueuedGlobal bounds the campaigns waiting for a worker across all projects (RL-NFR-08 load
	// shedding); read from ROLLOUTLAB_MAX_QUEUED_GLOBAL, zero uses policy.DefaultQueuedCampaignsGlobal.
	MaxQueuedGlobal int
	// MaxInFlightRequests bounds the requests the API serves at the same time (RL-NFR-08 load
	// shedding); read from ROLLOUTLAB_MAX_INFLIGHT_REQUESTS, zero uses api.DefaultMaxInFlight.
	MaxInFlightRequests int
	// RequestBodyTimeoutSeconds bounds reading one request body (RL-NFR-08: a slow client cannot
	// hold an in-flight slot); read from ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS, zero uses
	// api.DefaultBodyReadTimeout.
	RequestBodyTimeoutSeconds int
	// Engine is the deployment profile (ROLLOUTLAB_PROFILE) and the Docker lab transport (DOCKER_HOST,
	// DOCKER_TLS_VERIFY, DOCKER_CERT_PATH, ROLLOUTLAB_LAB_TLS_*_FILE). The team profile refuses any
	// local Docker socket (Master §17.3; docs/guides/lab-host.md). An empty Profile reads the env.
	Engine lab.EngineConfig
	// SigningKeyFile is a bundle signing key mounted by a secret manager (ROLLOUTLAB_SIGNING_KEY_FILE);
	// empty keeps DataDir/signing.key. RetiredKeysFile lists retired signing keys that still verify
	// (ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE, default DataDir/signing.retired).
	SigningKeyFile  string
	RetiredKeysFile string

	// envErr records a configuration error found by FromEnv; Open refuses to start with it.
	envErr error
}

// Err reports a configuration error found by FromEnv (for example an unreadable DSN file).
func (c *Config) Err() error { return c.envErr }

// FromEnv fills unset fields from the environment.
func (c *Config) FromEnv() {
	if c.DataDir == "" {
		c.DataDir = os.Getenv("ROLLOUTLAB_HOME")
	}
	if c.DataDir == "" {
		if h, err := os.UserHomeDir(); err == nil {
			c.DataDir = filepath.Join(h, ".rolloutlab")
		} else {
			c.DataDir = ".rolloutlab"
		}
	}
	if c.DatabaseURL == "" {
		c.DatabaseURL = os.Getenv("ROLLOUTLAB_DATABASE_URL")
	}
	if c.DatabaseURL == "" {
		// Secret-manager style: the DSN is read from a mounted file, not an environment dump.
		// If the file is named but unreadable or empty, fail loudly: silently falling back to
		// the file-backed store would hide that team mode never uses PostgreSQL (RL-NFR-20).
		if f := os.Getenv("ROLLOUTLAB_DATABASE_URL_FILE"); f != "" {
			b, err := os.ReadFile(f)
			switch {
			case err != nil:
				c.envErr = domain.Wrap(domain.CodeInternal, err,
					"ROLLOUTLAB_DATABASE_URL_FILE %s is set but cannot be read by uid %d (check the secret's owner and mode)", f, os.Getuid())
			case strings.TrimSpace(string(b)) == "":
				c.envErr = domain.E(domain.CodeInternal, "ROLLOUTLAB_DATABASE_URL_FILE %s is set but empty", f)
			default:
				c.DatabaseURL = strings.TrimSpace(string(b))
			}
		}
	}
	if len(c.RegistryRoots) == 0 {
		for _, r := range filepath.SplitList(os.Getenv("ROLLOUTLAB_REGISTRY_ROOTS")) {
			if r != "" {
				c.RegistryRoots = append(c.RegistryRoots, r)
			}
		}
	}
	if len(c.TrustedKeys) == 0 {
		c.TrustedKeys = bundle.TrustedKeys(os.Getenv("ROLLOUTLAB_TRUSTED_KEYS"))
	}
	if c.PlannerPath == "" {
		c.PlannerPath = os.Getenv("ROLLOUTLAB_PLANNER")
	}
	if os.Getenv("ROLLOUTLAB_NO_LAB") == "1" {
		c.NoLab = true
	}
	if c.LabRuntime == "" {
		c.LabRuntime = os.Getenv("ROLLOUTLAB_LAB_RUNTIME")
	}
	if c.LabMode == "" {
		c.LabMode = os.Getenv("ROLLOUTLAB_LAB_MODE")
	}
	if c.Worker == "" {
		h, _ := os.Hostname()
		c.Worker = fmt.Sprintf("%s-%d", h, os.Getpid())
	}
	c.sourceLimitFromEnv("ROLLOUTLAB_MAX_SOURCE_FILE_BYTES", &c.MaxSourceFileBytes)
	c.sourceLimitFromEnv("ROLLOUTLAB_MAX_SOURCE_TREE_BYTES", &c.MaxSourceTreeBytes)
	c.sourceLimitFromEnv("ROLLOUTLAB_MAX_SOURCE_RELEASE_BYTES", &c.MaxSourceReleaseBytes)
	if c.CASS3 == nil {
		s3, ok, err := storage.S3ConfigFromEnv("ROLLOUTLAB_CAS_S3_", os.Getenv)
		switch {
		case err != nil:
			c.envErr = err
		case ok:
			c.CASS3 = &s3
		}
	}
	if v := strings.TrimSpace(os.Getenv("ROLLOUTLAB_MAX_QUEUED_PER_PROJECT")); c.MaxQueuedPerProject == 0 && v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 || n > policy.HardMaxQueuedCampaigns {
			c.envErr = domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_MAX_QUEUED_PER_PROJECT must be a number from 1 to %d, got %q", policy.HardMaxQueuedCampaigns, v)
		} else {
			c.MaxQueuedPerProject = n
		}
	}
	c.intLimitFromEnv("ROLLOUTLAB_MAX_QUEUED_GLOBAL", policy.HardMaxQueuedCampaignsGlobal, &c.MaxQueuedGlobal)
	c.intLimitFromEnv("ROLLOUTLAB_MAX_INFLIGHT_REQUESTS", MaxInFlightRequestsCeiling, &c.MaxInFlightRequests)
	c.intLimitFromEnv("ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS", RequestBodyTimeoutCeiling, &c.RequestBodyTimeoutSeconds)
	if c.SigningKeyFile == "" {
		c.SigningKeyFile = strings.TrimSpace(os.Getenv("ROLLOUTLAB_SIGNING_KEY_FILE"))
	}
	if c.RetiredKeysFile == "" {
		c.RetiredKeysFile = strings.TrimSpace(os.Getenv("ROLLOUTLAB_SIGNING_RETIRED_KEYS_FILE"))
	}
	if c.Engine.Profile == "" {
		ec, err := lab.EngineConfigFromEnv(os.Getenv, lab.SocketProbe)
		if err != nil {
			c.envErr = err
		}
		c.Engine = ec
	}
	if c.OIDCIssuer == "" {
		c.OIDCIssuer = os.Getenv("ROLLOUTLAB_OIDC_ISSUER")
		c.OIDCClientID = os.Getenv("ROLLOUTLAB_OIDC_CLIENT_ID")
	}
}

// MaxInFlightRequestsCeiling is the largest accepted ROLLOUTLAB_MAX_INFLIGHT_REQUESTS.
const MaxInFlightRequestsCeiling = 65_536

// RequestBodyTimeoutCeiling is the largest accepted ROLLOUTLAB_REQUEST_BODY_TIMEOUT_SECONDS (1 hour).
const RequestBodyTimeoutCeiling = 3600

// intLimitFromEnv fills an unset limit from the named variable; a value that is not a number from 1
// to ceiling is a configuration error, never silently ignored.
func (c *Config) intLimitFromEnv(name string, ceiling int, dst *int) {
	v := strings.TrimSpace(os.Getenv(name))
	if *dst != 0 || v == "" {
		return
	}
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 || n > ceiling {
		c.envErr = domain.E(domain.CodeInvalidInput, "%s must be a number from 1 to %d, got %q", name, ceiling, v)
		return
	}
	*dst = n
}

// sourceLimitFromEnv fills an unset byte limit from the named variable; a value that is not a
// positive integer is a configuration error, never silently ignored.
func (c *Config) sourceLimitFromEnv(name string, dst *int64) {
	v := strings.TrimSpace(os.Getenv(name))
	if *dst != 0 || v == "" {
		return
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		c.envErr = domain.E(domain.CodeInvalidInput, "%s must be a positive number of bytes, got %q", name, v)
		return
	}
	*dst = n
}

// sourceLimits applies the defaults to the unset limits.
func (c *Config) sourceLimits() releases.SourceLimits {
	l := releases.DefaultSourceLimits()
	if c.MaxSourceFileBytes != 0 {
		l.MaxFileBytes = c.MaxSourceFileBytes
	}
	if c.MaxSourceTreeBytes != 0 {
		l.MaxTreeBytes = c.MaxSourceTreeBytes
	}
	if c.MaxSourceReleaseBytes != 0 {
		l.MaxReleaseBytes = c.MaxSourceReleaseBytes
	}
	return l
}

// Plane is a wired control plane.
type Plane struct {
	Cfg    Config
	Store  storage.Store
	CAS    storage.CAS
	Engine *campaign.Engine
	App    *app.App
	Auth   *auth.Service
	Docker *lab.DockerRuntime // nil when unavailable
	Kube   *lab.KubeRuntime   // set only with LabMode kube (RL-FR-35)
	// Metrics is the plane's Prometheus registry (queue, lease, budget and artifact integrity
	// instruments); serve and worker expose it with --metrics-listen (RL-NFR-08, §13).
	Metrics *metrics.Registry
	// transportErr is a lab transport the profile refuses (a socket in the team profile, plain tcp);
	// the lab is unavailable with this reason and, in the team profile, serve and worker refuse to start.
	transportErr error
	pingErr      error // the configured Docker engine did not answer at start-up
}

// LabTransport describes how this plane reaches its lab runtime, and the refusal of a transport the
// profile does not allow (doctor, startup logs).
func (p *Plane) LabTransport() (string, error) {
	switch {
	case p.Cfg.NoLab:
		return "none (lab disabled)", p.transportErr
	case p.Cfg.LabMode == lab.LabModeKube:
		return "kube API (in-cluster service account)", p.transportErr
	case p.Cfg.LabRuntime != "":
		return "runtime plugin " + p.Cfg.LabRuntime + " (local socket)", p.transportErr
	}
	return p.Cfg.Engine.Transport(), p.transportErr
}

// ProfileErr is the team-profile violation that must stop serve and worker (a mounted or configured
// local Docker socket, a runtime plugin socket, plain tcp to the lab engine); nil in the personal
// profile, where a refused transport only makes the lab unavailable.
func (p *Plane) ProfileErr() error {
	if p.Cfg.Engine.Profile == lab.ProfileTeam {
		return p.transportErr
	}
	return nil
}

// openCAS returns the S3-compatible CAS when ROLLOUTLAB_CAS_S3_ENDPOINT is set (team profile,
// RL-NFR-20) and the file CAS under DataDir/cas otherwise. An unreachable S3 endpoint or missing
// bucket fails start-up instead of silently writing evidence to the local disk.
func openCAS(ctx context.Context, cfg Config) (storage.CAS, error) {
	if cfg.CASS3 == nil {
		return storage.NewFSCAS(filepath.Join(cfg.DataDir, "cas"))
	}
	obj, err := storage.NewS3ObjectStore(ctx, *cfg.CASS3)
	if err != nil {
		return nil, err
	}
	return storage.NewS3CAS(obj, cfg.CASS3.Prefix, filepath.Join(cfg.DataDir, "work", "cas-spool")), nil
}

// CASBackend describes the configured CAS for doctor output (never includes credentials).
func (c Config) CASBackend() string {
	if c.CASS3 == nil {
		return "file (" + filepath.Join(c.DataDir, "cas") + ")"
	}
	scheme := "https"
	if !c.CASS3.Secure {
		scheme = "http"
	}
	return fmt.Sprintf("s3 %s://%s/%s/%s", scheme, c.CASS3.Endpoint, c.CASS3.Bucket, c.CASS3.Prefix)
}

// newKubeLab builds the in-cluster Kubernetes lab; a variable so tests run without a cluster.
var newKubeLab = lab.NewKubeRuntimeInCluster

// Open wires everything. Lab runtime problems never fail Open: they surface as coverage gaps.
func Open(ctx context.Context, cfg Config) (*Plane, error) {
	cfg.FromEnv()
	if err := cfg.Err(); err != nil {
		return nil, err
	}
	// Trust anchors must be full fingerprints; a truncated id is refused, not ignored (RL-FR-27).
	if err := bundle.ValidateTrustAnchors(cfg.TrustedKeys); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "work"), 0o700); err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "data dir")
	}
	if err := releases.SetSourceLimits(cfg.sourceLimits()); err != nil {
		return nil, err
	}
	// Administrator-installed plugins (RL-FR-33) become resolvable; projects still pin by digest.
	releases.SetPluginResolver(plugins.Open(cfg.DataDir))
	var st storage.Store
	var err error
	if cfg.DatabaseURL != "" {
		if err := storage.Migrate(ctx, cfg.DatabaseURL); err != nil {
			return nil, domain.Wrap(domain.CodeInternal, err, "metadata migration")
		}
		st, err = storage.NewPGStore(ctx, cfg.DatabaseURL)
	} else {
		st, err = storage.NewMemStore(filepath.Join(cfg.DataDir, "state.json"))
	}
	if err != nil {
		return nil, err
	}
	// Every error return below must release the store: a MemStore holds the data-dir lock, and
	// leaking it would make an in-process retry fail with CONFLICT "in use by another rolloutlab
	// process" (RL-NFR-09, RL-NFR-20).
	opened := false
	defer func() {
		if !opened {
			_ = st.Close()
		}
	}()
	baseCAS, err := openCAS(ctx, cfg)
	if err != nil {
		return nil, err
	}
	// Prometheus instruments (RL-NFR-08, §13): reads that fail their digest check are counted for
	// either CAS backend (file or S3).
	reg := metrics.NewRegistry()
	reg.Gauge("rolloutlab_build_info", "RolloutLab build; the value is always 1.", "version").Set(1, Version)
	cm := metrics.NewCampaign(reg, 0)
	cas := storage.ObserveCAS(baseCAS, cm.ArtifactIntegrityFailure)
	// The signing key ring (RL-FR-27): the active key signs, retired keys keep verifying their
	// bundles. ROLLOUTLAB_SIGNING_KEY_FILE reads the key from a secret manager mount (never created).
	retired := cfg.RetiredKeysFile
	if retired == "" {
		retired = filepath.Join(cfg.DataDir, bundle.RetiredKeysName)
	}
	var signer *bundle.Signer
	if cfg.SigningKeyFile != "" {
		signer, err = bundle.LoadMountedKeyRing(cfg.SigningKeyFile, retired)
	} else {
		signer, err = bundle.LoadKeyRing(filepath.Join(cfg.DataDir, "signing.key"), retired)
	}
	if err != nil {
		return nil, err
	}
	bin := cfg.PlannerPath
	if bin == "" {
		bin, _ = compiler.FindPlanner()
	}
	p := &Plane{Cfg: cfg, Store: st, CAS: cas, Metrics: reg}
	dockerLab := !cfg.NoLab && cfg.LabMode != lab.LabModeKube && cfg.LabRuntime == ""
	p.transportErr = cfg.Engine.Validate(dockerLab)
	if p.transportErr == nil && cfg.Engine.Profile == lab.ProfileTeam && !cfg.NoLab && cfg.LabRuntime != "" {
		p.transportErr = domain.E(domain.CodeUnsupported,
			"ROLLOUTLAB_LAB_RUNTIME: runtime plugins drive a local engine socket, which is for the personal profile only; the team profile uses a dedicated lab host over tcp:// with mutual TLS (docs/guides/lab-host.md)")
	}
	p.Auth = &auth.Service{Store: st}
	if cfg.OIDCIssuer != "" {
		v, err := auth.NewOIDC(ctx, cfg.OIDCIssuer, cfg.OIDCClientID)
		if err != nil {
			return nil, domain.Wrap(domain.CodeInternal, err, "OIDC discovery")
		}
		p.Auth.OIDC = v
	}
	switch cfg.LabMode {
	case "", "docker", lab.LabModeKube:
	default:
		return nil, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_LAB_MODE %q: want docker or kube", cfg.LabMode)
	}
	if !cfg.NoLab && cfg.LabMode == lab.LabModeKube {
		// A configured runtime that cannot be activated is an error, never a silent fallback to
		// another engine or to model-only (RL-FR-35).
		if cfg.LabRuntime != "" {
			return nil, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_LAB_MODE=kube and ROLLOUTLAB_LAB_RUNTIME are exclusive")
		}
		o, err := lab.KubeOptionsFromEnv(os.Getenv)
		if err != nil {
			return nil, err
		}
		rt, err := newKubeLab(o)
		if err != nil {
			return nil, err
		}
		p.Kube = rt
	} else if !cfg.NoLab && cfg.LabRuntime != "" && p.transportErr == nil {
		// A configured runtime plugin that cannot be activated is an error, never a silent fallback
		// to another engine.
		rt, err := pluginRuntime(ctx, plugins.Open(cfg.DataDir), cfg.LabRuntime, fileExists)
		if err != nil {
			return nil, err
		}
		p.Docker = rt
	} else if !cfg.NoLab && cfg.LabRuntime == "" && p.transportErr == nil {
		if rt, err := lab.NewDockerRuntimeFrom(cfg.Engine); err != nil {
			// Unreadable or malformed lab host certificates: the lab is unavailable with this reason.
			p.transportErr = err
		} else {
			pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			if err := rt.C.Ping(pctx); err == nil {
				p.Docker = rt
			} else {
				p.pingErr = err
			}
			cancel()
		}
	}
	p.Engine = &campaign.Engine{Store: st, CAS: cas, Planner: &compiler.Planner{Binary: bin, Timeout: 5 * time.Minute}, Signer: signer,
		Worker: cfg.Worker, LeaseTTL: time.Minute, WorkDir: filepath.Join(cfg.DataDir, "work"), Version: Version}
	p.Engine.Runtime = p.labRuntime
	p.Engine.Metrics, p.Engine.MaxQueuedPerProject, p.Engine.MaxQueuedGlobal = cm, cfg.MaxQueuedPerProject, cfg.MaxQueuedGlobal
	cm.SetQueueLimit(p.Engine.QueueLimit())
	cm.CollectQueue(func() []metrics.QueueSample {
		qctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := p.Engine.QueueStats(qctx)
		if err != nil {
			return nil // the scrape shows no queue series; alerts on absent series cover a broken store
		}
		return s
	})
	// Retrying or resuming a replay campaign re-checks the bundle signer against the same trust
	// anchors as import (RL-FR-27, RL-NFR-14).
	trustedKeys := slices.Clone(cfg.TrustedKeys)
	p.Engine.TrustedKeys = func() []string { return trustedKeys }
	p.App = &app.App{Auth: p.Auth, Engine: p.Engine, Store: st, RegistryRoots: cfg.RegistryRoots, TrustedKeys: cfg.TrustedKeys,
		Version: Version, LabAvailable: func() bool { _, err := p.labRuntime(); return err == nil },
		// Non-nil so ValidateRelease and registry errors are logged; planes (cli/serve) may override it.
		Log: slog.Default()}
	if p.Kube != nil {
		p.App.LabRuntime = p.Kube.Name()
	}
	p.App.ImageID = func(ctx context.Context, name string) (string, bool) {
		if p.Docker == nil {
			return "", false
		}
		ii, err := p.Docker.C.ImageInspect(ctx, name)
		if err != nil {
			return "", false
		}
		return ii.ID, true
	}
	// From here the plane is returned to the caller, who owns Close (also with the planner error).
	opened = true
	if bin == "" {
		return p, domain.E(domain.CodeInternal, "rolloutlab-planner binary not found (set ROLLOUTLAB_PLANNER or install it next to rolloutlab)")
	}
	return p, nil
}

// ErrLabOutsideContainer explains why a host-run worker cannot drive a lab: lab networks are
// internal (no published ports), so traffic and oracle queries must come from a container
// attached to the lab network.
var ErrLabOutsideContainer = errors.New("the lab worker must run inside a container attached to the lab network; use the compose profile (deploy/compose) or `scripts/rolloutlab-docker.sh`; run `rolloutlab doctor --require-lab` to diagnose")

func (p *Plane) labRuntime() (lab.Runtime, error) {
	if p.Cfg.NoLab {
		return nil, errors.New("lab disabled (--no-lab)")
	}
	if p.Kube != nil {
		return p.Kube, nil
	}
	if p.transportErr != nil && p.Docker == nil {
		return nil, p.transportErr
	}
	if p.Docker == nil {
		if p.pingErr != nil && p.Cfg.LabRuntime == "" {
			return nil, fmt.Errorf("no reachable container runtime (DOCKER_HOST, %s): %v", p.Cfg.Engine.Transport(), p.pingErr)
		}
		return nil, errors.New("no reachable container runtime (DOCKER_HOST)")
	}
	if p.Docker.Self == "" {
		return nil, ErrLabOutsideContainer
	}
	return p.Docker, nil
}

// LabStatus reports lab readiness for doctor/capabilities.
func (p *Plane) LabStatus() (bool, string) {
	if _, err := p.labRuntime(); err != nil {
		return false, err.Error()
	}
	if p.Kube != nil {
		return true, "kube runtime (in-cluster); lab pods admit traffic from worker namespace " + p.Kube.Opts.WorkerNamespace
	}
	return true, "docker runtime reachable; worker attached as " + p.Docker.Self
}

// LabReaper is the runtime whose orphaned labs the reaper collects (nil without a lab runtime).
func (p *Plane) LabReaper() lab.Reaper {
	switch {
	case p.Cfg.NoLab:
		return nil
	case p.Kube != nil:
		return p.Kube
	case p.Docker != nil:
		return p.Docker
	}
	return nil
}

func (p *Plane) Close() error { return p.Store.Close() }

// LocalPrincipal is the OS user acting through the local CLI (personal mode, trusted machine).
func LocalPrincipal() *auth.Principal {
	name := "local"
	if u, err := user.Current(); err == nil && u.Username != "" {
		name = u.Username
		if i := strings.LastIndexAny(name, `\/`); i >= 0 {
			name = name[i+1:]
		}
	}
	return &auth.Principal{ID: "local:" + name, Kind: "user", Subject: "local:" + name, Name: name, Bootstrap: true}
}

// EnsureLocalProject registers the project of a registry for the local user (owner), allowing
// the registry's directory as an import root. Only used by the local CLI.
func (p *Plane) EnsureLocalProject(ctx context.Context, id, dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	pr := LocalPrincipal()
	p.App.RegistryRoots = append(p.App.RegistryRoots, abs)
	ctx = auth.WithPrincipal(ctx, pr)
	if cur, err := p.App.GetProject(ctx, id); err == nil {
		if filepath.Clean(cur.RegistryPath) == abs {
			return nil
		}
		return domain.E(domain.CodeConflict, "project %s is registered from %s, not %s", id, cur.RegistryPath, abs)
	}
	if _, err := p.App.CreateProject(ctx, id, id, abs); err != nil && domain.CodeOf(err) != domain.CodeConflict {
		return err
	}
	return nil
}

// BootstrapToken creates the first admin token for a fresh server and stores it 0600 in the
// data dir. Later starts reuse it while it is valid; a revoked or expired bootstrap token is
// replaced with a fresh one, so revoking it (RL-FR-01) never locks the host operator out.
func (p *Plane) BootstrapToken(ctx context.Context, subject string) (string, bool, error) {
	path := filepath.Join(p.Cfg.DataDir, "bootstrap-token")
	if b, err := os.ReadFile(path); err == nil {
		tok := strings.TrimSpace(string(b))
		_, aerr := p.Auth.Authenticate(ctx, tok)
		if aerr == nil {
			return tok, false, nil
		}
		if domain.CodeOf(aerr) != domain.CodeUnauthenticated {
			return "", false, aerr
		}
	}
	tok, _, err := p.Auth.CreatePrincipal(ctx, auth.Principal{Kind: "user", Subject: subject, Name: subject, Bootstrap: true}, 365*24*time.Hour)
	if err != nil {
		return "", false, err
	}
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		return "", false, err
	}
	return tok, true, nil
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

// ParseLabRuntime splits "name@version/kind@sha256:<hex>" into a plugin pin and adapter kind.
func ParseLabRuntime(s string) (releases.PluginPin, string, error) {
	bad := domain.E(domain.CodeInvalidInput, "lab runtime %q: want name@version/kind@sha256:<digest>", s)
	head, digest, ok := strings.Cut(s, "@sha256:")
	if !ok || len(digest) != 64 {
		return releases.PluginPin{}, "", bad
	}
	nv, kind, ok := strings.Cut(head, "/")
	if !ok || kind == "" {
		return releases.PluginPin{}, "", bad
	}
	name, version, ok := strings.Cut(nv, "@")
	if !ok || name == "" || version == "" {
		return releases.PluginPin{}, "", bad
	}
	return releases.PluginPin{Name: name, Version: version, Digest: "sha256:" + digest}, kind, nil
}

// pluginRuntime activates a runtime-adapter plugin (RL-FR-33): the pin must match the installed,
// untampered tree, one of its local endpoints must exist, and the engine must answer. The lab then
// runs through the trusted docker-api driver with all isolation controls unchanged.
func pluginRuntime(ctx context.Context, st *plugins.Store, spec string, exists func(string) bool) (*lab.DockerRuntime, error) {
	pin, kind, err := ParseLabRuntime(spec)
	if err != nil {
		return nil, err
	}
	a, err := st.ResolveRuntime(pin, kind)
	if err != nil {
		return nil, err
	}
	ep, err := a.Endpoint(exists)
	if err != nil {
		return nil, err
	}
	c, err := lab.NewDockerClient(ep)
	if err != nil {
		return nil, err
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Ping(pctx); err != nil {
		return nil, domain.Wrap(domain.CodeUnsupported, err, "runtime adapter %s (%s) at %s does not answer", kind, a.Plugin, ep)
	}
	return &lab.DockerRuntime{C: c, Self: lab.SelfContainer()}, nil
}
