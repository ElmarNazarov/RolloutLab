package lab

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// DockerClient is a minimal Docker Engine API client (no CLI, no shell). It talks to a unix socket
// or tcp endpoint given by DOCKER_HOST.
type DockerClient struct {
	http *http.Client
	base string
}

// APIVersion is the lowest Engine API version RolloutLab relies on.
const APIVersion = "v1.44"

func NewDockerClient(host string) (*DockerClient, error) {
	if host == "" {
		host = os.Getenv("DOCKER_HOST")
	}
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	u, err := url.Parse(host)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "DOCKER_HOST")
	}
	tr := &http.Transport{MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second}
	base := "http://docker/" + APIVersion
	switch u.Scheme {
	case "unix":
		path := u.Path
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", path)
		}
	case "tcp", "http":
		base = "http://" + u.Host + "/" + APIVersion
	default:
		return nil, domain.E(domain.CodeUnsupported, "DOCKER_HOST scheme %q is not supported (use unix:// or tcp://)", u.Scheme)
	}
	return &DockerClient{http: &http.Client{Transport: tr}, base: base}, nil
}

// MaxAPIBody caps any engine response we buffer.
const MaxAPIBody = 32 << 20

type apiError struct {
	Status  int
	Message string `json:"message"`
}

func (e *apiError) Error() string { return fmt.Sprintf("docker api %d: %s", e.Status, e.Message) }

func isStatus(err error, code int) bool {
	ae, ok := err.(*apiError)
	return ok && ae.Status == code
}

func (c *DockerClient) do(ctx context.Context, method, path string, q url.Values, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return domain.Wrap(domain.CodeInternal, err, "docker engine unreachable")
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxAPIBody))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		ae := &apiError{Status: resp.StatusCode}
		_ = json.Unmarshal(data, ae)
		if ae.Message == "" {
			ae.Message = strings.TrimSpace(string(data))
		}
		return ae
	}
	if out != nil && len(data) > 0 {
		return json.Unmarshal(data, out)
	}
	return nil
}

func (c *DockerClient) Ping(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/version", nil, nil, nil)
}

type ImageInfo struct {
	ID          string   `json:"Id"`
	RepoDigests []string `json:"RepoDigests"`
	RepoTags    []string `json:"RepoTags"`
}

func (c *DockerClient) ImageInspect(ctx context.Context, ref string) (*ImageInfo, error) {
	var ii ImageInfo
	if err := c.do(ctx, http.MethodGet, "/images/"+url.PathEscape(ref)+"/json", nil, nil, &ii); err != nil {
		if isStatus(err, 404) {
			return nil, domain.E(domain.CodeNotFound, "image %s is not present locally", ref)
		}
		return nil, err
	}
	return &ii, nil
}

type filterArgs map[string][]string

func labelFilter(labels ...string) url.Values {
	b, _ := json.Marshal(filterArgs{"label": labels})
	return url.Values{"filters": {string(b)}}
}

func (c *DockerClient) NetworkCreate(ctx context.Context, name string, internal bool, labels map[string]string) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	err := c.do(ctx, http.MethodPost, "/networks/create", nil, map[string]any{
		"Name": name, "Driver": "bridge", "Internal": internal, "Labels": labels, "CheckDuplicate": true,
		"Options": map[string]string{"com.docker.network.bridge.enable_ip_masquerade": "false"},
	}, &out)
	return out.ID, err
}

func (c *DockerClient) NetworkConnect(ctx context.Context, network, container string, aliases []string) error {
	return c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/connect", nil, map[string]any{
		"Container": container, "EndpointConfig": map[string]any{"Aliases": aliases},
	}, nil)
}

func (c *DockerClient) NetworkDisconnect(ctx context.Context, network, container string) error {
	return c.do(ctx, http.MethodPost, "/networks/"+url.PathEscape(network)+"/disconnect", nil,
		map[string]any{"Container": container, "Force": true}, nil)
}

func (c *DockerClient) NetworkRemove(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/networks/"+url.PathEscape(id), nil, nil, nil)
	if isStatus(err, 404) {
		return nil
	}
	return err
}

type NetworkSummary struct {
	ID     string            `json:"Id"`
	Name   string            `json:"Name"`
	Labels map[string]string `json:"Labels"`
}

