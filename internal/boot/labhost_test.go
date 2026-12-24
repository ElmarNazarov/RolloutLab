package boot

import (
	"context"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/lab"
)

func openForTransport(t *testing.T, cfg Config) *Plane {
	t.Helper()
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_TRUSTED_KEYS", "")
	cfg.DataDir, cfg.PlannerPath = t.TempDir(), "/nonexistent"
	p, _ := Open(context.Background(), cfg)
	if p == nil {
		t.Fatal("plane not opened")
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

// RL-NFR-12, RL-NFR-20 (§17.3): in the team profile a local Docker socket stops serve and worker
// with an UNSUPPORTED reason (ProfileErr), the lab is unavailable with the same reason, and the
// transport is reported for doctor.
func TestTeamProfileRefusesLocalSocket(t *testing.T) {
	for name, ec := range map[string]lab.EngineConfig{
		"unix DOCKER_HOST":            {Profile: lab.ProfileTeam, Host: "unix:///var/run/docker.sock"},
		"default socket":              {Profile: lab.ProfileTeam},
		"socket mounted next to mTLS": {Profile: lab.ProfileTeam, Host: "tcp://labhost:2376", TLSVerify: true, CAFile: "/c/ca.pem", CertFile: "/c/cert.pem", KeyFile: "/c/key.pem", MountedSockets: []string{"/var/run/docker.sock"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := openForTransport(t, Config{Engine: ec})
			err := p.ProfileErr()
			if domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "personal profile only") {
				t.Fatalf("team profile must refuse the socket: %v", err)
			}
			if ok, detail := p.LabStatus(); ok || !strings.Contains(detail, "personal profile only") {
				t.Fatalf("lab must be unavailable with the refusal: %v %s", ok, detail)
			}
			if _, terr := p.LabTransport(); terr == nil {
				t.Fatal("LabTransport must carry the refusal")
			}
		})
	}
	// A model-only control plane in the team profile still refuses a mounted socket.
	p := openForTransport(t, Config{NoLab: true, Engine: lab.EngineConfig{Profile: lab.ProfileTeam, MountedSockets: []string{"/run/docker.sock"}}})
	if domain.CodeOf(p.ProfileErr()) != domain.CodeUnsupported {
		t.Fatalf("model-only team control plane with a mounted socket: %v", p.ProfileErr())
	}
	// Runtime plugins drive local sockets: refused in the team profile.
	p = openForTransport(t, Config{LabRuntime: "rt@1.0.0/docker-api@sha256:" + strings.Repeat("a", 64), Engine: lab.EngineConfig{Profile: lab.ProfileTeam}})
	if err := p.ProfileErr(); domain.CodeOf(err) != domain.CodeUnsupported || !strings.Contains(err.Error(), "ROLLOUTLAB_LAB_RUNTIME") {
		t.Fatalf("team profile with a runtime plugin: %v", err)
	}
}

// RL-NFR-12: plain tcp to an engine is refused in the personal profile too; there it makes the lab
// unavailable (doctor reports it) without stopping the server.
func TestPersonalProfilePlainTCPLabUnavailable(t *testing.T) {
	p := openForTransport(t, Config{Engine: lab.EngineConfig{Profile: lab.ProfilePersonal, Host: "tcp://127.0.0.1:2375"}})
	if p.ProfileErr() != nil {
		t.Fatalf("personal profile: ProfileErr must be nil, got %v", p.ProfileErr())
	}
	tr, err := p.LabTransport()
	if err == nil || !strings.Contains(err.Error(), "without TLS") || !strings.Contains(tr, "plaintext, refused") {
		t.Fatalf("plain tcp transport: %q %v", tr, err)
	}
	if ok, _ := p.LabStatus(); ok {
		t.Fatal("lab must be unavailable over plain tcp")
	}
}

// RL-NFR-20: a team plane with an mTLS lab host whose certificates cannot be read reports that as
// the lab's reason and stops serve/worker, instead of silently running without a lab.
func TestTeamProfileUnreadableLabCertificates(t *testing.T) {
	p := openForTransport(t, Config{Engine: lab.EngineConfig{Profile: lab.ProfileTeam, Host: "tcp://labhost:2376", TLSVerify: true,
		CAFile: "/nonexistent/ca.pem", CertFile: "/nonexistent/cert.pem", KeyFile: "/nonexistent/key.pem"}})
	err := p.ProfileErr()
	if err == nil || !strings.Contains(err.Error(), "/nonexistent/ca.pem") {
		t.Fatalf("unreadable CA must be reported: %v", err)
	}
	if tr, _ := p.LabTransport(); tr != "tcp+mTLS labhost:2376" {
		t.Fatalf("transport: %q", tr)
	}
}
