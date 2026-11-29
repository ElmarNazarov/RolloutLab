// Command rolloutlab is the single RolloutLab binary: CLI, API server, worker and MCP server.
package main

import (
	"os"

	"github.com/rolloutlab/rolloutlab/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:])) }
