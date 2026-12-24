package bundle

import (
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// RL-FR-27, RL-NFR-14 (§17.3 rotate secrets): rotating the signing key makes a new key sign while
// the retired key still verifies the bundles it signed; a verifier given only the new key does not
// trust the old bundles, so the retired list is what keeps them trusted.
func TestRotateSigningKeyKeepsOldBundlesVerifying(t *testing.T) {
	dir := t.TempDir()
	keyPath, retiredPath := filepath.Join(dir, "signing.key"), filepath.Join(dir, RetiredKeysName)
	s1, err := LoadOrCreateSigner(keyPath)
	if err != nil {
		t.Fatal(err)
	}
	old := build(t, s1)
	before := time.Now()
	r1, r2, err := RotateSigningKey(keyPath, retiredPath)
	if err != nil {
		t.Fatal(err)
	}
	if KeyID(r1.Pub) != KeyID(s1.Pub) || KeyID(r2.Pub) == KeyID(s1.Pub) {
		t.Fatalf("rotation must retire the current key and create a new one")
	}
	ring, err := LoadKeyRing(keyPath, retiredPath)
	if err != nil {
		t.Fatal(err)
	}
	if KeyID(ring.Pub) != KeyID(r2.Pub) {
		t.Fatal("the new key must be the active signer")
	}
	if !slices.Equal(ring.Retired, []string{KeyID(s1.Pub)}) {
		t.Fatalf("retired keys: %v", ring.Retired)
	}
	keys, err := LoadRetiredKeys(retiredPath)
	if err != nil || len(keys) != 1 || keys[0].RetiredAt.Before(before.Add(-time.Second)) {
		t.Fatalf("retired key record: %+v %v", keys, err)
	}
	if r := Inspect(old, ring.VerifyKeyIDs(), time.Now()); !r.Valid || !r.Trusted {
		t.Fatalf("a bundle of the retired key must stay trusted: %v", r.Problems)
	}
	if r := Inspect(old, []string{KeyID(ring.Pub)}, time.Now()); r.Trusted {
		t.Fatal("without the retired list the old bundle must not be trusted")
	}
	fresh := build(t, ring)
	if r := Inspect(fresh, ring.VerifyKeyIDs(), time.Now()); !r.Trusted || r.KeyID != KeyID(r2.Pub) {
		t.Fatalf("new bundles are signed by the new key: %v %s", r.Problems, r.KeyID)
	}
	if !ring.Owns(KeyID(s1.Pub)) || !ring.Owns(KeyID(r2.Pub)) || ring.Owns("ed25519:"+strings.Repeat("0", 64)) {
		t.Fatal("Owns must cover the active and retired keys only")
	}
	if runtime.GOOS != "windows" {
		for _, p := range []string{keyPath, retiredPath} {
			if fi, _ := os.Stat(p); fi.Mode().Perm()&0o077 != 0 {
				t.Fatalf("%s mode %o after rotation", p, fi.Mode().Perm())
			}
		}
	}
	// A second rotation keeps both earlier keys verifying.
	if _, _, err := RotateSigningKey(keyPath, retiredPath); err != nil {
		t.Fatal(err)
	}
	ring, _ = LoadKeyRing(keyPath, retiredPath)
	if len(ring.Retired) != 2 || !slices.Contains(ring.Retired, KeyID(s1.Pub)) || !slices.Contains(ring.Retired, KeyID(r2.Pub)) {
		t.Fatalf("retired after two rotations: %v", ring.Retired)
	}
}

// RL-FR-27: rotation needs an existing key, a tampered retired-key record fails loudly (it could
// otherwise smuggle in a trust anchor), and a key mounted from a secret is never created.
func TestKeyRingRefusals(t *testing.T) {
	dir := t.TempDir()
	if _, _, err := RotateSigningKey(filepath.Join(dir, "signing.key"), filepath.Join(dir, RetiredKeysName)); err == nil {
		t.Fatal("rotating without a key must fail")
	}
	if _, err := LoadSigner(filepath.Join(dir, "mounted.key")); err == nil {
		t.Fatal("LoadSigner must not create a missing key")
	}
	s := signer(t)
	bad := filepath.Join(dir, "bad.retired")
	// The key id does not match the public key.
	line := "ed25519:" + strings.Repeat("0", 64) + " " + pubB64(s) + " 2026-12-24T00:00:00Z\n"
	if err := os.WriteFile(bad, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRetiredKeys(bad); err == nil || !strings.Contains(err.Error(), "line 1") {
		t.Fatalf("mismatched retired key must be refused: %v", err)
	}
	if err := os.WriteFile(bad, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadRetiredKeys(bad); err == nil {
		t.Fatal("malformed retired key record must be refused")
	}
	if keys, err := LoadRetiredKeys(filepath.Join(dir, "absent")); err != nil || keys != nil {
		t.Fatalf("absent retired file: %v %v", keys, err)
	}
}

func pubB64(s *Signer) string { return base64.StdEncoding.EncodeToString(s.Pub) }

// RL-FR-27 (§17.3 secret manager): a mounted signing key may be group-readable (Secret defaultMode
// 0440 with the pod fsGroup) but never readable by other users; the data-dir key stays owner-only.
func TestMountedSignerPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX modes")
	}
	src := signer(t)
	p := filepath.Join(t.TempDir(), "signing.key")
	if err := os.WriteFile(p, []byte(hexSeed(src)), 0o440); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadMountedSigner(p); err != nil || KeyID(s.Pub) != KeyID(src.Pub) {
		t.Fatalf("0440 mounted key: %v", err)
	}
	if _, err := LoadSigner(p); err == nil {
		t.Fatal("a group-readable data-dir key must still be refused")
	}
	if err := os.Chmod(p, 0o444); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadMountedSigner(p); err == nil {
		t.Fatal("a world-readable mounted key must be refused")
	}
}

func hexSeed(s *Signer) string { return hex.EncodeToString(s.Priv.Seed()) }
