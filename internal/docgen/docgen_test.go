package docgen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const repo = "../.."

// TestReferenceIsCurrent fails when docs/reference differs from what the code generates
// (RL-NFR-20, SD-04). Fix: just docs-reference (go run ./internal/docgen/gen).
func TestReferenceIsCurrent(t *testing.T) {
	files, err := Generate(repo)
	if err != nil {
		t.Fatal(err)
	}
	if stale := Stale(repo, files); len(stale) > 0 {
		t.Fatalf("not current, run just docs-reference: %v", stale)
	}
}

func TestReferenceCoversTheCode(t *testing.T) {
	files, err := Generate(repo)
	if err != nil {
		t.Fatal(err)
	}
	doc := map[string]string{}
	for _, f := range files {
		doc[f.Name] = f.Content
	}
	for _, want := range []string{"## rolloutlab rehearse", "## rolloutlab release pin", "`--approve`", "`-o, --output`"} {
		if !strings.Contains(doc["cli.md"], want) {
			t.Errorf("cli.md lacks %q", want)
		}
	}
	for _, want := range []string{"### POST /projects/{project}/campaigns", "| `APPROVAL_REQUIRED` | `https://rolloutlab.io/problems/approval_required` | 409 | 2 |"} {
		if !strings.Contains(doc["api.md"], want) {
			t.Errorf("api.md lacks %q", want)
		}
	}
	for _, want := range []string{"`ROLLOUTLAB_HOME`", "`ROLLOUTLAB_CAS_S3_SECRET_KEY_FILE`", "`ROLLOUTLAB_PITR_S3_ENDPOINT`", "`worker.kube.labNodeSelector`", "`maxQueuedPerProject`"} {
		if !strings.Contains(doc["config.md"], want) {
			t.Errorf("config.md lacks %q", want)
		}
	}
	for _, want := range []string{"| 4 | `ExitInconclusive`", "| `TESTED_PASS` |", "| `MODEL_ONLY` |", "`INCONCLUSIVE`, exit 4", "`OBSERVED_UNSAFE`, exit 3", "`INFRA_ERROR`, exit 5", "| `NOT_RUN` |", "| `UNKNOWN` |", "`TESTED_PASS`, exit 0"} {
		if !strings.Contains(doc["exit-codes.md"], want) {
			t.Errorf("exit-codes.md lacks %q", want)
		}
	}
}

func TestEnvScanFindsNewVariables(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("cmd/x/main.go", "package main\nimport \"os\"\nconst k = \"ROLLOUTLAB_NEW_THING\"\nfunc main() { _ = os.Getenv(\"OTHER_VAR\"); _ = os.Getenv(k) }\n")
	write("cmd/x/main_test.go", "package main\nconst t = \"ROLLOUTLAB_TEST_ONLY\"\n")
	write("internal/storage/s3.go", "package storage\nfunc S(prefix string, getenv func(string) string) { getenv(prefix + \"BUCKET\"); secretFromEnv(prefix+\"KEY\", getenv) }\nfunc secretFromEnv(n string, g func(string) string) string { return g(n + \"_FILE\") }\n")
	write("internal/boot/boot.go", "package boot\nconst p = \"ROLLOUTLAB_X_S3_\"\n")
	found, err := scanEnv(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ROLLOUTLAB_NEW_THING", "OTHER_VAR", "ROLLOUTLAB_X_S3_BUCKET", "ROLLOUTLAB_X_S3_KEY", "ROLLOUTLAB_X_S3_KEY_FILE"} {
		if _, ok := found[want]; !ok {
			t.Errorf("scan missed %s: %v", want, found)
		}
	}
	if _, ok := found["ROLLOUTLAB_TEST_ONLY"]; ok {
		t.Error("test files must not count")
	}
	undoc, _ := envCoverage(found)
	if len(undoc) == 0 {
		t.Error("new variables must be reported as undocumented")
	}
}

func TestMeaningsMustCoverEveryConstant(t *testing.T) {
	if err := covered("verdict", []constInfo{{"X", "BRAND_NEW"}}, verdictMeanings, func(c constInfo) string { return c.Value }); err == nil {
		t.Error("an undocumented verdict must fail")
	}
	if err := covered("verdict", nil, map[string]string{"GONE": "x"}, func(c constInfo) string { return c.Value }); err == nil {
		t.Error("a documented verdict that is no longer declared must fail")
	}
}

func TestHelmValues(t *testing.T) {
	out, err := HelmValues([]byte("# Top comment\na:\n  b: 1   # line\n  c: \"\"\nlist: [1, 2]\nm: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"| `a` | — | Top comment |", "| `a.b` | `1` | line |", "| `a.c` | `\"\"` |", "| `list` | `[1, 2]` |", "| `m` | `{}` |"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}
