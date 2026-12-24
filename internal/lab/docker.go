package lab

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// DockerClient is a minimal Docker Engine API client (no CLI, no shell). It talks to a local unix
// socket (personal profile) or to a lab host's engine over tcp with mutual TLS (EngineConfig).
type DockerClient struct {
	http *http.Client
	base string
	// transport describes the connection for doctor ("unix:///var/run/docker.sock", "tcp+mTLS h:p").
	transport string
	// dialAddr, when set, replaces the dialled address of a tcp engine while TLS still verifies the
	// configured host name (tests only).
	dialAddr string
	// cpuset, when set, pins every container this client creates (HostConfig.CpusetCpus). Only the
	// reference-host series sets it, to keep the lab on the CPUs of the emulated 8-CPU reference
	// host (RL-NFR-02, RL-NFR-04); the lab runtime never reads it from its environment.
	cpuset string
}

// SetCPUSet pins the containers created from now on to a Linux CPU list ("0-7", "0,2,4-6"); ""
// removes the pin. A malformed list is rejected and leaves the previous setting.
func (c *DockerClient) SetCPUSet(v string) error {
	if v != "" && !validCPUList(v) {
		return domain.E(domain.CodeInvalidInput, "CPU set %q is not a Linux CPU list such as 0-7", v)
	}
	c.cpuset = v
	return nil
}

func validCPUList(v string) bool {
	for _, part := range strings.Split(v, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		if !numeric(lo) || (isRange && !numeric(hi)) {
			return false
		}
		if isRange {
			a, errA := strconv.Atoi(lo)
			b, errB := strconv.Atoi(hi)
			if errA != nil || errB != nil || a > b {
				return false
			}
		}
	}
	return true
}

// createRequest is the create body of this client: createBody plus the optional CPU pin.
func (c *DockerClient) createRequest(s ContainerSpec) map[string]any {
	body := createBody(s)
	if c.cpuset != "" {
		body["HostConfig"].(map[string]any)["CpusetCpus"] = c.cpuset
	}
	return body
}

// APIVersion is the lowest Engine API version RolloutLab relies on.
const APIVersion = "v1.44"

// NewDockerClient returns a client for a local unix:// engine socket (empty: the default socket).
// Remote engines go through EngineConfig.Client, which requires mutual TLS; plain tcp is refused.
func NewDockerClient(host string) (*DockerClient, error) {
	if host == "" {
		host = "unix://" + LocalSockets[0]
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
		return nil, domain.E(domain.CodeUnsupported, "DOCKER_HOST %s without TLS is refused; a lab host engine is reached over tcp:// with mutual TLS (docs/guides/lab-host.md)", host)
	default:
		return nil, domain.E(domain.CodeUnsupported, "DOCKER_HOST scheme %q is not supported (personal profile: unix://; lab host: tcp:// with mutual TLS)", u.Scheme)
	}
	return &DockerClient{http: &http.Client{Transport: tr}, base: base, transport: host}, nil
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
	Config      struct {
		Volumes map[string]struct{} `json:"Volumes"`
	} `json:"Config"`
}

