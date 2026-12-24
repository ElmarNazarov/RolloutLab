package lab

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func noSockets(string) bool { return false }

// RL-NFR-12, RL-NFR-20 (§17.3): plain tcp:// to a Docker engine is refused in every profile; the
// lab engine is reached over tcp only with mutual TLS.
func TestEngineConfigRefusesPlainTCP(t *testing.T) {
	for _, profile := range []string{"", ProfilePersonal, ProfileTeam} {
		c, err := EngineConfigFromEnv(envOf(map[string]string{"ROLLOUTLAB_PROFILE": profile, "DOCKER_HOST": "tcp://labhost:2375"}), noSockets)
		if err != nil {
			t.Fatal(err)
		}
		err = c.Validate(true)
		if domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "without TLS") {
			t.Fatalf("profile %q: plain tcp must be UNSUPPORTED, got %v", profile, err)
		}
	}
	// TLS verify without the client certificate and key is still refused: mutual TLS is required.
	c, _ := EngineConfigFromEnv(envOf(map[string]string{"DOCKER_HOST": "tcp://labhost:2376", "DOCKER_TLS_VERIFY": "1",
		"ROLLOUTLAB_LAB_TLS_CA_FILE": "/run/secrets/ca.pem"}), noSockets)
	if err := c.Validate(true); domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "client certificate") {
		t.Fatalf("server-only TLS must be refused, got %v", err)
	}
	for _, h := range []string{"http://labhost:2375", "https://labhost:2376", "ssh://labhost", "npipe:////./pipe/docker_engine"} {
		c, _ := EngineConfigFromEnv(envOf(map[string]string{"DOCKER_HOST": h, "DOCKER_TLS_VERIFY": "1", "DOCKER_CERT_PATH": "/certs"}), noSockets)
		if err := c.Validate(true); domain.CodeOf(err) != domain.CodeUnsupported {
			t.Fatalf("%s must be UNSUPPORTED, got %v", h, err)
		}
	}
}

// RL-NFR-12 (§17.3): in the team profile a local Docker socket is refused, whether DOCKER_HOST
// names it, DOCKER_HOST is unset (the default socket) or a socket is merely mounted into the
// container next to a remote engine configuration. The message says why.
func TestEngineConfigTeamRefusesSocket(t *testing.T) {
	cases := []struct {
		name    string
		env     map[string]string
		mounted string
		docker  bool
	}{
		{"unix DOCKER_HOST", map[string]string{"DOCKER_HOST": "unix:///var/run/docker.sock"}, "", true},
		{"default socket", map[string]string{}, "", true},
		{"rootless socket", map[string]string{"DOCKER_HOST": "unix:///run/user/1000/docker.sock"}, "", true},
		{"mounted socket next to tcp", map[string]string{"DOCKER_HOST": "tcp://labhost:2376", "DOCKER_TLS_VERIFY": "1", "DOCKER_CERT_PATH": "/certs"}, "/var/run/docker.sock", true},
		{"mounted socket, model-only control plane", map[string]string{}, "/run/docker.sock", false},
	}
	for _, tc := range cases {
		tc.env["ROLLOUTLAB_PROFILE"] = ProfileTeam
		c, err := EngineConfigFromEnv(envOf(tc.env), func(p string) bool { return p == tc.mounted })
		if err != nil {
			t.Fatal(err)
		}
		err = c.Validate(tc.docker)
		if domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "personal profile only") {
			t.Fatalf("%s: want UNSUPPORTED personal-profile-only refusal, got %v", tc.name, err)
		}
	}
	// The personal profile keeps the local socket.
	c, _ := EngineConfigFromEnv(envOf(map[string]string{}), func(p string) bool { return p == "/var/run/docker.sock" })
	if err := c.Validate(true); err != nil {
		t.Fatalf("personal profile with the local socket: %v", err)
	}
	if got := c.Transport(); !strings.Contains(got, "unix:///var/run/docker.sock") || !strings.Contains(got, "personal profile only") {
		t.Fatalf("transport of the local socket: %q", got)
	}
}

