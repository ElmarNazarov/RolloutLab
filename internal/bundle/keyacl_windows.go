//go:build windows

package bundle

import (
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// checkKeyACL refuses a signing key whose DACL lets anyone but its owner, SYSTEM or
// Administrators read it or change its permissions (RL-FR-27; the Windows counterpart of the
// POSIX 0600 check).
func checkKeyACL(p string) error {
	sd, err := windows.GetNamedSecurityInfo(p, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return domain.Wrap(domain.CodePolicyDenied, err, "signing key %s: cannot read its ACL", p)
	}
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return domain.E(domain.CodePolicyDenied, "signing key %s: cannot read its owner", p)
	}
	dacl, _, err := sd.DACL()
	present := err == nil && dacl != nil
	var entries []aclEntry
	if present {
		for i := uint32(0); i < uint32(dacl.AceCount); i++ {
			var ace *windows.ACCESS_ALLOWED_ACE
			if err := windows.GetAce(dacl, i, &ace); err != nil {
				return domain.Wrap(domain.CodePolicyDenied, err, "signing key %s: cannot read its ACL", p)
			}
			e := aclEntry{Mask: uint32(ace.Mask), InheritOnly: ace.Header.AceFlags&windows.INHERIT_ONLY_ACE != 0}
			switch ace.Header.AceType {
			case windows.ACCESS_ALLOWED_ACE_TYPE:
				e.Allow = true
			case windows.ACCESS_DENIED_ACE_TYPE:
			default:
				// Object or callback ACEs on a plain key file are unexpected: refuse rather than guess.
				return domain.E(domain.CodePolicyDenied, "signing key %s: unsupported ACE type %d in its ACL", p, ace.Header.AceType)
			}
			e.SID = (*windows.SID)(unsafe.Pointer(&ace.SidStart)).String()
			entries = append(entries, e)
		}
	}
	if problem := keyACLProblem(owner.String(), present, entries); problem != "" {
		return domain.E(domain.CodePolicyDenied, "signing key %s is readable by others: %s (allow only the owner, SYSTEM and Administrators)", p, problem)
	}
	return nil
}

// restrictKeyACL gives a new key file a protected DACL: OWNER RIGHTS, SYSTEM and Administrators.
func restrictKeyACL(p string) error {
	sd, err := windows.SecurityDescriptorFromString(keyDACL)
	if err != nil {
		return err
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(p, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}
