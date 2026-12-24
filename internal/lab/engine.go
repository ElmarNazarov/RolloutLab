package lab

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// Deployment profiles (Master §17.3, §17.4). The personal profile is one trusted workstation: the
// worker may drive the local Docker engine through its socket. The team profile runs labs only on
// dedicated lab hosts: no process of the installation mounts a Docker socket, and the worker
// reaches the lab host's engine over tcp with mutual TLS (docs/guides/lab-host.md).
const (
	ProfilePersonal = "personal"
	ProfileTeam     = "team"
)

// SocketProbe reports whether a local engine socket path exists. It is a variable so tests stay
// hermetic on hosts (CI runners) that have a Docker socket; production code never changes it.
var SocketProbe = PathExists

// LocalSockets are the well-known paths of a local Docker engine socket. In the team profile a
// socket at any of them is refused, even when DOCKER_HOST names a remote engine.
var LocalSockets = []string{"/var/run/docker.sock", "/run/docker.sock"}

// DefaultTLSPort is the Docker Engine's TLS port, used when DOCKER_HOST has no port.
const DefaultTLSPort = "2376"

// EngineConfig is how the worker reaches the Docker Engine that runs its labs. It is read only from
// the server environment (never from a project or an imported bundle).
type EngineConfig struct {
	Profile   string // personal (default) or team
	Host      string // DOCKER_HOST as configured; empty means the default local socket
	TLSVerify bool   // DOCKER_TLS_VERIFY
	// CAFile verifies the engine's certificate; CertFile and KeyFile are the worker's client
	// certificate. Defaults: ca.pem, cert.pem and key.pem in DOCKER_CERT_PATH; each can be set on its
	// own with ROLLOUTLAB_LAB_TLS_{CA,CERT,KEY}_FILE (for example Docker or Kubernetes secret mounts).
	CAFile, CertFile, KeyFile string
	// MountedSockets are the LocalSockets present in this process' filesystem.
	MountedSockets []string
}

// EngineConfigFromEnv reads ROLLOUTLAB_PROFILE, DOCKER_HOST, DOCKER_TLS_VERIFY, DOCKER_CERT_PATH and
// ROLLOUTLAB_LAB_TLS_{CA,CERT,KEY}_FILE; exists reports whether a path exists (the socket probe).
// Only an unknown profile is an error here; Validate decides whether the transport is allowed.
func EngineConfigFromEnv(getenv func(string) string, exists func(string) bool) (EngineConfig, error) {
	c := EngineConfig{Profile: strings.TrimSpace(getenv("ROLLOUTLAB_PROFILE")), Host: strings.TrimSpace(getenv("DOCKER_HOST"))}
	switch c.Profile {
	case "":
		c.Profile = ProfilePersonal
	case ProfilePersonal, ProfileTeam:
	default:
		return EngineConfig{}, domain.E(domain.CodeInvalidInput, "ROLLOUTLAB_PROFILE %q: want personal or team", c.Profile)
	}
	if v := strings.TrimSpace(getenv("DOCKER_TLS_VERIFY")); v != "" && v != "0" && !strings.EqualFold(v, "false") {
		c.TLSVerify = true
	}
	if dir := strings.TrimSpace(getenv("DOCKER_CERT_PATH")); dir != "" {
		c.CAFile, c.CertFile, c.KeyFile = filepath.Join(dir, "ca.pem"), filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem")
	}
	for name, dst := range map[string]*string{"ROLLOUTLAB_LAB_TLS_CA_FILE": &c.CAFile, "ROLLOUTLAB_LAB_TLS_CERT_FILE": &c.CertFile, "ROLLOUTLAB_LAB_TLS_KEY_FILE": &c.KeyFile} {
		if v := strings.TrimSpace(getenv(name)); v != "" {
			*dst = v
		}
	}
	if exists != nil {
		for _, s := range LocalSockets {
			if exists(s) {
				c.MountedSockets = append(c.MountedSockets, s)
			}
		}
	}
	return c, nil
}

func (c EngineConfig) host() string {
	if c.Host == "" {
		return "unix://" + LocalSockets[0]
	}
	return c.Host
}

func socketRefusal(where string) *domain.Error {
	return domain.E(domain.CodeUnsupported,
		"%s: the local Docker socket is for the personal profile only; the team profile runs labs on a dedicated lab host reached over tcp:// with mutual TLS (DOCKER_HOST=tcp://labhost:2376, DOCKER_TLS_VERIFY=1, DOCKER_CERT_PATH; docs/guides/lab-host.md)", where)
}

// Validate checks the transport. dockerLab is true when this process drives Docker labs (lab mode
// docker without a runtime plugin). In the team profile a mounted local socket is refused in every
// role, also on a model-only control plane. Plain tcp (no TLS, or TLS without a client certificate)
// is refused in every profile: whoever reaches an unauthenticated engine port owns the host.
//
// Every reason is reported, in a fixed order: the transport reason first (DOCKER_HOST), then each
// mounted socket; the error carries the code of the first reason.
func (c EngineConfig) Validate(dockerLab bool) error {
	var reasons []*domain.Error
	if dockerLab {
		if err := c.validateTransport(); err != nil {
			reasons = append(reasons, err)
		}
	}
	if c.Profile == ProfileTeam {
		for _, s := range c.MountedSockets {
			if dockerLab && c.host() == "unix://"+s {
				continue // the transport reason already names this socket
			}
			reasons = append(reasons, socketRefusal("a Docker socket is mounted at "+s))
		}
	}
	switch len(reasons) {
	case 0:
		return nil
	case 1:
		return reasons[0]
	}
	msgs := make([]string, len(reasons))
	for i, r := range reasons {
		msgs[i] = r.Message
	}
	return domain.E(reasons[0].Code, "%s", strings.Join(msgs, "; also: "))
}

