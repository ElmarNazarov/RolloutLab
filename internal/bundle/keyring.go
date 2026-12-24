package bundle

import (
	"bufio"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

// RetiredKeysName is the file next to signing.key that lists retired signing keys (RL-FR-27,
// §17.3 rotate secrets). Each line is "<key id> <base64 public key> <retired at RFC 3339>". Only
// public keys are kept: a retired key never signs again, it only keeps verifying the bundles it
// signed. Removing a line stops trusting that key's bundles (for example after a compromise).
const RetiredKeysName = "signing.retired"

// RetiredKey is one retired signing key.
type RetiredKey struct {
	KeyID     string
	PublicKey ed25519.PublicKey
	RetiredAt time.Time
}

// LoadRetiredKeys reads a retired-key file; a missing file is an empty list. Any malformed line,
// or a key id that is not the fingerprint of its public key, fails loudly: this file adds trust
// anchors, so it is never read leniently.
func LoadRetiredKeys(path string) ([]RetiredKey, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "retired signing keys %s", path)
	}
	var out []RetiredKey
	sc := bufio.NewScanner(bytes.NewReader(b))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Fields(line)
		bad := domain.E(domain.CodeInvalidInput, "retired signing keys %s line %d: want <key id> <base64 public key> <RFC 3339 time>", path, n)
		if len(f) != 3 {
			return nil, bad
		}
		pub, err := base64.StdEncoding.DecodeString(f[1])
		if err != nil || len(pub) != ed25519.PublicKeySize {
			return nil, bad
		}
		at, err := time.Parse(time.RFC3339, f[2])
		if err != nil {
			return nil, bad
		}
		if KeyID(pub) != f[0] {
			return nil, domain.E(domain.CodeInvalidInput, "retired signing keys %s line %d: key id %s is not the fingerprint of its public key", path, n, f[0])
		}
		out = append(out, RetiredKey{KeyID: f[0], PublicKey: pub, RetiredAt: at})
	}
	return out, sc.Err()
}

// LoadKeyRing loads the active signer from keyPath (created when absent, as LoadOrCreateSigner)
// and the retired keys that still verify from retiredPath.
func LoadKeyRing(keyPath, retiredPath string) (*Signer, error) {
	s, err := LoadOrCreateSigner(keyPath)
	if err != nil {
		return nil, err
	}
	return withRetired(s, retiredPath)
}

// LoadMountedKeyRing loads a signing key that a secret manager mounts (ROLLOUTLAB_SIGNING_KEY_FILE):
// the key is never created or rewritten; retired keys come from retiredPath if it exists.
func LoadMountedKeyRing(keyPath, retiredPath string) (*Signer, error) {
	s, err := LoadMountedSigner(keyPath)
	if err != nil {
		return nil, err
	}
	return withRetired(s, retiredPath)
}

func withRetired(s *Signer, retiredPath string) (*Signer, error) {
	keys, err := LoadRetiredKeys(retiredPath)
	if err != nil {
		return nil, err
	}
	active := KeyID(s.Pub)
	for _, k := range keys {
		if k.KeyID != active && !slices.Contains(s.Retired, k.KeyID) {
			s.Retired = append(s.Retired, k.KeyID)
		}
	}
	return s, nil
}

// VerifyKeyIDs are the key ids this server trusts as its own: the active key and the retired keys.
func (s *Signer) VerifyKeyIDs() []string {
	return append([]string{KeyID(s.Pub)}, s.Retired...)
}

// Owns reports whether keyID is this server's active or a retired key.
func (s *Signer) Owns(keyID string) bool {
	return s != nil && (keyID == KeyID(s.Pub) || slices.Contains(s.Retired, keyID))
}

// RotateSigningKey retires the key at keyPath (its public key is appended to retiredPath) and
// atomically replaces it with a new key (0600, or the protected DACL on Windows). It returns the
// retired and the new signer. Running servers keep signing with the key they loaded until they
// restart; bundles they sign meanwhile stay verifiable because the retired key keeps verifying.
func RotateSigningKey(keyPath, retiredPath string) (retired, next *Signer, err error) {
	lock := keyPath + ".lock"
	lf, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, nil, domain.E(domain.CodeConflict, "signing key rotation already in progress (%s exists; remove it if no rotation runs)", lock)
	}
	lf.Close()
	defer os.Remove(lock)
	old, err := LoadSigner(keyPath)
	if err != nil {
		return nil, nil, err
	}
	keys, err := LoadRetiredKeys(retiredPath)
	if err != nil {
		return nil, nil, err
	}
	if !slices.ContainsFunc(keys, func(k RetiredKey) bool { return k.KeyID == KeyID(old.Pub) }) {
		f, err := os.OpenFile(retiredPath, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
		if err != nil {
			return nil, nil, err
		}
		_, werr := fmt.Fprintf(f, "%s %s %s\n", KeyID(old.Pub), base64.StdEncoding.EncodeToString(old.Pub), domain.Now().UTC().Format(time.RFC3339))
		if serr := f.Sync(); werr == nil {
			werr = serr
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			return nil, nil, werr
		}
	}
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	tmp, err := os.CreateTemp(filepath.Dir(keyPath), ".signing.key-*")
	if err != nil {
		return nil, nil, err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return nil, nil, err
	}
	if err := restrictKeyACL(tmpName); err != nil {
		tmp.Close()
		return nil, nil, err
	}
	if _, err := tmp.WriteString(hex.EncodeToString(priv.Seed())); err != nil {
		tmp.Close()
		return nil, nil, err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return nil, nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, nil, err
	}
	if err := os.Rename(tmpName, keyPath); err != nil {
		return nil, nil, err
	}
	next, err = LoadKeyRing(keyPath, retiredPath)
	if err != nil {
		return nil, nil, err
	}
	return old, next, nil
}
