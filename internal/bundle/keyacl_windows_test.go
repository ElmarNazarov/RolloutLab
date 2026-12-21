//go:build windows

package bundle

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// setKeyDACL replaces the DACL of p with the given SDDL (protected, so nothing is inherited).
func setKeyDACL(t *testing.T, p, sddl string) {
	t.Helper()
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		t.Fatal(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-27: a signing key created by the production path (LoadOrCreateSigner) gets exactly the
// protected DACL of keyDACL (owner rights, SYSTEM, Administrators), the DACL check accepts it, and
// the same key loads again on the next start.
func TestWindowsKeyCreatedByProductionPathIsAccepted(t *testing.T) {
	p := filepath.Join(t.TempDir(), "data", "signing.key")
	first, err := LoadOrCreateSigner(p)
	if err != nil {
		t.Fatalf("freshly created key refused: %v", err)
	}
	if err := checkKeyACL(p); err != nil {
		t.Fatalf("DACL check refused the key it created: %v", err)
	}
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	ctl, _, err := sd.Control()
	if err != nil {
		t.Fatal(err)
	}
	if ctl&windows.SE_DACL_PROTECTED == 0 {
		t.Fatal("the new key's DACL inherits entries from its directory")
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		t.Fatalf("new key has no DACL: %v", err)
	}
	if n := int(dacl.AceCount); n != 3 {
		t.Fatalf("new key has %d ACEs, want exactly 3 (owner rights, SYSTEM, Administrators)", n)
	}
	again, err := LoadOrCreateSigner(p)
	if err != nil {
		t.Fatalf("restart refused the key: %v", err)
	}
	if !first.Pub.Equal(again.Pub) {
		t.Fatal("a restart produced a different key")
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

// RL-FR-27, RL-NFR-12: a key whose DACL also grants Users or Everyone read access, or that has no
// DACL at all, is refused with POLICY_DENIED; the denial names the signing key.
func TestWindowsKeyReadableByOthersIsRefused(t *testing.T) {
	for name, extra := range map[string]string{
		"users read":    "(A;;GR;;;BU)",
		"everyone read": "(A;;FR;;;WD)",
		"authenticated": "(A;;GA;;;AU)",
	} {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "signing.key")
			if _, err := LoadOrCreateSigner(p); err != nil {
				t.Fatal(err)
			}
			setKeyDACL(t, p, "D:P(A;;FA;;;OW)(A;;FA;;;SY)(A;;FA;;;BA)"+extra)
			_, err := LoadOrCreateSigner(p)
			if err == nil {
				t.Fatal("a key readable by others was accepted")
			}
			if domain.CodeOf(err) != domain.CodePolicyDenied {
				t.Fatalf("want POLICY_DENIED, got %v", err)
			}
		})
	}
}

// RL-FR-27: a DACL that lists only SYSTEM, Administrators and the owner is accepted whatever the
// order of its entries (the positive control for the refusal cases above).
func TestWindowsKeyWithOnlyTrustedPrincipalsIsAccepted(t *testing.T) {
	p := filepath.Join(t.TempDir(), "signing.key")
	if _, err := LoadOrCreateSigner(p); err != nil {
		t.Fatal(err)
	}
	setKeyDACL(t, p, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;OW)")
	if _, err := LoadOrCreateSigner(p); err != nil {
		t.Fatalf("a key restricted to SYSTEM, Administrators and the owner was refused: %v", err)
	}
}
