// Package examples embeds the reference projects so `rolloutlab init` works offline.
package examples

import "embed"

// FS holds the fictional warehouse project (old/new API, migrations, invariants, workload).
//
//go:embed all:warehouse
var FS embed.FS
