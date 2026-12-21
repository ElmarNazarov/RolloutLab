// Command mkarchive rebuilds examples/modules.tar.gz from the example projects that contain nested
// Go modules (run through go generate ./examples).
package main

import (
	"log"
	"os"

	"github.com/rolloutlab/rolloutlab/examples/internal/modarchive"
)

func main() {
	if len(os.Args) < 3 {
		log.Fatal("usage: mkarchive <output> <dir>...")
	}
	files, err := modarchive.Collect(".", os.Args[2:])
	if err != nil {
		log.Fatal(err)
	}
	b, err := modarchive.Build(files)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(os.Args[1], b, 0o644); err != nil {
		log.Fatal(err)
	}
}