func (c *DockerClient) NetworkList(ctx context.Context, labels ...string) ([]NetworkSummary, error) {
	var out []NetworkSummary
	return out, c.do(ctx, http.MethodGet, "/networks", labelFilter(labels...), nil, &out)
}

// ContainerSpec is the fully-validated container request (built only from a LabManifest).
type ContainerSpec struct {
	Name     string
	Image    string
	Env      map[string]string
	Cmd      []string
	Labels   map[string]string
	Network  string
	Aliases  []string
	MemoryMB int
	CPUs     float64
	Tmpfs    []string
	CapAdd   []string
	ReadOnly bool
	User     string
}

func (c *DockerClient) ContainerCreate(ctx context.Context, s ContainerSpec) (string, error) {
	env := make([]string, 0, len(s.Env))
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	tmpfs := map[string]string{}
	for _, t := range s.Tmpfs {
		tmpfs[t] = "rw,nosuid,nodev,size=256m"
	}
	mem := int64(s.MemoryMB) << 20
	if mem == 0 {
		mem = 512 << 20
	}
	cpus := s.CPUs
	if cpus == 0 {
		cpus = 1
	}
	host := map[string]any{
		"NetworkMode":     s.Network,
		"Privileged":      false,
		"CapDrop":         []string{"ALL"},
		"CapAdd":          s.CapAdd,
		"SecurityOpt":     []string{"no-new-privileges:true"},
		"Memory":          mem,
		"MemorySwap":      mem,
		"NanoCpus":        int64(cpus * 1e9),
		"PidsLimit":       512,
		"ReadonlyRootfs":  s.ReadOnly,
		"Tmpfs":           tmpfs,
		"Binds":           []string{},
		"PublishAllPorts": false,
		"RestartPolicy":   map[string]any{"Name": "no"},
		"LogConfig":       map[string]any{"Type": "json-file", "Config": map[string]string{"max-size": "10m", "max-file": "1"}},
	}
	body := map[string]any{
		"Image": s.Image, "Env": env, "Labels": s.Labels, "HostConfig": host,
		"NetworkingConfig": map[string]any{"EndpointsConfig": map[string]any{s.Network: map[string]any{"Aliases": s.Aliases}}},
	}
	if len(s.Cmd) > 0 {
		body["Cmd"] = s.Cmd
	}
	if s.User != "" {
		body["User"] = s.User
	}
	var out struct {
		ID string `json:"Id"`
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {s.Name}}, body, &out)
	return out.ID, err
}

func (c *DockerClient) ContainerStart(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil, nil, nil)
	if isStatus(err, 304) {
		return nil
	}
	return err
}

func (c *DockerClient) ContainerStop(ctx context.Context, id string, timeout time.Duration) error {
	err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/stop",
		url.Values{"t": {fmt.Sprint(int(timeout.Seconds()))}}, nil, nil)
	if isStatus(err, 304) || isStatus(err, 404) {
		return nil
	}
	return err
}

// ContainerKill sends SIGKILL (used by fault injection: abrupt process death).
func (c *DockerClient) ContainerKill(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/kill", url.Values{"signal": {"KILL"}}, nil, nil)
	if isStatus(err, 409) || isStatus(err, 404) {
		return nil
	}
	return err
}

func (c *DockerClient) ContainerRemove(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"true"}, "v": {"true"}}, nil, nil)
	if isStatus(err, 404) {
		return nil
	}
	return err
}

type ContainerState struct {
	Status   string `json:"Status"`
	Running  bool   `json:"Running"`
	ExitCode int    `json:"ExitCode"`
	Health   *struct {
		Status string `json:"Status"`
	} `json:"Health"`
}

type ContainerInfo struct {
	ID     string         `json:"Id"`
	Name   string         `json:"Name"`
	State  ContainerState `json:"State"`
	Config struct {
		Labels map[string]string `json:"Labels"`
	} `json:"Config"`
}

func (c *DockerClient) ContainerInspect(ctx context.Context, id string) (*ContainerInfo, error) {
	var ci ContainerInfo
	return &ci, c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, nil, &ci)
}

type ContainerSummary struct {
	ID     string            `json:"Id"`
	Names  []string          `json:"Names"`
	Labels map[string]string `json:"Labels"`
	State  string            `json:"State"`
}

