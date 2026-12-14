//go:build !windows

package bundle

// checkKeyACL is a no-op off Windows: POSIX hosts check the file mode instead.
func checkKeyACL(string) error { return nil }

// restrictKeyACL is a no-op off Windows: the file is created with mode 0600.
func restrictKeyACL(string) error { return nil }
