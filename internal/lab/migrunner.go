package lab

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// Migration tool runners (RL-FR-13). Alembic and Flyway run in a dedicated container per
// invocation: a digest-pinned image, a non-root user, a read-only root filesystem, no added
// capabilities, and a private internal network whose only other member is the lab database. The
// tool is invoked with fixed argv built by the control plane; nothing from a bundle is ever run as
// shell text. Bundle content reaches the runner only as files under /work.

// Migration tools the launcher runs.
const (
	ToolAlembic = "alembic"
	ToolFlyway  = "flyway"
)

// RunnerUser is the unprivileged user every runner container runs as (nobody:nogroup).
const RunnerUser = "65534:65534"

// RunnerWorkDir is the tmpfs the job files are unpacked to.
const RunnerWorkDir = "/work"

// Runner job limits.
const (
	maxToolFiles     = 64
	maxToolFileBytes = 4 << 20
	maxToolTotal     = 8 << 20
	maxToolSteps     = 4
	maxToolArgs      = 32
	maxToolArgLen    = 1024
)

// ToolJob is one migration tool invocation.
type ToolJob struct {
	Tool  string
	Image string
	// Files are unpacked under RunnerWorkDir (relative, slash-separated paths).
	Files map[string][]byte
	// Steps run in order; each argv starts with Tool. A failing step ends the job.
	Steps [][]string
	Env   map[string]string
}

// ToolStep is the outcome of one step.
type ToolStep struct {
	Argv     []string `json:"argv"`
	ExitCode int      `json:"exitCode"`
	Output   string   `json:"output"`
}

// ToolResult reports every step that ran; OK is true only when all steps exited 0.
type ToolResult struct {
	Steps []ToolStep `json:"steps"`
	OK    bool       `json:"ok"`
}

// ToolRunner is implemented by runtimes that can run migration tools. A runtime without it
// reports alembic and flyway steps as UNSUPPORTED (RL-FR-13).
type ToolRunner interface {
	RunTool(ctx context.Context, l *Lab, job ToolJob) (*ToolResult, error)
}

