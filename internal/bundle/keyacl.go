package bundle

import "fmt"

// aclEntry is one access control entry of a file's DACL, reduced to what the signing-key check
// needs (RL-FR-27).
type aclEntry struct {
	SID         string
	Allow       bool   // allow ACE (deny ACEs never widen access)
	Mask        uint32 // access mask
	InheritOnly bool   // applies to children only, not to the file itself
}

// Access rights that let a principal read (or take over) the file.
const (
	fileReadData   = 0x00000001
	readControl    = 0x00020000 // not a data read; allowed
	writeDAC       = 0x00040000
	writeOwner     = 0x00080000
	genericAll     = 0x10000000
	genericRead    = 0x80000000
	maximumAllowed = 0x02000000
	keyReadMask    = fileReadData | writeDAC | writeOwner | genericAll | genericRead | maximumAllowed
)

// trustedKeySIDs may always access the signing key besides its owner: LocalSystem, the built-in
// Administrators group and OWNER RIGHTS.
var trustedKeySIDs = map[string]bool{"S-1-5-18": true, "S-1-5-32-544": true, "S-1-3-4": true}

// keyACLProblem reports why a DACL exposes the signing key, or "" when only the owner, SYSTEM and
// Administrators can read it or change its permissions. A missing (nil) DACL grants everyone full
// access and is refused.
func keyACLProblem(owner string, daclPresent bool, entries []aclEntry) string {
	if !daclPresent {
		return "it has no DACL (everyone has full access)"
	}
	for _, e := range entries {
		if !e.Allow || e.InheritOnly || e.Mask&keyReadMask == 0 {
			continue
		}
		if e.SID == owner || trustedKeySIDs[e.SID] {
			continue
		}
		return fmt.Sprintf("its DACL grants %s access mask %#x", e.SID, e.Mask)
	}
	return ""
}

// keyDACL is the SDDL of the DACL a newly created signing key gets on Windows: protected (no
// inherited entries), full control for OWNER RIGHTS, LocalSystem and Administrators only.
const keyDACL = "D:P(A;;FA;;;OW)(A;;FA;;;SY)(A;;FA;;;BA)"
