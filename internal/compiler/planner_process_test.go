package compiler

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// fakePlanner writes a POSIX shell script that stands in for the planner binary. The script
// drains stdin (the IR) and records its argv, so the tests observe exactly what Plan passes.
func fakePlanner(t *testing.T, body string) (*Planner, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake planner is a POSIX shell script")
	}
	dir := t.TempDir()
	argv := filepath.Join(dir, "argv")
	script := "#!/bin/sh\ncat >/dev/null\necho \"$@\" > " + argv + "\n" + strings.ReplaceAll(body, "DIR", dir) + "\n"
	bin := filepath.Join(dir, "rolloutlab-planner")
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return &Planner{Binary: bin, Timeout: 10 * time.Second}, argv
}

func minimalIR(t *testing.T) *IR {
	t.Helper()
	spec, inv, b := synthetic()
	ir, _, err := Build(spec, inv, b)
	if err != nil {
		t.Fatal(err)
	}
	return ir
}

const okResult = `{"resultVersion":"rolloutlab.io/plan-result/v1","engineVersion":"t","verdict":"MODEL_CANDIDATES","candidates":[{"id":"c1","rank":1}]}`

// RL-FR-08: Plan passes --graph and --z3 only when asked and returns the raw planner output with
// the decoded result.
func TestPlanPassesFlagsAndReturnsRaw(t *testing.T) {
	p, argv := fakePlanner(t, "printf '%s' '"+okResult+"'")
	res, raw, err := p.Plan(context.Background(), minimalIR(t), false)
	if err != nil || res.Verdict != "MODEL_CANDIDATES" || string(raw) != okResult || len(res.Candidates) != 1 {
		t.Fatalf("%+v %s %v", res, raw, err)
	}
	if b, _ := os.ReadFile(argv); strings.TrimSpace(string(b)) != "plan" {
		t.Fatalf("argv %q", b)
	}
	p.Z3 = "/opt/z3"
	if _, _, err := p.Plan(context.Background(), minimalIR(t), true); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(argv); strings.TrimSpace(string(b)) != "plan --graph --z3 /opt/z3" {
		t.Fatalf("argv %q", b)
	}
}

// RL-FR-08, RL-NFR-12: the planner subprocess inherits no environment (no secrets reach it).
func TestPlanRunsWithEmptyEnvironment(t *testing.T) {
	t.Setenv("ROLLOUTLAB_SECRET_PROBE", "leak")
	p, argv := fakePlanner(t, "env > DIR/env\nprintf '%s' '"+okResult+"'")
	if _, _, err := p.Plan(context.Background(), minimalIR(t), false); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(filepath.Dir(argv), "env"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "ROLLOUTLAB_SECRET_PROBE") {
		t.Fatalf("planner saw the parent environment:\n%s", b)
	}
}

// RL-FR-08, RL-FR-10: every planner failure is an error with a code, never a result; an
// INVALID_INPUT verdict returns the result (for its validation errors) and an INVALID_INPUT error.
func TestPlanFailureModes(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		code       domain.Code
		detail     string
		result     bool
	}{
		{"crash without output", "exit 3", domain.CodeInternal, "planner failed", false},
		{"garbage output", "echo not-json", domain.CodeInternal, "not a plan result", false},
		{"structured error", `printf '%s' '{"error":{"code":"BUDGET_EXCEEDED","message":"too many states"}}'; exit 2`, "BUDGET_EXCEEDED", "too many states", false},
		{"unknown version", `printf '%s' '{"resultVersion":"rolloutlab.io/plan-result/v9"}'`, domain.CodeInternal, "plan-result/v9", false},
		{"invalid input", `printf '%s' '{"resultVersion":"rolloutlab.io/plan-result/v1","verdict":"INVALID_INPUT","validationErrors":["unknown service x"]}'`, domain.CodeInvalidInput, "unknown service x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := fakePlanner(t, tc.body)
			res, _, err := p.Plan(context.Background(), minimalIR(t), false)
			if err == nil || domain.CodeOf(err) != tc.code || !strings.Contains(err.Error(), tc.detail) {
				t.Fatalf("err %v (code %s), want %s containing %q", err, domain.CodeOf(err), tc.code, tc.detail)
			}
			if (res != nil) != tc.result {
				t.Fatalf("result %+v", res)
			}
		})
	}
}

