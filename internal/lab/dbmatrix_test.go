package lab

import (
	"archive/tar"
	"bytes"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

func dbInventory(dbImage, url string) *inventory.Inventory {
	return &inventory.Inventory{
		Infrastructure: []inventory.TopoService{{Name: "db", Role: "database", Image: dbImage}},
		Services: []inventory.Service{{Name: "api", Kind: "http", OldImage: "x/api:1", NewImage: "x/api:2", Port: 8080, Health: "/healthz",
			OldEnv: map[string]string{"DATABASE_URL": url}, NewEnv: map[string]string{"DATABASE_URL": url}}},
	}
}

func pins(images ...string) map[string]string {
	m := map[string]string{}
	for _, im := range images {
		m[im] = fakeDigest
	}
	return m
}

// RL-FR-11, RL-NFR-16: the PostgreSQL lab database is parametrised by the topology image; 16 and
// 17 are the certified matrix and produce identical, hardened containers.
func TestPostgresMatrixManifest(t *testing.T) {
	for _, img := range []string{"postgres:16.10-bookworm", "postgres:17.6-bookworm"} {
		inv := dbInventory(img, "postgresql://u:p@db:5432/x")
		m, notes, err := Build("lab-pg", "p", inv, pins(img, "x/api:1", "x/api:2"), 600)
		if err != nil {
			t.Fatalf("%s: %v", img, err)
		}
		db := m.Containers[0]
		if db.Name != DBHost || db.Engine != EnginePostgres || db.Port != 5432 || db.Env["POSTGRES_PASSWORD"] != LabSecretValue || db.Command[0] != "postgres" {
			t.Fatalf("%s: database decl %+v", img, db)
		}
		if len(Unmodeled(notes)) != 0 {
			t.Fatalf("%s: notes %v", img, notes)
		}
		if n := DatabaseNotes(inv, &releases.DatabaseDecl{Engine: "postgres", Version: inventory.Major(strings.TrimPrefix(img, "postgres:"))}); len(n) != 0 {
			t.Fatalf("%s: certified image noted: %v", img, n)
		}
		if got := m.Containers[1].Env["DATABASE_URL"]; got != DSN() {
			t.Fatalf("%s: service DSN %s", img, got)
		}
	}
}

// RL-FR-11, RL-NFR-16, SD-05: versions outside the matrix, untagged images and declarations that
// contradict the topology are UNKNOWN notes; engines without a lab implementation are UNSUPPORTED.
func TestDatabaseProfileNotes(t *testing.T) {
	cases := []struct {
		image    string
		declared *releases.DatabaseDecl
		want     string
	}{
		{"postgres:15.8", nil, "outside the certified lab matrix"},
		{"postgres@sha256:" + strings.Repeat("a", 64), nil, "carries no version tag"},
		{"mysql:5.7", nil, "outside the certified lab matrix"},
		{"postgres:17.6", &releases.DatabaseDecl{Engine: "mysql", Version: "8"}, "project declares mysql"},
		{"postgres:16.4", &releases.DatabaseDecl{Engine: "postgres", Version: "17"}, "project declares postgres 17"},
		{"example/custom-db:1", nil, "not a recognised postgres or mysql image"},
	}
	for _, tc := range cases {
		notes := DatabaseNotes(dbInventory(tc.image, ""), tc.declared)
		if len(notes) == 0 || !strings.Contains(strings.Join(notes, "|"), tc.want) || len(Unmodeled(notes)) != len(notes) {
			t.Fatalf("%s: notes %v, want %q as UNKNOWN", tc.image, notes, tc.want)
		}
	}
	_, _, err := Build("lab-x", "p", dbInventory("mariadb:11.4", ""), pins("mariadb:11.4", "x/api:1", "x/api:2"), 600)
	if domain.CodeOf(err) != domain.CodeUnsupported {
		t.Fatalf("mariadb must be UNSUPPORTED, got %v", err)
	}
}

// RL-FR-11, RL-FR-13: a MySQL 8 lab database gets the same hardening as PostgreSQL: ephemeral
// identity, read-only root filesystem, tmpfs data and runtime dirs, minimal capabilities, fixed
// readiness probes; services get a MySQL URL to it with the lab identity.
func TestMySQLLabDatabase(t *testing.T) {
	img := "mysql:8.4.6"
	inv := dbInventory(img, "mysql+pymysql://root:hunter2@db:3306/shop?password=x")
	m, notes, err := Build("lab-my", "p", inv, pins(img, "x/api:1", "x/api:2"), 600)
	if err != nil {
		t.Fatal(err)
	}
	if len(DatabaseNotes(inv, &releases.DatabaseDecl{Engine: "mysql", Version: "8.4"})) != 0 || len(Unmodeled(notes)) != 0 {
		t.Fatalf("certified mysql noted: %v", notes)
	}
	db := m.Containers[0]
	if db.Name != DBHostMySQL || db.Engine != EngineMySQL || db.Port != 3306 || db.Command[0] != "mysqld" {
		t.Fatalf("mysql decl %+v", db)
	}
	for _, k := range []string{"MYSQL_ROOT_PASSWORD", "MYSQL_PASSWORD"} {
		if db.Env[k] != LabSecretValue {
			t.Fatalf("%s is not the ephemeral lab secret", k)
		}
	}
	if !slices.Contains(db.Command, "--skip-log-bin") {
		t.Fatalf("durability flags: %v", db.Command)
	}
	if got, want := m.Containers[1].Env["DATABASE_URL"], "mysql+pymysql://app:rolloutlab-ephemeral@mysql:3306/app"; got != want {
		t.Fatalf("service URL %s, want %s", got, want)
	}
	l := &Lab{ID: "lab-my", Network: "rl-lab-my", Manifest: m}
	spec := containerSpec(l, db, 0, []string{db.Name}, []string{"/var/lib/mysql"})
	if !spec.ReadOnly || spec.Tmpfs["/var/lib/mysql"] != 1024 || spec.Tmpfs["/var/run/mysqld"] == 0 || !slices.Equal(spec.CapAdd, dbCaps) || spec.User != "" {
		t.Fatalf("mysql container spec %+v", spec)
	}
	probes := databaseReady(EngineMySQL)
	if len(probes) != 2 || probes[0][0] != "mysqladmin" || probes[1][0] != "mysql" || !slices.Contains(probes[1], "SELECT 1") {
		t.Fatalf("mysql probes %v", probes)
	}
	for _, p := range append(probes, databaseReady(EnginePostgres)...) {
		if p[0] == "sh" || p[0] == "bash" {
			t.Fatalf("probe runs a shell: %v", p)
		}
	}
	l.Instances = map[string]*Instance{"x": {Name: "rl-lab-my-mysql", Role: "database", Host: "rl-lab-my-mysql", Engine: EngineMySQL}}
	if got := l.WorkerDSN(); got != "mysql://app:rolloutlab-ephemeral@rl-lab-my-mysql:3306/app" {
		t.Fatalf("worker DSN %s", got)
	}
}

func goodJob() ToolJob {
	return ToolJob{Tool: ToolFlyway, Image: "flyway/flyway@sha256:" + strings.Repeat("b", 64),
		Files: map[string][]byte{"sql/V2__x.sql": []byte("ALTER TABLE t ADD COLUMN c int;")},
		Steps: FlywaySteps(EnginePostgres, "rl-lab-postgres", "2"), Env: FlywayEnv()}
}

// RL-FR-13, RL-NFR-12, SD-05: the launcher refuses runner jobs outside its contract before anything
// is created: mutable images, other programs, path tricks, credentials and oversized input.
func TestToolJobValidate(t *testing.T) {
	if err := goodJob().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(j *ToolJob){
		"tool":          func(j *ToolJob) { j.Tool = "liquibase" },
		"mutable image": func(j *ToolJob) { j.Image = "flyway/flyway:11" },
		"shell argv":    func(j *ToolJob) { j.Steps = [][]string{{"sh", "-c", "flyway migrate"}} },
		"newline arg":   func(j *ToolJob) { j.Steps = [][]string{{"flyway", "-url=x\nrm"}} },
		"no steps":      func(j *ToolJob) { j.Steps = nil },
		"traversal":     func(j *ToolJob) { j.Files = map[string][]byte{"../etc/passwd": nil} },
		"absolute":      func(j *ToolJob) { j.Files = map[string][]byte{"/etc/x": nil} },
		"dotdot inside": func(j *ToolJob) { j.Files = map[string][]byte{"sql/..x/../y": nil} },
		"no files":      func(j *ToolJob) { j.Files = nil },
		"big file":      func(j *ToolJob) { j.Files = map[string][]byte{"sql/V1__a.sql": make([]byte, maxToolFileBytes+1)} },
		"credential":    func(j *ToolJob) { j.Env = map[string]string{"DB_PASSWORD": "hunter2"} },
		"env key":       func(j *ToolJob) { j.Env = map[string]string{"LD_PRELOAD=x": "y"} },
		"too many":      func(j *ToolJob) { j.Steps = [][]string{{"flyway"}, {"flyway"}, {"flyway"}, {"flyway"}, {"flyway"}} },
	}
	for name, mut := range cases {
		j := goodJob()
		mut(&j)
		if err := j.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// RL-FR-13: fixed Flyway and Alembic invocations; the analysed SQL is what runs (placeholders off),
// the project's env.py is never shipped, and the lab schema is stamped at the step's start revision.
func TestToolInvocations(t *testing.T) {
	fw := FlywaySteps(EngineMySQL, "rl-l-mysql", "3.1")
	if len(fw) != 1 || fw[0][0] != ToolFlyway || fw[0][len(fw[0])-1] != "migrate" {
		t.Fatalf("flyway steps %v", fw)
	}
	for _, want := range []string{"-placeholderReplacement=false", "-cleanDisabled=true", "-target=3.1", "-locations=filesystem:/work/sql",
		"-url=jdbc:mysql://rl-l-mysql:3306/app?allowPublicKeyRetrieval=true&useSSL=false"} {
		if !slices.Contains(fw[0], want) {
			t.Fatalf("flyway argv lacks %s: %v", want, fw[0])
		}
	}
	if pg := FlywaySteps(EnginePostgres, "h", "2")[0]; !slices.Contains(pg, "-url=jdbc:postgresql://h:5432/app") {
		t.Fatalf("pg url: %v", pg)
	}
	if rep := FlywaySteps(EnginePostgres, "h", "")[0]; slices.ContainsFunc(rep, func(a string) bool { return strings.HasPrefix(a, "-target") }) || rep[len(rep)-1] != "migrate" {
		t.Fatalf("repeatable flyway steps must not target a version: %v", rep)
	}
	// Without versioned files in the job every applied version is "future" to Flyway; only the
	// repeatable step tolerates it, versioned steps keep validating future versions.
	if rep := FlywaySteps(EnginePostgres, "h", "")[0]; !slices.Contains(rep, "-ignoreMigrationPatterns=*:missing,*:future") {
		t.Fatalf("repeatable flyway steps must tolerate applied versions absent locally: %v", rep)
	}
	if v := FlywaySteps(EnginePostgres, "h", "2")[0]; !slices.Contains(v, "-ignoreMigrationPatterns=*:missing") || strings.Contains(strings.Join(v, " "), "future") {
		t.Fatalf("versioned flyway steps: %v", v)
	}
	files := AlembicFiles(EnginePostgres, "rl-l-postgres", "c3_contract.py", []byte("revision = 'c3'"), []string{"b2"})
	if !strings.Contains(string(files["alembic.ini"]), "sqlalchemy.url = postgresql://app:rolloutlab-ephemeral@rl-l-postgres:5432/app") ||
		string(files["versions/c3_contract.py"]) != "revision = 'c3'" || !strings.Contains(string(files["versions/rl_base_b2.py"]), "revision = \"b2\"") ||
		string(files["env.py"]) != alembicEnvPy {
		t.Fatalf("alembic files %v", files)
	}
	if f := AlembicFiles(EngineMySQL, "h", "a.py", nil, nil); len(f) != 3 {
		t.Fatalf("base revision must not get a placeholder: %v", f)
	}
	merge := AlembicFiles(EnginePostgres, "h", "m1.py", nil, []string{"a1", "b1", "d1"})
	for _, r := range []string{"a1", "b1", "d1"} {
		if !strings.Contains(string(merge["versions/rl_base_"+r+".py"]), "down_revision = None") {
			t.Fatalf("merge placeholder %s missing: %v", r, merge)
		}
	}
	if up := AlembicUpgradeSteps([]string{"a1", "b1", "d1"}, "m1"); !slices.Equal(up[0][3:], []string{"stamp", "--purge", "a1", "b1", "d1"}) || !slices.Equal(up[1][3:], []string{"upgrade", "m1"}) {
		t.Fatalf("merge upgrade steps %v", up)
	}
	if d := AlembicDowngradeSteps([]string{"a1", "b1"}); !slices.Equal(d[0][3:], []string{"downgrade", "a1"}) {
		t.Fatalf("merge downgrade %v", d)
	}
	if up := AlembicUpgradeSteps(nil, "f1"); !slices.Equal(up[0][3:], []string{"stamp", "--purge", "base"}) {
		t.Fatalf("base upgrade %v", up)
	}
	if !strings.HasPrefix(AlembicURL(EngineMySQL, "h"), "mysql+pymysql://") {
		t.Fatal("mysql alembic url")
	}
	up := AlembicUpgradeSteps([]string{"b2"}, "c3")
	if !slices.Equal(up[0], []string{"alembic", "-c", "/work/alembic.ini", "stamp", "--purge", "b2"}) || !slices.Equal(up[1][3:], []string{"upgrade", "c3"}) {
		t.Fatalf("upgrade steps %v", up)
	}
	if d := AlembicDowngradeSteps(nil); d[0][len(d[0])-1] != "base" {
		t.Fatalf("downgrade %v", d)
	}
	j := ToolJob{Tool: ToolAlembic, Image: fakeDigest, Files: files, Steps: up, Env: AlembicEnv()}
	if err := j.Validate(); err != nil {
		t.Fatalf("alembic job: %v", err)
	}
}

// RL-FR-13: undoing a Flyway step removes its script from the schema history (only if the
// history exists), so the version is pending again; names that are not Flyway files are refused.
func TestFlywayForgetSQL(t *testing.T) {
	pg, err := FlywayForgetSQL(EnginePostgres, "db/V3__contract.sql")
	if err != nil || !strings.Contains(pg, "to_regclass('flyway_schema_history') IS NOT NULL") || !strings.Contains(pg, "DELETE FROM flyway_schema_history WHERE script = 'V3__contract.sql'") {
		t.Fatalf("postgres: %q %v", pg, err)
	}
	my, err := FlywayForgetSQL(EngineMySQL, "R__orders_view.sql")
	if err != nil || !strings.Contains(my, "table_name = 'flyway_schema_history'") || !strings.Contains(my, "script = ''R__orders_view.sql''") || !strings.Contains(my, "EXECUTE rl_fw") {
		t.Fatalf("mysql: %q %v", my, err)
	}
	for _, bad := range []string{"V3__x'; DROP TABLE t; --.sql", "contract.sql", "U3__undo.sql"} {
		if _, err := FlywayForgetSQL(EnginePostgres, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// RL-FR-13, RL-NFR-12: runner containers are unprivileged, read-only, capability-free, idle until
// the fixed steps are executed, and attached only to their private network.
func TestRunnerContainerHardening(t *testing.T) {
	l := &Lab{ID: "lab-r", Network: "rl-lab-r", Manifest: Manifest{LabID: "lab-r", Project: "p"}}
	spec := runnerSpec(l, goodJob(), "rl-lab-r-mig-7", 7)
	if spec.User != RunnerUser || !spec.ReadOnly || len(spec.CapAdd) != 0 || spec.Network != "rl-lab-r-mig-7" ||
		!slices.Equal(spec.Entrypoint, []string{"sleep"}) || spec.Tmpfs[RunnerWorkDir] == 0 || spec.Labels[LabelLab] != "lab-r" || spec.Labels[LabelRole] != "migration" {
		t.Fatalf("runner spec %+v", spec)
	}
	body := createBody(spec)
	host := body["HostConfig"].(map[string]any)
	if host["Privileged"] != false || host["ReadonlyRootfs"] != true || !slices.Equal(host["CapDrop"].([]string), []string{"ALL"}) ||
		len(host["Binds"].([]string)) != 0 || body["User"] != RunnerUser || !slices.Equal(body["Entrypoint"].([]string), []string{"sleep"}) {
		t.Fatalf("create body %+v", body)
	}
	if got := redactArgv([]string{"-password=" + LabSecretValue}); got[0] != "-password=***" {
		t.Fatalf("redaction %v", got)
	}
}

// RL-FR-13: job files are packed deterministically with plain modes under their relative paths.
func TestTarFiles(t *testing.T) {
	b, err := tarFiles(map[string][]byte{"versions/a.py": []byte("x"), "alembic.ini": []byte("y")})
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := tarFiles(map[string][]byte{"alembic.ini": []byte("y"), "versions/a.py": []byte("x")})
	if !bytes.Equal(b, b2) {
		t.Fatal("archive not deterministic")
	}
	tr := tar.NewReader(bytes.NewReader(b))
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Mode&0o7022 != 0 {
			t.Fatalf("%s mode %o", h.Name, h.Mode)
		}
		names = append(names, h.Name)
	}
	if !slices.Equal(names, []string{"versions/", "alembic.ini", "versions/a.py"}) {
		t.Fatalf("entries %v", names)
	}
}