func (c *DockerClient) ContainerList(ctx context.Context, labels ...string) ([]ContainerSummary, error) {
	q := labelFilter(labels...)
	q.Set("all", "true")
	var out []ContainerSummary
	return out, c.do(ctx, http.MethodGet, "/containers/json", q, nil, &out)
}

// ExecResult is the captured output of a fixed-argv exec.
type ExecResult struct {
	ExitCode int
	Stdout   []byte
	Stderr   []byte
}

// MaxExecOutput caps captured exec output.
const MaxExecOutput = 256 << 20

// Exec runs a fixed argv inside a container (never through a shell), optionally feeding stdin.
func (c *DockerClient) Exec(ctx context.Context, id string, argv []string, env []string, stdin []byte) (*ExecResult, error) {
	var created struct {
		ID string `json:"Id"`
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, map[string]any{
		"Cmd": argv, "Env": env, "AttachStdout": true, "AttachStderr": true, "AttachStdin": stdin != nil, "Tty": false,
	}, &created); err != nil {
		return nil, err
	}
	res, err := c.execStart(ctx, created.ID, stdin)
	if err != nil {
		return nil, err
	}
	var info struct {
		ExitCode int  `json:"ExitCode"`
		Running  bool `json:"Running"`
	}
	for range 50 {
		if err := c.do(ctx, http.MethodGet, "/exec/"+created.ID+"/json", nil, nil, &info); err != nil {
			return nil, err
		}
		if !info.Running {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	res.ExitCode = info.ExitCode
	return res, nil
}

// execStart uses a hijacked connection so stdin can be streamed and closed.
func (c *DockerClient) execStart(ctx context.Context, execID string, stdin []byte) (*ExecResult, error) {
	tr := c.http.Transport.(*http.Transport)
	var conn net.Conn
	var err error
	host := strings.TrimPrefix(c.base, "http://")
	host = host[:strings.Index(host, "/")]
	if tr.DialContext != nil {
		conn, err = tr.DialContext(ctx, "tcp", host)
	} else {
		var d net.Dialer
		conn, err = d.DialContext(ctx, "tcp", host)
	}
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	body := `{"Detach":false,"Tty":false}`
	path := "/" + APIVersion + "/exec/" + execID + "/start"
	fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: docker\r\nContent-Type: application/json\r\nConnection: Upgrade\r\nUpgrade: tcp\r\nContent-Length: %d\r\n\r\n%s", path, len(body), body)
	br := bufio.NewReader(conn)
	resp, err := http.ReadResponse(br, nil)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols && resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, &apiError{Status: resp.StatusCode, Message: string(b)}
	}
	if stdin != nil {
		go func() {
			_, _ = conn.Write(stdin)
			if cw, ok := conn.(interface{ CloseWrite() error }); ok {
				_ = cw.CloseWrite()
			}
		}()
	}
	var out, errb bytes.Buffer
	hdr := make([]byte, 8)
	total := 0
	for {
		if _, err := io.ReadFull(br, hdr); err != nil {
			break
		}
		n := int(binary.BigEndian.Uint32(hdr[4:]))
		total += n
		if total > MaxExecOutput {
			return nil, domain.E(domain.CodeResourceLimit, "exec output exceeds %d bytes", MaxExecOutput)
		}
		dst := &out
		if hdr[0] == 2 {
			dst = &errb
		}
		if _, err := io.CopyN(dst, br, int64(n)); err != nil {
			break
		}
	}
	return &ExecResult{Stdout: out.Bytes(), Stderr: errb.Bytes()}, nil
}

// Logs returns the tail of a container's logs (multiplexed stream decoded).
func (c *DockerClient) Logs(ctx context.Context, id string, tail int) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("%s/containers/%s/logs?stdout=1&stderr=1&tail=%d", c.base, url.PathEscape(id), tail), nil)
	if err != nil {
		return "", err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var b strings.Builder
	hdr := make([]byte, 8)
	r := io.LimitReader(resp.Body, 4<<20)
	for {
		if _, err := io.ReadFull(r, hdr); err != nil {
			break
		}
		n := int64(binary.BigEndian.Uint32(hdr[4:]))
		if _, err := io.CopyN(&b, r, n); err != nil {
			break
		}
	}
	return b.String(), nil
}
