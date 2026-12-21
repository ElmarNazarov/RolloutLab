package examples

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/rolloutlab/rolloutlab/examples/internal/modarchive"
	"github.com/rolloutlab/rolloutlab/internal/inventory"
	"github.com/rolloutlab/rolloutlab/internal/releases"
)

// RL-FR-12: the embedded module archive is exactly the example tree (every file, same bytes);
// after editing grpc-contracts, warehouse-go or warehouse-go-kafka run `go generate ./examples`.
func TestModulesArchiveMatchesSourceTree(t *testing.T) {
	want, err := modarchive.Collect(".", ArchivedDirs)
	if err != nil {
		t.Fatal(err)
	}
	got, err := modarchive.Read(modules)
	if err != nil {
		t.Fatal(err)
	}
	var diff []string
	for p, b := range want {
		if g, ok := got[p]; !ok {
			diff = append(diff, "missing "+p)
		} else if !bytes.Equal(g, b) {
			diff = append(diff, "differs "+p)
		}
	}
	for p := range got {
		if _, ok := want[p]; !ok {
			diff = append(diff, "stale "+p)
		}
	}
	sort.Strings(diff)
	if len(diff) > 0 {
		t.Fatalf("modules.tar.gz is out of date (run go generate ./examples): %v", diff)
	}
	for _, m := range []string{"warehouse-go/app/v1/go.mod", "warehouse-go/worker/v2/go.sum", "warehouse-go-kafka/worker/v1/go.mod", "grpc-contracts/app/go.mod"} {
		if _, ok := got[m]; !ok {
			t.Fatalf("archive lacks nested module file %s", m)
		}
	}
}

// RL-FR-12: the archive builder is deterministic and the reader refuses unsafe entries.
func TestModArchiveRoundTripAndSafety(t *testing.T) {
	files := map[string][]byte{"a/go.mod": []byte("module x\n"), "a/b/main.go": []byte("package main\n")}
	b1, err := modarchive.Build(files)
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := modarchive.Build(files)
	if !bytes.Equal(b1, b2) {
		t.Fatal("archive is not deterministic")
	}
	got, err := modarchive.Read(b1)
	if err != nil || len(got) != 2 || string(got["a/go.mod"]) != "module x\n" {
		t.Fatalf("round trip: %v %v", got, err)
	}
	for _, bad := range []string{"../x", "/etc/x", "a/../../x", "a//b"} {
		b, err := modarchive.Build(map[string][]byte{bad: []byte("x")})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := modarchive.Read(b); err == nil {
			t.Fatalf("entry %q accepted", bad)
		}
	}
}

// RL-FR-12, RL-FR-15: every example init offers materialises into a loadable registry with its
// sources (nested go.mod files and npm lockfiles restored), the release builds an inventory, and
// writing over existing files is refused.
func TestEveryExampleWrites(t *testing.T) {
	for _, e := range Examples {
		t.Run(e.Name, func(t *testing.T) {
			dir := t.TempDir()
			if err := Write(e.Name, dir); err != nil {
				t.Fatal(err)
			}
			reg, err := releases.LoadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			spec, ok := reg.Releases["release.yaml"]
			if !ok {
				t.Fatal("no release.yaml")
			}
			inv, err := inventory.Build(reg, spec, inventory.Options{})
			if err != nil {
				t.Fatal(err)
			}
			for _, im := range reg.Project.Images {
				if im.Build == nil {
					continue
				}
				ctx := filepath.Join(dir, filepath.FromSlash(im.Build.Context))
				if _, err := os.Stat(filepath.Join(ctx, "Dockerfile")); err != nil {
					t.Fatalf("image %s: build context incomplete: %v", im.Ref, err)
				}
				_, errMod := os.Stat(filepath.Join(ctx, "go.mod"))
				_, errSum := os.Stat(filepath.Join(ctx, "go.sum"))
				_, errPkg := os.Stat(filepath.Join(ctx, "package-lock.json"))
				_, errReq := os.Stat(filepath.Join(ctx, "requirements.txt"))
				if !(errMod == nil && errSum == nil) && errPkg != nil && errReq != nil {
					entries, _ := os.ReadDir(ctx)
					var names []string
					for _, x := range entries {
						names = append(names, x.Name())
					}
					if !strings.HasPrefix(e.Name, "warehouse") || e.Name == "warehouse-go" || e.Name == "warehouse-go-kafka" || strings.HasPrefix(e.Name, "warehouse-nestjs") {
						t.Fatalf("image %s: no pinned dependency manifest in %v", im.Ref, names)
					}
				}
			}
			if e.Name == "grpc-orders" && (len(inv.RPC) != 1 || inv.RPC[0].Service != "orders-grpc") {
				t.Fatalf("grpc compatibility not computed: %+v", inv.RPC)
			}
			if err := Write(e.Name, dir); err == nil {
				t.Fatal("writing over an existing example must fail")
			}
		})
	}
	if _, err := Files("nope"); err == nil || !strings.Contains(err.Error(), "warehouse-go-kafka") {
		t.Fatalf("unknown example: %v", err)
	}
}