func TestEngineConfigProfileAndCertPaths(t *testing.T) {
	if _, err := EngineConfigFromEnv(envOf(map[string]string{"ROLLOUTLAB_PROFILE": "shared"}), noSockets); domain.CodeOf(err) != domain.CodeInvalidInput {
		t.Fatalf("unknown profile must be INVALID_INPUT, got %v", err)
	}
	c, err := EngineConfigFromEnv(envOf(map[string]string{"ROLLOUTLAB_PROFILE": "team", "DOCKER_HOST": "tcp://labhost",
		"DOCKER_TLS_VERIFY": "1", "DOCKER_CERT_PATH": "/run/secrets/labhost", "ROLLOUTLAB_LAB_TLS_KEY_FILE": "/run/secrets/k"}), noSockets)
	if err != nil {
		t.Fatal(err)
	}
	if c.CAFile != filepath.Join("/run/secrets/labhost", "ca.pem") || c.CertFile != filepath.Join("/run/secrets/labhost", "cert.pem") || c.KeyFile != "/run/secrets/k" {
		t.Fatalf("cert paths: %+v", c)
	}
	if err := c.Validate(true); err != nil {
		t.Fatalf("team profile with mTLS: %v", err)
	}
	if got := c.Transport(); got != "tcp+mTLS labhost:2376" {
		t.Fatalf("transport: %q", got)
	}
	// DOCKER_TLS_VERIFY=0 or empty means no verification, as for the docker CLI.
	c, _ = EngineConfigFromEnv(envOf(map[string]string{"DOCKER_HOST": "tcp://labhost:2376", "DOCKER_TLS_VERIFY": "0", "DOCKER_CERT_PATH": "/c"}), noSockets)
	if c.TLSVerify || c.Validate(true) == nil {
		t.Fatalf("DOCKER_TLS_VERIFY=0 must not count as TLS: %+v", c)
	}
}

// RL-NFR-12: the client verifies the engine's certificate against the configured CA and presents
// its own certificate; an engine with a certificate from another CA is refused.
func TestEngineClientMutualTLS(t *testing.T) {
	dir := t.TempDir()
	ca, caKey := testCA(t, "lab CA")
	serverCert := testLeaf(t, ca, caKey, "labhost", false)
	clientCert := testLeaf(t, ca, caKey, "rolloutlab-worker", true)
	writePEM(t, filepath.Join(dir, "ca.pem"), "CERTIFICATE", ca.Raw)
	writePEM(t, filepath.Join(dir, "cert.pem"), "CERTIFICATE", clientCert.Certificate[0])
	keyDER, _ := x509.MarshalECPrivateKey(clientCert.PrivateKey.(*ecdsa.PrivateKey))
	writePEM(t, filepath.Join(dir, "key.pem"), "EC PRIVATE KEY", keyDER)

	pool := x509.NewCertPool()
	pool.AddCert(ca)
	var sawClient string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.TLS.PeerCertificates) > 0 {
			sawClient = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		_, _ = w.Write([]byte(`{"Version":"28.0.0"}`))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))

	c := EngineConfig{Profile: ProfileTeam, Host: "tcp://labhost:" + port, TLSVerify: true,
		CAFile: filepath.Join(dir, "ca.pem"), CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
	dc, err := c.Client()
	if err != nil {
		t.Fatal(err)
	}
	dc.dialAddr = "127.0.0.1:" + port // "labhost" resolves to the test server
	if err := dc.Ping(t.Context()); err != nil {
		t.Fatalf("mTLS ping: %v", err)
	}
	if sawClient != "rolloutlab-worker" {
		t.Fatalf("engine did not see the client certificate: %q", sawClient)
	}

	// An engine whose certificate another CA signed is refused.
	other, otherKey := testCA(t, "other CA")
	writePEM(t, filepath.Join(dir, "other-ca.pem"), "CERTIFICATE", other.Raw)
	_ = otherKey
	c.CAFile = filepath.Join(dir, "other-ca.pem")
	dc, err = c.Client()
	if err != nil {
		t.Fatal(err)
	}
	dc.dialAddr = "127.0.0.1:" + port
	if err := dc.Ping(t.Context()); err == nil {
		t.Fatal("an engine certificate from another CA must be refused")
	}

	// Missing files fail loudly and name the file, never its content.
	c.CertFile = filepath.Join(dir, "missing.pem")
	if _, err := c.Client(); err == nil || !strings.Contains(err.Error(), "missing.pem") {
		t.Fatalf("missing client certificate: %v", err)
	}
}

