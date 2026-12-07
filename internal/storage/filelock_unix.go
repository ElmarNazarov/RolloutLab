//go:build unix

package storage

import (
	"errors"
	"os"
	"syscall"
)

// lockFile takes a non-blocking exclusive advisory lock on f (flock). The lock belongs to the
// open file description, so it also conflicts with a second open in the same process, and the
// kernel releases it when the process exits (no stale lock after a crash).
func lockFile(f *os.File) error {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// lockContended reports whether a lockFile error means another holder has the lock.
func lockContended(err error) bool {
	return errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN)
}
