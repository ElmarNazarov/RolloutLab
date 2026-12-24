// Command gen writes the generated reference documentation (docs/reference/{cli,api,config,
// exit-codes}.md) from the code, or with -check lists the files that are not current and exits 1.
//
//	go run ./internal/docgen/gen          # write
//	go run ./internal/docgen/gen -check   # CI: fail when a committed file is stale
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/rolloutlab/rolloutlab/internal/docgen"
)

func main() {
	root := flag.String("root", ".", "repository root")
	check := flag.Bool("check", false, "only check that the committed files are current")
	flag.Parse()
	files, err := docgen.Generate(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, "docgen:", err)
		os.Exit(1)
	}
	if *check {
		if stale := docgen.Stale(*root, files); len(stale) > 0 {
			fmt.Fprintf(os.Stderr, "not current (run just docs-reference): %v\n", stale)
			os.Exit(1)
		}
		fmt.Println("reference documentation is current")
		return
	}
	for _, f := range files {
		p := filepath.Join(*root, docgen.Dir, f.Name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := os.WriteFile(p, []byte(f.Content), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println("wrote", filepath.ToSlash(filepath.Join(docgen.Dir, f.Name)))
	}
}