// VolumePaths returns the image's declared VOLUME paths, sorted. The launcher mounts a
// size-capped tmpfs over each so no unbounded anonymous volume is ever created (RL-NFR-12).
func (ii *ImageInfo) VolumePaths() []string {
	out := make([]string, 0, len(ii.Config.Volumes))
	for p := range ii.Config.Volumes {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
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

// ImageBuild builds an image from a tar build context without pulling and without network
// (used only for the lab-owned delay proxy image, RL-FR-19).
func (c *DockerClient) ImageBuild(ctx context.Context, tag string, buildContext []byte) error {
	q := url.Values{"t": {tag}, "rm": {"1"}, "forcerm": {"1"}, "pull": {"0"}, "networkmode": {"none"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/build?"+q.Encode(), bytes.NewReader(buildContext))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := c.http.Do(req)
	if err != nil {
		return domain.Wrap(domain.CodeInternal, err, "docker engine unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		ae := &apiError{Status: resp.StatusCode}
		if json.Unmarshal(b, ae) != nil || ae.Message == "" {
			ae.Message = strings.TrimSpace(string(b))
		}
		return ae
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, MaxAPIBody))
	for {
		var msg struct {
			Error string `json:"error"`
		}
		if err := dec.Decode(&msg); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if msg.Error != "" {
			return fmt.Errorf("image build: %s", msg.Error)
		}
	}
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
	IPAM   struct {
		Config []struct {
			Subnet string `json:"Subnet"`
		} `json:"Config"`
	} `json:"IPAM"`
}

func (c *DockerClient) NetworkList(ctx context.Context, labels ...string) ([]NetworkSummary, error) {
	var out []NetworkSummary
	return out, c.do(ctx, http.MethodGet, "/networks", labelFilter(labels...), nil, &out)
}

// ContainerSpec is the fully-validated container request (built only from a LabManifest).
type ContainerSpec struct {
	Name  string
	Image string
	Env   map[string]string
	Cmd   []string
	// Entrypoint overrides the image entrypoint (fixed argv; runner containers only, RL-FR-13).
	Entrypoint []string
	Labels     map[string]string
	Network    string
	Aliases    []string
	MemoryMB   int
	CPUs       float64
	Tmpfs      map[string]int // mount path -> size cap in MiB
	CapAdd     []string
	ReadOnly   bool
	User       string
	// TmpfsOwner ("uid:gid") owns every tmpfs mount of a container that starts unprivileged and
	// has no capability to chown its writable paths (RL-FR-11).
	TmpfsOwner string
	// TmpfsExec are the tmpfs mounts allowed to hold executable code; all others are noexec.
	TmpfsExec map[string]bool
}

// createBody renders the Engine API create request. There are never port bindings, binds or
// privileged settings; every writable mount is a size-capped tmpfs.
func createBody(s ContainerSpec) map[string]any {
	env := make([]string, 0, len(s.Env))
	for k, v := range s.Env {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	tmpfs := map[string]string{}
	for p, mb := range s.Tmpfs {
		if mb <= 0 {
			mb = DefaultTmpfsMB
		}
		opts := fmt.Sprintf("rw,nosuid,nodev,size=%dm", mb)
		if uid, gid, ok := strings.Cut(s.TmpfsOwner, ":"); ok && numeric(uid) && numeric(gid) {
			opts += ",uid=" + uid + ",gid=" + gid
		}
		if s.TmpfsExec[p] {
			opts += ",exec"
		}
		tmpfs[p] = opts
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
	if len(s.Entrypoint) > 0 {
		body["Entrypoint"] = s.Entrypoint
	}
	if s.User != "" {
		body["User"] = s.User
	}
	return body
}

func (c *DockerClient) ContainerCreate(ctx context.Context, s ContainerSpec) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", url.Values{"name": {s.Name}}, c.createRequest(s), &out)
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

// ContainerPause freezes every process of a container (cgroup freezer); used by delay fault
// injection: peers see their requests stall until ContainerUnpause (RL-FR-19).
func (c *DockerClient) ContainerPause(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/pause", nil, nil, nil)
}

func (c *DockerClient) ContainerUnpause(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/unpause", nil, nil, nil)
}

func (c *DockerClient) ContainerRemove(ctx context.Context, id string) error {
	err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id), url.Values{"force": {"true"}, "v": {"true"}}, nil, nil)
	if isStatus(err, 404) {
		return nil
	}
	return err
}

// ContainerCreateProbe creates (never starts) a network-less container from an image so its
// files can be read through the archive API. It carries a short lab lease so the reaper removes
// it if the worker dies before ContainerRemove.
func (c *DockerClient) ContainerCreateProbe(ctx context.Context, image string) (string, error) {
	var out struct {
		ID string `json:"Id"`
	}
	body := map[string]any{
		"Image": image, "Cmd": []string{"true"}, "Entrypoint": []string{},
		"Labels": map[string]string{LabelLab: "image-probe", LabelRole: "probe", LabelLease: strconv.FormatInt(time.Now().Add(5*time.Minute).Unix(), 10)},
		"HostConfig": map[string]any{"NetworkMode": "none", "CapDrop": []string{"ALL"}, "SecurityOpt": []string{"no-new-privileges:true"},
			"ReadonlyRootfs": true, "Binds": []string{}, "PublishAllPorts": false},
	}
	err := c.do(ctx, http.MethodPost, "/containers/create", nil, body, &out)
	return out.ID, err
}

// ArchiveEntries counts the tar entries of path inside a (created or running) container, stopping
// at limit. A missing path counts as zero.
func (c *DockerClient) ArchiveEntries(ctx context.Context, id, path string, limit int) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/containers/"+url.PathEscape(id)+"/archive?"+url.Values{"path": {path}}.Encode(), nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return 0, nil
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return 0, &apiError{Status: resp.StatusCode, Message: strings.TrimSpace(string(b))}
	}
	tr := tar.NewReader(io.LimitReader(resp.Body, MaxAPIBody))
	n := 0
	for n < limit {
		if _, err := tr.Next(); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return n, err
		}
		n++
	}
	return n, nil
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
	HostConfig struct {
		PortBindings    map[string]any `json:"PortBindings"`
		PublishAllPorts bool           `json:"PublishAllPorts"`
		ReadonlyRootfs  bool           `json:"ReadonlyRootfs"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Ports    map[string]any `json:"Ports"`
		Networks map[string]struct {
			IPAddress string `json:"IPAddress"`
		} `json:"Networks"`
	} `json:"NetworkSettings"`
	Mounts []struct {
		Type        string `json:"Type"`
		Destination string `json:"Destination"`
	} `json:"Mounts"`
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
	return c.ExecAs(ctx, id, "", argv, env, stdin)
}

// ExecAs is Exec as the given container user ("" is the image's user).
func (c *DockerClient) ExecAs(ctx context.Context, id, user string, argv []string, env []string, stdin []byte) (*ExecResult, error) {
	var created struct {
		ID string `json:"Id"`
	}
	body := map[string]any{
		"Cmd": argv, "Env": env, "AttachStdout": true, "AttachStderr": true, "AttachStdin": stdin != nil, "Tty": false,
	}
	if user != "" {
		body["User"] = user
	}
	if err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/exec", nil, body, &created); err != nil {
		return nil, err
	}
	res, err := c.execStart(ctx, created.ID, stdin)
	if err != nil {
		return nil, err
	}
	// The output stream has ended; the process normally has exited too. A process that is still
	// running or reports no exit code is never success (RL-FR-23): a cut-off pg_dump must not
	// become a snapshot.
	var info struct {
		ExitCode *int `json:"ExitCode"`
		Running  bool `json:"Running"`
	}
	deadline := time.Now().Add(ExecSettle)
	for {
		if err := c.do(ctx, http.MethodGet, "/exec/"+url.PathEscape(created.ID)+"/json", nil, nil, &info); err != nil {
			return nil, err
		}
		if !info.Running || time.Now().After(deadline) {
			break
		}
		select {
		case <-ctx.Done():
			return nil, domain.Wrap(domain.CodeInconclusive, ctx.Err(), "exec %v still running", argv[:1])
		case <-time.After(50 * time.Millisecond):
		}
	}
	if info.Running {
		return nil, domain.E(domain.CodeInconclusive, "exec %v still running %s after its output ended", argv[:1], ExecSettle)
	}
	if info.ExitCode == nil {
		return nil, domain.E(domain.CodeInconclusive, "exec %v reported no exit code", argv[:1])
	}
	res.ExitCode = *info.ExitCode
	return res, nil
}

// ExecSettle bounds the wait for an exec to report its exit after the output stream ended.
const ExecSettle = 10 * time.Second

// DefaultTmpfsMB caps a tmpfs mount when no size is given.
const DefaultTmpfsMB = 256

// execStart uses a hijacked connection so stdin can be streamed and closed.
func (c *DockerClient) execStart(ctx context.Context, execID string, stdin []byte) (*ExecResult, error) {
	tr := c.http.Transport.(*http.Transport)
	var conn net.Conn
	var err error
	secure := strings.HasPrefix(c.base, "https://")
	host := strings.TrimPrefix(strings.TrimPrefix(c.base, "https://"), "http://")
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
	if secure {
		// Lab host engine (team profile): the hijacked exec stream uses the same mutual TLS as
		// every other request (engine certificate verified, client certificate presented).
		tc := tls.Client(conn, tr.TLSClientConfig.Clone())
		if err := tc.HandshakeContext(ctx); err != nil {
			conn.Close()
			return nil, domain.Wrap(domain.CodeInternal, err, "lab engine TLS handshake")
		}
		conn = tc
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
			if err == io.EOF {
				break // clean end of stream at a frame boundary
			}
			return nil, domain.Wrap(domain.CodeInconclusive, err, "exec output stream broken")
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
			return nil, domain.Wrap(domain.CodeInconclusive, err, "exec output stream broken")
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

// numeric reports a non-empty decimal id (tmpfs uid/gid options take nothing else).
func numeric(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
