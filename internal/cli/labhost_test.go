package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/compiler"
)

type doctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Fatal  bool   `json:"fatal"`
}

// runWithLab is run without --no-lab: the plane resolves its lab transport from the environment.
func runWithLab(t *testing.T, data string, args ...string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	root := NewRoot(&out)
	root.SetArgs(append([]string{"--data-dir", data}, args...))
	code := 0
	if err := root.ExecuteContext(context.Background()); err != nil {
		code = CodeFor(err)
	}
	return code, out.String()
}

func doctorChecks(t *testing.T, out string) map[string]doctorCheck {
	t.Helper()
	i := strings.Index(out, "{")
	if i < 0 {
		t.Fatalf("no doctor json: %s", out)
	}
	var res struct {
		Checks []doctorCheck `json:"checks"`
	}
	if err := json.NewDecoder(strings.NewReader(out[i:])).Decode(&res); err != nil {
		t.Fatalf("doctor json: %v %s", err, out)
	}
	m := map[string]doctorCheck{}
	for _, c := range res.Checks {
		m[c.Name] = c
	}
	return m
}

// RL-NFR-12, RL-NFR-20 (§17.3): doctor reports the profile and the lab transport; in the team
// profile a local socket is a fatal check (exit 5), in the personal profile it is allowed.
func TestDoctorTeamProfileFailsOnSocket(t *testing.T) {
	if _, err := compiler.FindPlanner(); err != nil {
		t.Skip("planner binary not built")
	}
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_PROFILE", "team")
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")
	code, out := runWithLab(t, t.TempDir(), "-o", "json", "doctor")
	if code != ExitInfra {
		t.Fatalf("team doctor with a socket must exit 5, got %d %s", code, out)
	}
	c := doctorChecks(t, out)
	if c["profile"].Detail != "team" {
		t.Fatalf("profile check: %+v", c["profile"])
	}
	lt := c["lab-transport"]
	if lt.OK || !lt.Fatal || !strings.Contains(lt.Detail, "personal profile only") || !strings.Contains(lt.Detail, "unix:///var/run/docker.sock") {
		t.Fatalf("lab-transport check: %+v", lt)
	}

	// Plain tcp: refused, and fatal in the team profile.
	t.Setenv("DOCKER_HOST", "tcp://labhost:2375")
	code, out = runWithLab(t, t.TempDir(), "-o", "json", "doctor")
	if lt := doctorChecks(t, out)["lab-transport"]; code != ExitInfra || lt.OK || !strings.Contains(lt.Detail, "without TLS") {
		t.Fatalf("plain tcp in the team profile: %d %+v", code, lt)
	}

	// Personal profile: the socket is reported and allowed (warning-level checks only).
	t.Setenv("ROLLOUTLAB_PROFILE", "")
	t.Setenv("DOCKER_HOST", "unix:///nonexistent/docker.sock")
	code, out = runWithLab(t, t.TempDir(), "-o", "json", "doctor")
	c = doctorChecks(t, out)
	if code != 0 || !c["lab-transport"].OK || c["lab-transport"].Fatal || c["profile"].Detail != "personal" {
		t.Fatalf("personal doctor: %d %+v", code, c)
	}
}

// RL-NFR-12 (§17.3): serve and worker refuse to start in the team profile with a local socket,
// with the UNSUPPORTED reason (exit 4), before binding any port or claiming any campaign.
func TestServeAndWorkerRefuseSocketInTeamProfile(t *testing.T) {
	t.Setenv("ROLLOUTLAB_DATABASE_URL", "")
	t.Setenv("ROLLOUTLAB_DATABASE_URL_FILE", "")
	t.Setenv("ROLLOUTLAB_PROFILE", "team")
	t.Setenv("DOCKER_HOST", "unix:///var/run/docker.sock")
	for _, args := range [][]string{{"worker"}, {"serve", "--listen", "127.0.0.1:0"}} {
		code, out := runWithLab(t, t.TempDir(), args...)
		if code != ExitInconclusive {
			t.Fatalf("%v in the team profile with a socket must exit 4 (UNSUPPORTED), got %d %s", args, code, out)
		}
	}
}
