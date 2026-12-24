//go:build unix

package cli

import (
	"context"
	"syscall"
	"testing"
	"time"
)

// A real SIGTERM delivered to the process cancels the context Main gives every command.
func TestSIGTERMCancelsCommandContext(t *testing.T) {
	ctx, stop := notifyShutdown(context.Background())
	defer stop()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGTERM did not cancel the command context")
	}
}
