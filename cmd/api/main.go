// Command api runs `rolloutlab serve` (separate OCI image entry point, §10).
package main

import (
	"os"

	"github.com/rolloutlab/rolloutlab/internal/cli"
)

func main() { os.Exit(cli.Main(append([]string{"serve"}, os.Args[1:]...))) }
