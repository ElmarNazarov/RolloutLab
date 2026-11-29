// Command worker runs `rolloutlab worker` (separate OCI image entry point, §10).
package main

import (
	"os"

	"github.com/rolloutlab/rolloutlab/internal/cli"
)

func main() { os.Exit(cli.Main(append([]string{"worker"}, os.Args[1:]...))) }