// validateTransport checks DOCKER_HOST and its TLS settings.
func (c EngineConfig) validateTransport() *domain.Error {
	u, err := url.Parse(c.host())
	if err != nil {
		return domain.Wrap(domain.CodeInvalidInput, err, "DOCKER_HOST")
	}
	switch u.Scheme {
	case "unix":
		if c.Profile == ProfileTeam {
			return socketRefusal("DOCKER_HOST " + c.host())
		}
		return nil
	case "tcp":
		if u.Host == "" {
			return domain.E(domain.CodeInvalidInput, "DOCKER_HOST %s has no host", c.Host)
		}
		if !c.TLSVerify || c.CAFile == "" {
			return domain.E(domain.CodeUnsupported,
				"DOCKER_HOST %s without TLS is refused: set DOCKER_TLS_VERIFY=1 and DOCKER_CERT_PATH (ca.pem, cert.pem, key.pem) or ROLLOUTLAB_LAB_TLS_{CA,CERT,KEY}_FILE (docs/guides/lab-host.md)", c.Host)
		}
		if c.CertFile == "" || c.KeyFile == "" {
			return domain.E(domain.CodeUnsupported,
				"DOCKER_HOST %s: mutual TLS needs a client certificate and key (cert.pem, key.pem in DOCKER_CERT_PATH or ROLLOUTLAB_LAB_TLS_CERT_FILE and ROLLOUTLAB_LAB_TLS_KEY_FILE)", c.Host)
		}
		return nil
	default:
		return domain.E(domain.CodeUnsupported, "DOCKER_HOST scheme %q is not supported (personal profile: unix://; lab host: tcp:// with mutual TLS)", u.Scheme)
	}
}

// tcpAddr is host:port of a tcp:// DOCKER_HOST, with the TLS port when none is given.
func (c EngineConfig) tcpAddr() string {
	u, err := url.Parse(c.host())
	if err != nil {
		return ""
	}
	if u.Port() == "" {
		return net.JoinHostPort(u.Hostname(), DefaultTLSPort)
	}
	return u.Host
}

// Transport describes the configured lab transport for doctor and logs (no secrets: file names of
// the certificates are not shown either).
func (c EngineConfig) Transport() string {
	if strings.HasPrefix(c.host(), "tcp://") {
		if c.TLSVerify && c.CAFile != "" && c.CertFile != "" && c.KeyFile != "" {
			return "tcp+mTLS " + c.tcpAddr()
		}
		return "tcp (plaintext, refused) " + c.tcpAddr()
	}
	if strings.HasPrefix(c.host(), "unix://") {
		return c.host() + " (local Docker socket; personal profile only)"
	}
	return c.host() + " (unsupported)"
}

// Client returns a Docker Engine client for a validated configuration: the local socket, or tcp
// with TLS 1.2+ that verifies the engine certificate against CAFile and presents the client
// certificate. Unreadable or malformed files fail loudly with the file name, never the content.
func (c EngineConfig) Client() (*DockerClient, error) {
	if err := c.Validate(true); err != nil {
		return nil, err
	}
	if !strings.HasPrefix(c.host(), "tcp://") {
		return NewDockerClient(c.host())
	}
	caPEM, err := os.ReadFile(c.CAFile)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "lab engine CA file %s cannot be read", c.CAFile)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, domain.E(domain.CodeInvalidInput, "lab engine CA file %s holds no PEM certificate", c.CAFile)
	}
	pair, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
	if err != nil {
		return nil, domain.E(domain.CodeInvalidInput, "lab engine client certificate %s or key %s cannot be loaded (check the secret mount)", c.CertFile, c.KeyFile)
	}
	addr := c.tcpAddr()
	host, _, _ := net.SplitHostPort(addr)
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool, Certificates: []tls.Certificate{pair}, ServerName: host}
	dc := &DockerClient{base: "https://" + addr + "/" + APIVersion, transport: "tcp+mTLS " + addr}
	tr := &http.Transport{MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second, TLSClientConfig: cfg, TLSHandshakeTimeout: 10 * time.Second}
	tr.DialContext = func(ctx context.Context, network, a string) (net.Conn, error) {
		var d net.Dialer
		if dc.dialAddr != "" {
			a = dc.dialAddr
		}
		return d.DialContext(ctx, network, a)
	}
	dc.http = &http.Client{Transport: tr}
	return dc, nil
}

// EngineInfo is the part of GET /info doctor reports.
type EngineInfo struct {
	Name            string   `json:"Name"`
	ServerVersion   string   `json:"ServerVersion"`
	SecurityOptions []string `json:"SecurityOptions"`
}

// Rootless reports whether the engine runs rootless (SecurityOptions contains name=rootless).
func (i *EngineInfo) Rootless() bool {
	for _, o := range i.SecurityOptions {
		if strings.Contains(o, "name=rootless") {
			return true
		}
	}
	return false
}

// Info returns the engine's name, version and security options.
func (c *DockerClient) Info(ctx context.Context) (*EngineInfo, error) {
	var i EngineInfo
	if err := c.do(ctx, http.MethodGet, "/info", nil, nil, &i); err != nil {
		return nil, err
	}
	return &i, nil
}

// Transport is the transport this client uses ("unix:///var/run/docker.sock", "tcp+mTLS host:port").
func (c *DockerClient) Transport() string { return c.transport }

// NewDockerRuntimeFrom builds the Docker lab runtime for a validated engine configuration.
func NewDockerRuntimeFrom(c EngineConfig) (*DockerRuntime, error) {
	dc, err := c.Client()
	if err != nil {
		return nil, err
	}
	return &DockerRuntime{C: dc, Self: SelfContainer(), ProxyBinary: ProxyBinary()}, nil
}
