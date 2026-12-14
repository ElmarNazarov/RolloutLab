package bundle

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/schemas"
)

func signer(t *testing.T) *Signer {
	s, err := LoadOrCreateSigner(filepath.Join(t.TempDir(), "k", "signing.key"))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sample() Manifest {
	return Manifest{Project: "demo-order", CampaignID: "cmp_1", CandidateID: "cand-01",
		ReleaseSpecDigest: "sha256:" + strings.Repeat("a", 64), IRDigest: "sha256:" + strings.Repeat("b", 64),
		Verdict: "TESTED_PASS", Engine: map[string]string{"planner": "0.1.0"},
		Recovery: []RecoveryRef{{Checkpoint: 2, Action: "rollback", Verdict: "ROLLBACK_TESTED"}}}
}

func build(t *testing.T, s *Signer) []byte {
	b, _, err := Build(sample(), map[string][]byte{"plan.yaml": []byte("steps: []\n"), "inputs/release.yaml": []byte("x: 1\n"), "scripts/migrate.sh": []byte("rm -rf /\n")}, s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoundTripAndKeyReuse(t *testing.T) {
	dir := t.TempDir()
	s1, _ := LoadOrCreateSigner(filepath.Join(dir, "signing.key"))
	s2, _ := LoadOrCreateSigner(filepath.Join(dir, "signing.key"))
	if KeyID(s1.Pub) != KeyID(s2.Pub) {
		t.Fatal("key not persisted")
	}
	b := build(t, s1)
	r := Inspect(b, []string{KeyID(s1.Pub)}, time.Now())
	if !r.Valid || !r.SignatureValid || !r.Trusted || r.Manifest.Verdict != "TESTED_PASS" {
		t.Fatalf("%+v", r.Problems)
	}
	if r2 := Inspect(b, nil, time.Now()); !r2.Valid || r2.Trusted {
		t.Fatal("untrusted key must be reported")
	}
	out := t.TempDir()
	if err := ExtractInputs(r, out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "release.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "..", "scripts")); err == nil {
		t.Fatal("non-input files extracted")
	}
}

func rezip(t *testing.T, b []byte, mut func(name string, data []byte) (string, []byte)) []byte {
	zr, _ := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range zr.File {
		rc, _ := f.Open()
		var d bytes.Buffer
		_, _ = d.ReadFrom(rc)
		rc.Close()
		name, data := mut(f.Name, d.Bytes())
		if name == "" {
			continue
		}
		w, _ := zw.Create(name)
		_, _ = w.Write(data)
	}
	_ = zw.Close()
	return buf.Bytes()
}

// RL-T-24: tampering with any file, the manifest, or paths is denied.
func TestTamperDenied(t *testing.T) {
	s := signer(t)
	b := build(t, s)
	cases := map[string]func(string, []byte) (string, []byte){
		"file": func(n string, d []byte) (string, []byte) {
			if n == "plan.yaml" {
				return n, []byte("steps: [evil]\n")
			}
			return n, d
		},
		"manifest": func(n string, d []byte) (string, []byte) {
			if n == "manifest.json" {
				return n, bytes.Replace(d, []byte("TESTED_PASS"), []byte("INCONCLUSIVE"), 1)
			}
			return n, d
		},
		"drop sig": func(n string, d []byte) (string, []byte) {
			if n == "signature.json" {
				return "", nil
			}
			return n, d
		},
		"traversal": func(n string, d []byte) (string, []byte) {
			if n == "plan.yaml" {
				return "../plan.yaml", d
			}
			return n, d
		},
		"extra": func(n string, d []byte) (string, []byte) {
			if n == "plan.yaml" {
				return "plan2.yaml", d
			}
			return n, d
		},
	}
	for name, mut := range cases {
		if r := Inspect(rezip(t, b, mut), []string{KeyID(s.Pub)}, time.Now()); r.Valid {
			t.Errorf("%s: tampered bundle accepted", name)
		}
	}
	other := signer(t)
	resigned := rezip(t, b, func(n string, d []byte) (string, []byte) { return n, d })
	if r := Inspect(resigned, []string{KeyID(other.Pub)}, time.Now()); r.Trusted {
		t.Fatal("trusted with the wrong key")
	}
	m := sample()
	m.ExpiresAt = time.Now().Add(-time.Hour).Format(time.RFC3339)
	eb, _, _ := Build(m, map[string][]byte{"plan.yaml": nil}, s)
	if r := Inspect(eb, nil, time.Now()); r.Valid || !r.Expired {
		t.Fatal("expired bundle accepted")
	}
	if _, _, err := Build(sample(), map[string][]byte{"../x": nil}, s); err == nil {
		t.Fatal("unsafe path built")
	}
}

// RL-FR-27, RL-T-24: trust anchors are full SHA-256 fingerprints
// (or full public keys); a truncated 64-bit id never establishes trust.
func TestTrustUsesFullFingerprint(t *testing.T) {
	s := signer(t)
	b := build(t, s)
	full := KeyID(s.Pub)
	if len(strings.TrimPrefix(full, "ed25519:")) != 64 {
		t.Fatalf("KeyID must be the full 32-byte fingerprint, got %s", full)
	}
	short := ShortKeyID(s.Pub)
	if r := Inspect(b, []string{short}, time.Now()); r.Trusted {
		t.Fatal("truncated key id established trust")
	}
	if r := Inspect(b, []string{full}, time.Now()); !r.Valid || !r.Trusted {
		t.Fatalf("full fingerprint not trusted: %v", r.Problems)
	}
	pubB64 := base64.StdEncoding.EncodeToString(s.Pub)
	keys := TrustedKeys(" " + pubB64 + " ," + full)
	if len(keys) != 2 || keys[0] != full || keys[1] != full {
		t.Fatalf("public key anchor not normalized to its fingerprint: %v", keys)
	}
	if err := ValidateTrustAnchors([]string{full}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{short, "ed25519:zz", "garbage"} {
		if err := ValidateTrustAnchors([]string{bad}); err == nil {
			t.Fatalf("weak or malformed trust anchor %q accepted", bad)
		}
	}
}

// RL-FR-27: an unparsable expiresAt/createdAt is a problem, never
// "does not expire".
func TestUnparsableTimestampsRejected(t *testing.T) {
	s := signer(t)
	for _, mut := range []func(*Manifest){
		func(m *Manifest) { m.ExpiresAt = "never" },
		func(m *Manifest) { m.ExpiresAt = "2025-01-01" },
		func(m *Manifest) { m.CreatedAt = "yesterday" },
	} {
		m := sample()
		mut(&m)
		if _, _, err := Build(m, map[string][]byte{"plan.yaml": nil}, s); err == nil {
			t.Errorf("Build accepted manifest with bad timestamp: %+v", m)
		}
		// A foreign signer can still produce such a manifest: Inspect must flag it.
		raw := forgeManifest(t, s, m)
		if r := Inspect(raw, []string{KeyID(s.Pub)}, time.Now()); r.Valid {
			t.Errorf("bundle with unparsable timestamp reported valid (expiresAt=%q createdAt=%q)", m.ExpiresAt, m.CreatedAt)
		}
	}
}

// forgeManifest builds a correctly signed bundle around m without Build's input checks.
func forgeManifest(t *testing.T, s *Signer, m Manifest) []byte {
	t.Helper()
	m.BundleVersion, m.BundleID = Version, "bdl_x"
	if m.CreatedAt == "" {
		m.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	m.Files = []FileRef{{Path: "plan.yaml", SHA256: sum(nil), Size: 0}}
	mb, _ := json.MarshalIndent(m, "", "  ")
	sig := Signature{Algorithm: "ed25519", KeyID: KeyID(s.Pub), PublicKey: base64.StdEncoding.EncodeToString(s.Pub),
		Value: base64.StdEncoding.EncodeToString(ed25519.Sign(s.Priv, mb)), ManifestSHA256: sum(mb)}
	sb, _ := json.Marshal(sig)
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, data := range map[string][]byte{"manifest.json": mb, "signature.json": sb,
		"checksums.sha256": []byte(sum(nil) + "  plan.yaml\n"), "plan.yaml": nil} {
		w, _ := zw.Create(name)
		_, _ = w.Write(data)
	}
	_ = zw.Close()
	return buf.Bytes()
}

// RL-FR-27: a bundle whose signature fails is never reported as
// trusted, and checksums.sha256 must equal the signed file list.
func TestTrustRequiresValidSignatureAndChecksumsMatch(t *testing.T) {
	s := signer(t)
	b := build(t, s)
	tampered := rezip(t, b, func(n string, d []byte) (string, []byte) {
		if n == "manifest.json" {
			return n, bytes.Replace(d, []byte("TESTED_PASS"), []byte("INCONCLUSIVE"), 1)
		}
		return n, d
	})
	if r := Inspect(tampered, []string{KeyID(s.Pub)}, time.Now()); r.SignatureValid || r.Trusted {
		t.Fatalf("signature-failing bundle reported trusted=%v signatureValid=%v", r.Trusted, r.SignatureValid)
	}
	forged := rezip(t, b, func(n string, d []byte) (string, []byte) {
		if n == "checksums.sha256" {
			return n, []byte(strings.Repeat("0", 64) + "  plan.yaml\n")
		}
		return n, d
	})
	if r := Inspect(forged, []string{KeyID(s.Pub)}, time.Now()); r.Valid {
		t.Fatal("bundle with checksums.sha256 not matching the signed manifest reported valid")
	}
	dropped := rezip(t, b, func(n string, d []byte) (string, []byte) {
		if n == "checksums.sha256" {
			return "", nil
		}
		return n, d
	})
	if r := Inspect(dropped, []string{KeyID(s.Pub)}, time.Now()); r.Valid {
		t.Fatal("bundle without checksums.sha256 reported valid")
	}
}

// RL-FR-27: a signing key readable by group/other is refused, and
// concurrent first-time creation converges on a single key.
func TestSigningKeyPermissionsAndCreationRace(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "signing.key")
	var wg sync.WaitGroup
	keys := make([]*Signer, 16)
	errs := make([]error, 16)
	for i := range keys {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			keys[i], errs[i] = LoadOrCreateSigner(p)
		}(i)
	}
	wg.Wait()
	final, err := LoadOrCreateSigner(p)
	if err != nil {
		t.Fatal(err)
	}
	for i := range keys {
		if errs[i] != nil {
			t.Fatalf("concurrent creation failed: %v", errs[i])
		}
		if !keys[i].Pub.Equal(final.Pub) {
			t.Fatal("concurrent creation produced a key that is not the persisted one")
		}
	}
	if runtime.GOOS == "windows" {
		return // POSIX mode bits are not meaningful on Windows
	}
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreateSigner(p); err == nil {
		t.Fatal("world-readable signing key accepted")
	}
}

// RL-FR-27, RL-NFR-*: on a data directory whose filesystem
// does not support hard links (vfat, some FUSE/SMB volumes), first-time key creation falls back
// to exclusive create instead of failing startup, and concurrent creators still converge.
func TestSigningKeyCreationWithoutHardLinks(t *testing.T) {
	orig := linkFile
	linkFile = func(_, newname string) error {
		return &os.LinkError{Op: "link", New: newname, Err: errors.ErrUnsupported}
	}
	defer func() { linkFile = orig }()
	p := filepath.Join(t.TempDir(), "signing.key")
	var wg sync.WaitGroup
	keys := make([]*Signer, 8)
	errs := make([]error, 8)
	for i := range keys {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			keys[i], errs[i] = LoadOrCreateSigner(p)
		}(i)
	}
	wg.Wait()
	final, err := LoadOrCreateSigner(p)
	if err != nil {
		t.Fatalf("key creation without hard links failed: %v", err)
	}
	for i := range keys {
		if errs[i] != nil {
			t.Fatalf("concurrent creation without hard links failed: %v", errs[i])
		}
		if !keys[i].Pub.Equal(final.Pub) {
			t.Fatal("fallback creation produced a key that is not the persisted one")
		}
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm()&0o077 != 0 {
			t.Fatalf("fallback-created key has mode %o", fi.Mode().Perm())
		}
	}
}

// RL-FR-27: the manifest schema asserts RFC 3339 timestamps itself
// (format is only an annotation in 2020-12), so a manifest from Build validates and a forged
// createdAt/expiresAt such as "yesterday" does not.
func TestManifestTimestampsValidatedBySchema(t *testing.T) {
	_, m, err := Build(sample(), map[string][]byte{"plan.yaml": []byte("steps: []\n")}, signer(t))
	if err != nil {
		t.Fatal(err)
	}
	m.ExpiresAt = time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)
	if err := releases.ValidateJSON(schemas.Bundle, m); err != nil {
		t.Fatalf("Build manifest does not validate against %s: %v", schemas.Bundle, err)
	}
	for _, mut := range []func(*Manifest){
		func(m *Manifest) { m.CreatedAt = "yesterday" },
		func(m *Manifest) { m.CreatedAt = "2025-01-01" },
		func(m *Manifest) { m.ExpiresAt = "never" },
		func(m *Manifest) { m.ExpiresAt = "2025-01-01 00:00:00Z" },
	} {
		bad := *m
		mut(&bad)
		if err := releases.ValidateJSON(schemas.Bundle, &bad); err == nil {
			t.Errorf("schema accepted createdAt=%q expiresAt=%q", bad.CreatedAt, bad.ExpiresAt)
		}
	}
}

// RL-FR-27: on Windows the signing key's DACL is checked like the POSIX mode: only the owner,
// SYSTEM and Administrators may read it or change its permissions; a missing DACL is refused.
func TestKeyACLProblem(t *testing.T) {
	const owner = "S-1-5-21-1-2-3-1001"
	ok := []aclEntry{
		{SID: owner, Allow: true, Mask: genericAll},
		{SID: "S-1-5-18", Allow: true, Mask: genericAll},
		{SID: "S-1-5-32-544", Allow: true, Mask: genericAll},
		{SID: "S-1-1-0", Allow: false, Mask: genericAll},                         // deny Everyone
		{SID: "S-1-5-32-545", Allow: true, Mask: genericRead, InheritOnly: true}, // children only
		{SID: "S-1-5-11", Allow: true, Mask: readControl},                        // may read the ACL, not the key
	}
	if p := keyACLProblem(owner, true, ok); p != "" {
		t.Fatalf("private key refused: %s", p)
	}
	for name, e := range map[string]aclEntry{
		"users read":       {SID: "S-1-5-32-545", Allow: true, Mask: fileReadData},
		"everyone generic": {SID: "S-1-1-0", Allow: true, Mask: genericRead},
		"auth users all":   {SID: "S-1-5-11", Allow: true, Mask: genericAll},
		"other write dac":  {SID: "S-1-5-21-1-2-3-1002", Allow: true, Mask: writeDAC},
	} {
		if p := keyACLProblem(owner, true, append(slices.Clone(ok), e)); p == "" {
			t.Errorf("%s: exposed key accepted", name)
		}
	}
	if p := keyACLProblem(owner, false, nil); p == "" {
		t.Error("a key without a DACL was accepted")
	}
}