var (
	reDigestRef  = regexp.MustCompile(`@sha256:[0-9a-f]{64}$|^sha256:[0-9a-f]{64}$`)
	reToolPath   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]*(/[A-Za-z0-9_][A-Za-z0-9_.-]*){0,3}$`)
	reToolEnvKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)
)

// Validate enforces the launcher rules on a job before anything is created.
func (j ToolJob) Validate() error {
	if j.Tool != ToolAlembic && j.Tool != ToolFlyway {
		return domain.E(domain.CodePolicyDenied, "migration tool %q is not runnable in the lab", j.Tool)
	}
	if !reDigestRef.MatchString(j.Image) {
		return domain.E(domain.CodePolicyDenied, "%s runner image %s is not pinned to a digest", j.Tool, j.Image)
	}
	if len(j.Files) == 0 || len(j.Files) > maxToolFiles {
		return domain.E(domain.CodeInvalidInput, "%s job needs 1..%d files", j.Tool, maxToolFiles)
	}
	total := 0
	for p, b := range j.Files {
		if !reToolPath.MatchString(p) || strings.Contains(p, "..") {
			return domain.E(domain.CodePolicyDenied, "%s job file path %q is not a plain relative path", j.Tool, p)
		}
		if len(b) > maxToolFileBytes {
			return domain.E(domain.CodeResourceLimit, "%s job file %s exceeds %d bytes", j.Tool, p, maxToolFileBytes)
		}
		total += len(b)
	}
	if total > maxToolTotal {
		return domain.E(domain.CodeResourceLimit, "%s job files exceed %d bytes", j.Tool, maxToolTotal)
	}
	if len(j.Steps) == 0 || len(j.Steps) > maxToolSteps {
		return domain.E(domain.CodeInvalidInput, "%s job needs 1..%d steps", j.Tool, maxToolSteps)
	}
	for _, argv := range j.Steps {
		if len(argv) == 0 || argv[0] != j.Tool || len(argv) > maxToolArgs {
			return domain.E(domain.CodePolicyDenied, "%s job step %q does not invoke %s", j.Tool, argv, j.Tool)
		}
		for _, a := range argv {
			if len(a) > maxToolArgLen || strings.ContainsAny(a, "\x00\n\r") {
				return domain.E(domain.CodePolicyDenied, "%s job argument is malformed", j.Tool)
			}
		}
	}
	for k, v := range j.Env {
		if !reToolEnvKey.MatchString(k) {
			return domain.E(domain.CodePolicyDenied, "%s job env key %q is not allowed", j.Tool, k)
		}
		pw, cred := embeddedCredential(v)
		ephemeral := v == LabSecretValue || (cred && pw == LabSecretValue)
		if (secretKey.MatchString(k) || cred) && !ephemeral {
			return domain.E(domain.CodePolicyDenied, "%s job env %s looks like a credential; only ephemeral lab credentials are allowed", j.Tool, k)
		}
	}
	return nil
}

// FlywaySteps is the fixed Flyway invocation for one migration file shipped under /work/sql:
// placeholder replacement off (the SQL that runs is the SQL that was analysed), clean disabled,
// history baselined below the target on a lab schema that never saw Flyway, and earlier versioned
// or repeatable migrations applied by previous lab steps tolerated as missing files (for a
// repeatable file also as future versions, since its job holds no versioned file). version is
// the target of a versioned file; "" runs a repeatable (R__) file, which Flyway applies when its
// checksum is new to the schema history.
func FlywaySteps(engine, dbHost, version string) [][]string {
	url := fmt.Sprintf("jdbc:postgresql://%s:5432/%s", dbHost, DBName)
	if engine == EngineMySQL {
		url = fmt.Sprintf("jdbc:mysql://%s:3306/%s?allowPublicKeyRetrieval=true&useSSL=false", dbHost, DBName)
	}
	argv := []string{ToolFlyway, "-url=" + url, "-user=" + DBUser, "-password=" + LabSecretValue,
		"-locations=filesystem:" + RunnerWorkDir + "/sql", "-placeholderReplacement=false", "-cleanDisabled=true",
		"-baselineOnMigrate=true", "-baselineVersion=0", "-outOfOrder=false", "-validateMigrationNaming=true"}
	if version != "" {
		argv = append(argv, "-ignoreMigrationPatterns=*:missing", "-target="+version)
	} else {
		// A repeatable job ships no versioned file, so Flyway sees every applied version as newer
		// than the latest local one ("future"); validation stays on for everything else.
		argv = append(argv, "-ignoreMigrationPatterns=*:missing,*:future")
	}
	return [][]string{append(argv, "migrate")}
}

// FlywayForgetSQL removes a versioned or repeatable script from Flyway's schema history, when
// the history table exists. The lab runs it with a Flyway undo (U) or reverse script: Flyway OSS
// has no undo command, and without the history row a later forward step would see the version as
// applied and skip it. The script name is a validated Flyway file name, the only text inlined.
func FlywayForgetSQL(engine, file string) (string, error) {
	f, ok := releases.ParseFlywayFile(file)
	if !ok || f.Kind == releases.FlywayUndo {
		return "", domain.E(domain.CodeInvalidInput, "%s is not a versioned or repeatable Flyway migration", file)
	}
	if engine == EngineMySQL {
		del := "DELETE FROM flyway_schema_history WHERE script = ''" + f.Script + "''"
		return "SET @rl_fw = (SELECT IF(COUNT(*) > 0, '" + del + "', 'DO 0') FROM information_schema.tables " +
			"WHERE table_schema = DATABASE() AND table_name = 'flyway_schema_history');\n" +
			"PREPARE rl_fw FROM @rl_fw;\nEXECUTE rl_fw;\nDEALLOCATE PREPARE rl_fw;\n", nil
	}
	return "DO $rl$ BEGIN IF to_regclass('flyway_schema_history') IS NOT NULL THEN " +
		"DELETE FROM flyway_schema_history WHERE script = '" + f.Script + "'; END IF; END $rl$;\n", nil
}

// FlywayEnv disables product telemetry (the runner has no egress anyway).
func FlywayEnv() map[string]string {
	return map[string]string{"REDGATE_DISABLE_TELEMETRY": "true", "HOME": "/tmp"}
}

// alembicEnvPy is the platform-owned env.py: online mode against the lab URL from alembic.ini,
// one transaction, no target metadata. The project's own env.py is never run.
const alembicEnvPy = `from alembic import context
from sqlalchemy import create_engine, pool

