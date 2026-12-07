//go:build !unix && !windows

package storage

import "os"

// lockFile is a no-op where the platform has no advisory file locks: the single-process guarantee is
// NOT enforced there, and the store relies on the documented single-process rule for a personal-mode
// data dir (supported platforms are unix and windows, where the lock is enforced).
func lockFile(*os.File) error { return nil }

// lockContended is never true: lockFile never fails here.
func lockContended(error) bool { return false }
