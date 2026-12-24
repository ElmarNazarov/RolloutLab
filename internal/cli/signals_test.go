package cli

import (
	"os"
	"slices"
	"syscall"
	"testing"
)

// RL-NFR-10, specification 17.4 graceful drain: Kubernetes, Docker and systemd stop a process with
// SIGTERM. It must end the command context (the worker then releases its lease and tears down its lab,
// TestShutdownMarksLeaseReleased) instead of killing the process mid-campaign.
func TestShutdownSignalsIncludeSIGTERM(t *testing.T) {
	if !slices.Contains(shutdownSignals, os.Signal(syscall.SIGTERM)) || !slices.Contains(shutdownSignals, os.Interrupt) {
		t.Fatalf("shutdown signals %v, want SIGTERM and Interrupt", shutdownSignals)
	}
}