connectable = create_engine(context.config.get_main_option("sqlalchemy.url"), poolclass=pool.NullPool)
with connectable.connect() as connection:
    context.configure(connection=connection, target_metadata=None)
    with context.begin_transaction():
        context.run_migrations()
`

// AlembicURL is the SQLAlchemy URL of the lab database (psycopg2 and PyMySQL drivers).
func AlembicURL(engine, dbHost string) string {
	if engine == EngineMySQL {
		return fmt.Sprintf("mysql+pymysql://%s:%s@%s:3306/%s", DBUser, LabSecretValue, dbHost, DBName)
	}
	return fmt.Sprintf("postgresql://%s:%s@%s:5432/%s", DBUser, LabSecretValue, dbHost, DBName)
}

// AlembicFiles is the script directory shipped to the runner: a generated alembic.ini and env.py,
// the revision script from the bundle, and a generated empty base placeholder for every revision
// the step starts from (its down revisions, two or more for a merge revision, and its depends_on
// revisions), so the lab schema can be stamped at them.
func AlembicFiles(engine, dbHost, scriptName string, script []byte, startRevisions []string) map[string][]byte {
	ini := "[alembic]\nscript_location = " + RunnerWorkDir + "\nsqlalchemy.url = " + AlembicURL(engine, dbHost) + "\n"
	files := map[string][]byte{
		"alembic.ini":            []byte(ini),
		"env.py":                 []byte(alembicEnvPy),
		"versions/" + scriptName: script,
	}
	for _, r := range startRevisions {
		files["versions/rl_base_"+r+".py"] = []byte(fmt.Sprintf(
			"revision = %q\ndown_revision = None\nbranch_labels = None\ndepends_on = None\n\n\ndef upgrade():\n    pass\n\n\ndef downgrade():\n    pass\n", r))
	}
	return files
}

// AlembicUpgradeSteps stamps the lab schema at every start revision (several heads for a merge
// revision or a depends_on), then upgrades to revision.
func AlembicUpgradeSteps(startRevisions []string, revision string) [][]string {
	ini := RunnerWorkDir + "/alembic.ini"
	stamp := []string{ToolAlembic, "-c", ini, "stamp", "--purge"}
	if len(startRevisions) == 0 {
		stamp = append(stamp, "base")
	}
	return [][]string{append(stamp, startRevisions...), {ToolAlembic, "-c", ini, "upgrade", revision}}
}

// AlembicDowngradeSteps runs downgrade() of the revision: down to its first down revision, which
// for a merge revision unapplies the merge and the other branch's empty base placeholder.
func AlembicDowngradeSteps(downRevisions []string) [][]string {
	target := "base"
	if len(downRevisions) > 0 {
		target = downRevisions[0]
	}
	return [][]string{{ToolAlembic, "-c", RunnerWorkDir + "/alembic.ini", "downgrade", target}}
}

// AlembicEnv keeps Python from writing bytecode on the read-only filesystem.
func AlembicEnv() map[string]string {
	return map[string]string{"PYTHONDONTWRITEBYTECODE": "1", "HOME": "/tmp"}
}

// runnerSeq numbers runner containers and networks within one worker.
var runnerSeq atomic.Int64

// runnerSpec is the container request of a runner: unprivileged, read-only, no capabilities,
// bounded resources, only tmpfs writable, idle until the launcher execs the fixed steps.
func runnerSpec(l *Lab, job ToolJob, network string, n int64) ContainerSpec {
	env := map[string]string{}
	for k, v := range job.Env {
		env[k] = v
	}
	return ContainerSpec{
		Name: fmt.Sprintf("rl-%s-migrate-%d", l.ID, n), Image: job.Image, Env: env, Network: network,
		Entrypoint: []string{"sleep"}, Cmd: []string{"900"},
		Labels:   labels(l.Manifest, l.LeaseEnd, map[string]string{LabelRole: "migration"}),
		MemoryMB: 1024, CPUs: 1, ReadOnly: true, User: RunnerUser,
		Tmpfs: map[string]int{"/tmp": DefaultTmpfsMB / 4, RunnerWorkDir: DefaultTmpfsMB},
	}
}

// tarFiles packs job files (sorted, fixed mode and time) for unpacking under RunnerWorkDir.
func tarFiles(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	dirs := map[string]bool{}
	for p := range files {
		names = append(names, p)
		for d := path.Dir(p); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	sort.Strings(names)
	dl := make([]string, 0, len(dirs))
	for d := range dirs {
		dl = append(dl, d)
	}
	sort.Strings(dl)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	epoch := time.Unix(0, 0)
	for _, d := range dl {
		if err := tw.WriteHeader(&tar.Header{Name: d + "/", Typeflag: tar.TypeDir, Mode: 0o755, ModTime: epoch}); err != nil {
			return nil, err
		}
	}
	for _, p := range names {
		b := files[p]
		if err := tw.WriteHeader(&tar.Header{Name: p, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(b)), ModTime: epoch}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// RunTool runs a migration tool job against the lab database (RL-FR-13).
func (d *DockerRuntime) RunTool(ctx context.Context, l *Lab, job ToolJob) (*ToolResult, error) {
	if err := job.Validate(); err != nil {
		return nil, err
	}
	db := l.ByRole("database")
	if db == nil {
		return nil, domain.E(domain.CodeInvalidInput, "lab %s has no database", l.ID)
	}
	archive, err := tarFiles(job.Files)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "pack %s job files", job.Tool)
	}
	if _, err := d.C.ImageInspect(ctx, job.Image); err != nil {
		return nil, domain.Wrap(domain.CodeInvalidInput, err, "%s runner image", job.Tool)
	}
	n := runnerSeq.Add(1)
	cleanup := func(f func(context.Context)) {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 60*time.Second)
		defer cancel()
		f(cctx)
	}
	// A private internal network: the runner reaches the lab database and nothing else.
	network := fmt.Sprintf("%s-mig-%d", l.Network, n)
	netID, err := d.C.NetworkCreate(ctx, network, true, labels(l.Manifest, l.LeaseEnd, map[string]string{LabelRole: "migration"}))
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "create %s runner network", job.Tool)
	}
	defer cleanup(func(c context.Context) { _ = d.C.NetworkRemove(c, netID) })
	if err := d.C.NetworkConnect(ctx, network, db.ID, nil); err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "attach lab database to %s runner network", job.Tool)
	}
	defer cleanup(func(c context.Context) { _ = d.C.NetworkDisconnect(c, network, db.ID) })
	id, err := d.C.ContainerCreate(ctx, runnerSpec(l, job, network, n))
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "create %s runner", job.Tool)
	}
	defer cleanup(func(c context.Context) { _ = d.C.ContainerRemove(c, id) })
	if err := d.C.ContainerStart(ctx, id); err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "start %s runner", job.Tool)
	}
	r, err := d.C.ExecAs(ctx, id, "", []string{"tar", "-x", "-f", "-", "-C", RunnerWorkDir}, nil, archive)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "unpack %s job files", job.Tool)
	}
	if r.ExitCode != 0 {
		return nil, domain.E(domain.CodeInternal, "unpack %s job files: %s", job.Tool, tail(string(r.Stderr), 300))
	}
	res := &ToolResult{OK: true}
	for _, argv := range job.Steps {
		r, err := d.C.ExecAs(ctx, id, "", argv, nil, nil)
		if err != nil {
			return res, domain.Wrap(domain.CodeInternal, err, "run %s", job.Tool)
		}
		res.Steps = append(res.Steps, ToolStep{Argv: redactArgv(argv), ExitCode: r.ExitCode,
			Output: strings.ReplaceAll(tail(string(r.Stdout)+string(r.Stderr), 2000), LabSecretValue, "***")})
		if r.ExitCode != 0 {
			res.OK = false
			break
		}
	}
	return res, nil
}

// redactArgv hides the ephemeral lab password in recorded argv.
func redactArgv(argv []string) []string {
	out := make([]string, len(argv))
	for i, a := range argv {
		out[i] = strings.ReplaceAll(a, LabSecretValue, "***")
	}
	return out
}