// RL-FR-08: a planner that outlives its deadline is INCONCLUSIVE; the default deadline applies when
// none is set.
func TestPlanDeadline(t *testing.T) {
	p, _ := fakePlanner(t, "sleep 5")
	p.Timeout = 200 * time.Millisecond
	_, _, err := p.Plan(context.Background(), minimalIR(t), false)
	if domain.CodeOf(err) != domain.CodeInconclusive {
		t.Fatalf("%v", err)
	}
	p, _ = fakePlanner(t, "printf '%s' '"+okResult+"'")
	p.Timeout = 0
	if _, _, err := p.Plan(context.Background(), minimalIR(t), false); err != nil {
		t.Fatalf("default timeout: %v", err)
	}
}

// RL-FR-08, RL-NFR-12: planner output above the cap is refused, not buffered without bound.
func TestLimitedBuffer(t *testing.T) {
	b := &limitedBuffer{limit: 8}
	if n, err := b.Write([]byte("12345")); n != 5 || err != nil {
		t.Fatal(n, err)
	}
	if n, err := b.Write([]byte("6789")); n != 0 || err == nil {
		t.Fatalf("over the cap accepted: %d %v", n, err)
	}
	if n, err := b.Write([]byte("678")); n != 3 || err != nil || b.String() != "12345678" {
		t.Fatalf("exactly at the cap: %d %v %q", n, err, b.String())
	}
}

// RL-FR-08: Version trims the planner's version line; a failing binary is an INTERNAL error.
func TestPlannerVersion(t *testing.T) {
	p, argv := fakePlanner(t, "printf '  0.1.0+abc\\n'")
	v, err := p.Version(context.Background())
	if err != nil || v != "0.1.0+abc" {
		t.Fatalf("%q %v", v, err)
	}
	if b, _ := os.ReadFile(argv); strings.TrimSpace(string(b)) != "version" {
		t.Fatalf("argv %q", b)
	}
	p, _ = fakePlanner(t, "exit 1")
	if _, err := p.Version(context.Background()); domain.CodeOf(err) != domain.CodeInternal {
		t.Fatalf("%v", err)
	}
	missing := &Planner{Binary: filepath.Join(t.TempDir(), "absent")}
	if _, err := missing.Version(context.Background()); err == nil {
		t.Fatal("missing binary reported a version")
	}
}

// RL-FR-08: FindPlanner prefers $ROLLOUTLAB_PLANNER, then ./bin, then PATH, and reports a missing
// planner as an error.
func TestFindPlannerOrder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable bits")
	}
	t.Setenv("ROLLOUTLAB_PLANNER", "/explicit/planner")
	if p, err := FindPlanner(); err != nil || p != "/explicit/planner" {
		t.Fatalf("%q %v", p, err)
	}
	t.Setenv("ROLLOUTLAB_PLANNER", "")
	work := t.TempDir()
	if err := os.MkdirAll(filepath.Join(work, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(work, "bin", "rolloutlab-planner")
	if err := os.WriteFile(local, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(work)
	if p, err := FindPlanner(); err != nil || p != local {
		t.Fatalf("./bin: %q %v", p, err)
	}
	onPath := t.TempDir()
	if err := os.WriteFile(filepath.Join(onPath, "rolloutlab-planner"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("PATH", onPath)
	if p, err := FindPlanner(); err != nil || p != filepath.Join(onPath, "rolloutlab-planner") {
		t.Fatalf("PATH: %q %v", p, err)
	}
	t.Setenv("PATH", t.TempDir())
	if _, err := FindPlanner(); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("missing planner: %v", err)
	}
}