func testCA(t *testing.T, cn string) (*x509.Certificate, *ecdsa.PrivateKey) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := x509.ParseCertificate(der)
	return c, key
}

func testLeaf(t *testing.T, ca *x509.Certificate, caKey *ecdsa.PrivateKey, cn string, client bool) tls.Certificate {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature}
	if client {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	} else {
		tpl.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}
		tpl.DNSNames = []string{cn}
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func writePEM(t *testing.T, path, typ string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// RL-NFR-12: the hijacked exec stream (traffic, oracle queries, fault injection) also runs over the
// lab host's mutual TLS, not only the plain API requests.
func TestExecOverMutualTLS(t *testing.T) {
	dir := t.TempDir()
	ca, caKey := testCA(t, "lab CA")
	serverCert := testLeaf(t, ca, caKey, "labhost", false)
	clientCert := testLeaf(t, ca, caKey, "rolloutlab-worker", true)
	writePEM(t, filepath.Join(dir, "ca.pem"), "CERTIFICATE", ca.Raw)
	writePEM(t, filepath.Join(dir, "cert.pem"), "CERTIFICATE", clientCert.Certificate[0])
	keyDER, _ := x509.MarshalECPrivateKey(clientCert.PrivateKey.(*ecdsa.PrivateKey))
	writePEM(t, filepath.Join(dir, "key.pem"), "EC PRIVATE KEY", keyDER)
	pool := x509.NewCertPool()
	pool.AddCert(ca)
	f := &fakeEngine{frames: frame(1, "dump"), execState: `{"Running":false,"ExitCode":3}`}
	srv := httptest.NewUnstartedServer(f.handler(t))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{serverCert}, ClientCAs: pool, ClientAuth: tls.RequireAndVerifyClientCert}
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(srv.URL, "https://"))
	c := EngineConfig{Profile: ProfileTeam, Host: "tcp://labhost:" + port, TLSVerify: true,
		CAFile: filepath.Join(dir, "ca.pem"), CertFile: filepath.Join(dir, "cert.pem"), KeyFile: filepath.Join(dir, "key.pem")}
	dc, err := c.Client()
	if err != nil {
		t.Fatal(err)
	}
	dc.dialAddr = "127.0.0.1:" + port
	r, err := dc.Exec(t.Context(), "c1", []string{"x"}, nil, []byte("in"))
	if err != nil || r.ExitCode != 3 || string(r.Stdout) != "dump" {
		t.Fatalf("exec over mTLS: %v %+v", err, r)
	}
}

// RL-NFR-12: several refusals are all reported, transport first, with the first reason's code.
func TestEngineConfigReportsAllReasonsInOrder(t *testing.T) {
	c := EngineConfig{Profile: ProfileTeam, Host: "tcp://labhost:2375", MountedSockets: []string{"/var/run/docker.sock", "/run/docker.sock"}}
	err := c.Validate(true)
	msg := err.Error()
	a, b, d := strings.Index(msg, "without TLS"), strings.Index(msg, "mounted at /var/run/docker.sock"), strings.Index(msg, "mounted at /run/docker.sock")
	if domain.CodeOf(err) != domain.CodeUnsupported || a < 0 || b < a || d < b {
		t.Fatalf("reasons: %v", err)
	}
	// A unix DOCKER_HOST naming the mounted socket is reported once.
	c = EngineConfig{Profile: ProfileTeam, Host: "unix:///var/run/docker.sock", MountedSockets: []string{"/var/run/docker.sock"}}
	if err := c.Validate(true); strings.Count(err.Error(), "personal profile only") != 1 {
		t.Fatalf("one reason per socket: %v", err)
	}
	// Without a Docker lab only the mounted socket matters.
	if err := c.Validate(false); err == nil || !strings.Contains(err.Error(), "mounted at /var/run/docker.sock") {
		t.Fatalf("model-only team plane: %v", err)
	}
}
