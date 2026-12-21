// Package examples embeds the reference projects so `rolloutlab init` works offline.
package examples

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/rolloutlab/rolloutlab/examples/internal/modarchive"
)

//go:generate go run ./internal/mkarchive modules.tar.gz grpc-contracts warehouse-go warehouse-go-kafka

// FS holds the reference projects without nested Go modules: the fictional FastAPI warehouse
// (old/new API, migrations, invariants, workload) and the NestJS projects.
//
//go:embed all:warehouse all:warehouse-nestjs all:warehouse-nestjs-worker
var FS embed.FS

// modules is the tar.gz of the projects whose sources are Go modules of their own (go:embed cannot
// embed a directory with a go.mod); go generate ./examples rebuilds it and a test keeps it equal to
// the source tree.
//
//go:embed modules.tar.gz
var modules []byte

// ArchivedDirs are the example directories packed in modules.tar.gz.
var ArchivedDirs = []string{"grpc-contracts", "warehouse-go", "warehouse-go-kafka"}

// Example is a reference project `rolloutlab init --example` can create.
type Example struct {
	Name        string
	Description string
	// Hints are extra commands to run after init (images without a build context in the registry).
	Hints []string
}

// Examples lists every project init offers (RL-FR-12).
var Examples = []Example{
	{Name: "warehouse", Description: "FastAPI orders API moving orders.status to orders.shipping_status (compose-pg)"},
	{Name: "warehouse-go", Description: "Go net/http API and RabbitMQ import worker, same scenario (compose-pg-rabbitmq)"},
	{Name: "warehouse-go-kafka", Description: "Go net/http API and Kafka import worker in a consumer group, same scenario (compose-pg-kafka)"},
	{Name: "warehouse-nestjs", Description: "NestJS orders API, same scenario (compose-pg)"},
	{Name: "warehouse-nestjs-worker", Description: "NestJS API and NestJS RabbitMQ import worker, same scenario (compose-pg-rabbitmq)"},
	{Name: "grpc-orders", Description: "FastAPI warehouse plus the gRPC orders service moving to a wire-breaking v2 (compose-pg)",
		Hints: []string{
			"docker build --build-arg VERSION=v1 -t rolloutlab-example/grpc-orders:v1 {dir}/grpc/app",
			"docker build --build-arg VERSION=v2 -t rolloutlab-example/grpc-orders:v2 {dir}/grpc/app",
		}},
}

// Names returns the example names in the order init lists them.
func Names() []string {
	out := make([]string, len(Examples))
	for i, e := range Examples {
		out[i] = e.Name
	}
	return out
}

// Lookup returns the named example.
func Lookup(name string) (Example, bool) {
	for _, e := range Examples {
		if e.Name == name {
			return e, true
		}
	}
	return Example{}, false
}

// Files returns the named example's files keyed by slash path relative to the project root.
func Files(name string) (map[string][]byte, error) {
	if _, ok := Lookup(name); !ok {
		return nil, fmt.Errorf("unknown example %q (one of %s)", name, strings.Join(Names(), ", "))
	}
	if name == "grpc-orders" {
		return grpcOrders()
	}
	return dirFiles(name)
}

// dirFiles reads one example directory from the plain embed or the module archive.
func dirFiles(dir string) (map[string][]byte, error) {
	out := map[string][]byte{}
	for _, d := range ArchivedDirs {
		if d != dir {
			continue
		}
		all, err := modarchive.Read(modules)
		if err != nil {
			return nil, fmt.Errorf("embedded example archive: %w", err)
		}
		for p, b := range all {
			if rel, ok := strings.CutPrefix(p, dir+"/"); ok {
				out[rel] = b
			}
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("embedded example archive has no %s", dir)
		}
		return out, nil
	}
	sub, err := fs.Sub(FS, dir)
	if err != nil {
		return nil, err
	}
	err = fs.WalkDir(sub, ".", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		b, err := fs.ReadFile(sub, p)
		out[p] = b
		return err
	})
	return out, err
}

// grpcOrders composes the warehouse project with the gRPC example service (examples/grpc-contracts,
// copied to grpc/) as a second service under test moving from v1 to the wire-breaking v2, the
// composition the gRPC lab tests use (RL-FR-15).
func grpcOrders() (map[string][]byte, error) {
	out, err := dirFiles("warehouse")
	if err != nil {
		return nil, err
	}
	g, err := dirFiles("grpc-contracts")
	if err != nil {
		return nil, err
	}
	for p, b := range g {
		out["grpc/"+p] = b
	}
	const svc = `  orders-grpc:
    image: rolloutlab-example/grpc-orders:%s
    deploy:
      replicas: 2
      update_config: {parallelism: 1, order: start-first}
    labels:
      rolloutlab.io/kind: http
      rolloutlab.io/protocol: grpc
      rolloutlab.io/port: "50051"
      rolloutlab.io/owner: team-orders
`
	edits := []struct{ file, old, new string }{
		{"grpc/contracts/orders-grpc-v1.yaml", "service: api", "service: orders-grpc"},
		{"grpc/contracts/orders-grpc-v2.yaml", "service: api", "service: orders-grpc"},
		{"grpc/contracts/orders-grpc-v2-compatible.yaml", "service: api", "service: orders-grpc"},
		{"rolloutlab.yaml", "contracts: [contracts/*.yaml]", "contracts: [contracts/*.yaml, grpc/contracts/orders-grpc-v1.yaml, grpc/contracts/orders-grpc-v2.yaml]"},
		{"rolloutlab.yaml", "images:\n", "images:\n  - {ref: grpc-orders-v1, image: \"rolloutlab-example/grpc-orders:v1\"}\n  - {ref: grpc-orders-v2, image: \"rolloutlab-example/grpc-orders:v2\"}\n"},
		{"release.yaml", "services: [api]", "services: [api, orders-grpc]"},
		{"release.yaml", "contracts: [orders-api-v1, orders-api-v2]", "contracts: [orders-api-v1, orders-api-v2, orders-grpc-v1, orders-grpc-v2]"},
	}
	for _, e := range edits {
		s := string(out[e.file])
		if !strings.Contains(s, e.old) {
			return nil, fmt.Errorf("grpc-orders: %s lacks %q", e.file, e.old)
		}
		out[e.file] = []byte(strings.Replace(s, e.old, e.new, 1))
	}
	for v, f := range map[string]string{"v1": "deploy/compose.v1.yaml", "v2": "deploy/compose.v2.yaml"} {
		out[f] = append(out[f], strings.ReplaceAll(svc, "%s", v)...)
	}
	return out, nil
}

// Write materialises the named example into dir. Existing files are never overwritten.
func Write(name, dir string) error {
	files, err := Files(name)
	if err != nil {
		return err
	}
	names := make([]string, 0, len(files))
	for p := range files {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		dst := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		f, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		if _, err := f.Write(files[p]); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	}
	return nil
}
