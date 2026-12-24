// Package bundle builds, signs, inspects and verifies Rollout Plan Bundles (RL-FR-27, RL-T-24).
// A bundle is a zip of evidence plus a manifest binding scope and digests, signed with ed25519.
// Inspection is a pure function over bytes: nothing inside a bundle is ever executed.
package bundle

import (
	"archive/zip"
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
	"github.com/rolloutlab/rolloutlab/internal/releases"
	"github.com/rolloutlab/rolloutlab/schemas"
)

const Version = "rolloutlab.io/bundle/v1"

// Limits for untrusted bundles.
const (
	MaxBundleBytes = 256 << 20
	MaxEntries     = 4096
	MaxEntryBytes  = 64 << 20
	MaxTotalBytes  = 512 << 20
)

// limitSet is the active set of the limits above. Build enforces exactly what Inspect enforces, so a
// bundle that cannot be imported is refused when it is built (RESOURCE_LIMIT), not at replay time.
// Tests lower it; production code never changes it.
type limitSet struct {
	bundleBytes, entryBytes, totalBytes int64
	entries                             int
}

var limits = limitSet{bundleBytes: MaxBundleBytes, entryBytes: MaxEntryBytes, totalBytes: MaxTotalBytes, entries: MaxEntries}

type FileRef struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type RecoveryRef struct {
	Checkpoint             int    `json:"checkpoint"`
	Action                 string `json:"action"`
	Verdict                string `json:"verdict"`
	LostAcknowledgedWrites int    `json:"lostAcknowledgedWrites,omitempty"`
}

type Manifest struct {
	BundleVersion     string            `json:"bundleVersion"`
	BundleID          string            `json:"bundleId"`
	Project           string            `json:"project"`
	CampaignID        string            `json:"campaignId"`
	CandidateID       string            `json:"candidateId"`
	ReleaseSpecDigest string            `json:"releaseSpecDigest"`
	IRDigest          string            `json:"irDigest"`
	Verdict           string            `json:"verdict"`
	Recovery          []RecoveryRef     `json:"recovery,omitempty"`
	Scope             map[string]any    `json:"scope,omitempty"`
	Environment       map[string]string `json:"environment,omitempty"`
	Files             []FileRef         `json:"files"`
	CreatedAt         string            `json:"createdAt"`
	ExpiresAt         string            `json:"expiresAt,omitempty"`
	Engine            map[string]string `json:"engine"`
}

// Signature is stored as signature.json next to manifest.json.
type Signature struct {
	Algorithm string `json:"algorithm"`
	KeyID     string `json:"keyId"`
	PublicKey string `json:"publicKey"`
	Value     string `json:"value"`
	// ManifestSHA256 is the digest of the exact manifest.json bytes that were signed.
	ManifestSHA256 string `json:"manifestSha256"`
}

// Signer holds the server's signing key. Retired lists the key ids of earlier signing keys of this
// server (RotateSigningKey): they never sign, but bundles they signed stay trusted (RL-FR-27).
type Signer struct {
	Priv    ed25519.PrivateKey
	Pub     ed25519.PublicKey
	Retired []string
}

// KeyID is the full SHA-256 fingerprint of an ed25519 public key ("ed25519:" + 64 hex). Trust
// decisions compare this whole value, never a truncated id (RL-FR-27, RL-T-24).
func KeyID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(h[:])
}

// ShortKeyID is a 64-bit display id. It is for humans only and never establishes trust.
func ShortKeyID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(h[:8])
}

var fullKeyID = regexp.MustCompile(`^ed25519:[0-9a-f]{64}$`)

// ValidateTrustAnchors refuses trust anchors that are not full fingerprints (for example the
// legacy truncated 16-hex ids), so a weak or mistyped anchor fails loudly instead of silently.
func ValidateTrustAnchors(keys []string) error {
	for _, k := range keys {
		if !fullKeyID.MatchString(k) {
			return domain.E(domain.CodeInvalidInput,
				"trusted key %q is not a full ed25519 SHA-256 fingerprint (ed25519:<64 hex>) or a base64 ed25519 public key", k)
		}
	}
	return nil
}

// LoadOrCreateSigner reads an ed25519 seed (hex) from path, creating it with 0600 if absent.
// Creation is atomic (a fully written temp file is hard-linked into place; on filesystems
// without hard links an exclusive create is used instead), so concurrent first starts converge
// on one key. On POSIX hosts a key readable by group or other is refused; on Windows a key whose
// DACL lets anyone but its owner, SYSTEM or Administrators read it is refused.
func LoadOrCreateSigner(p string) (*Signer, error) {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		if err := createSigningKey(p); err != nil {
			return nil, err
		}
		b, err = os.ReadFile(p)
	}
	if err == nil && len(strings.TrimSpace(string(b))) < 2*ed25519.SeedSize {
		// Possibly another process mid-way through the no-hard-link fallback; wait for it.
		if err = waitForCompleteKey(p, 2*ed25519.SeedSize); err == nil {
			b, err = os.ReadFile(p)
		}
	}
	if err != nil {
		return nil, err
	}
	return parseSigner(p, b, false)
}

// LoadSigner reads an existing ed25519 seed (hex) from p with the same permission checks as
// LoadOrCreateSigner, but never creates it: a key mounted from a secret manager
// (ROLLOUTLAB_SIGNING_KEY_FILE) that is missing is an error, not a reason to mint a new identity.
func LoadSigner(p string) (*Signer, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "signing key %s cannot be read", p)
	}
	return parseSigner(p, b, false)
}

// LoadMountedSigner is LoadSigner for a key a secret manager mounts (Kubernetes Secret volume with
// defaultMode 0440 and the pod's fsGroup, CSI secret store): group read is accepted because the
// mount cannot be owned by the non-root server user, but access by other users is still refused.
func LoadMountedSigner(p string) (*Signer, error) {
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, domain.Wrap(domain.CodeInternal, err, "signing key %s cannot be read", p)
	}
	return parseSigner(p, b, true)
}

func parseSigner(p string, b []byte, mounted bool) (*Signer, error) {
	// Known deployment constraint: volumes that add group/other bits to every file (Kubernetes
	// pod securityContext.fsGroup on the data PVC, Docker Desktop bind mounts showing 0777) make
	// this check refuse the key. Do not set fsGroup on the data volume and do not bind-mount
	// ROLLOUTLAB_HOME from such a filesystem.
	if runtime.GOOS == "windows" {
		// Windows has no POSIX mode bits: check the DACL instead (RL-FR-27).
		if err := checkKeyACL(p); err != nil {
			return nil, err
		}
	} else {
		fi, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		if mounted && fi.Mode().Perm()&0o007 != 0 {
			return nil, domain.E(domain.CodePolicyDenied,
				"mounted signing key %s has permissions %o; it must not be accessible by other users (Secret defaultMode 0440 or 0400)", p, fi.Mode().Perm())
		}
		if !mounted && fi.Mode().Perm()&0o077 != 0 {
			return nil, domain.E(domain.CodePolicyDenied,
				"signing key %s has permissions %o; it must not be accessible by group or other (chmod 600)", p, fi.Mode().Perm())
		}
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, domain.E(domain.CodeInvalidInput, "signing key %s is malformed", p)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return &Signer{Priv: priv, Pub: priv.Public().(ed25519.PublicKey)}, nil
}

// createSigningKey writes a new seed to a private temp file and links it to p. If another process
// won the race, its key is kept and ours is discarded.
func createSigningKey(p string) error {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".signing.key-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil && runtime.GOOS != "windows" {
		tmp.Close()
		return err
	}
	if err := restrictKeyACL(tmpName); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.WriteString(hex.EncodeToString(priv.Seed())); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	err = linkFile(tmpName, p)
	if err == nil || os.IsExist(err) {
		return nil
	}
	// The filesystem may not support hard links (vfat, some FUSE/SMB-backed volumes): fall back to
	// an exclusive create. Readers racing this path may briefly see a partial file, so a loser of
	// the race waits for the winner's seed to be complete.
	return createSigningKeyExclusive(p, hex.EncodeToString(priv.Seed()))
}

// linkFile is os.Link; a variable so tests can simulate filesystems without hard-link support.
var linkFile = os.Link

func createSigningKeyExclusive(p, seedHex string) error {
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if os.IsExist(err) {
		return waitForCompleteKey(p, len(seedHex))
	}
	if err != nil {
		return err
	}
	if err := restrictKeyACL(p); err != nil {
		f.Close()
		return err
	}
	if _, err := f.WriteString(seedHex); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

func waitForCompleteKey(p string, n int) error {
	deadline := time.Now().Add(5 * time.Second)
	for {
		b, err := os.ReadFile(p)
		if err == nil && len(strings.TrimSpace(string(b))) >= n {
			return nil
		}
		if time.Now().After(deadline) {
			return domain.E(domain.CodeInvalidInput, "signing key %s is incomplete", p)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var safePath = regexp.MustCompile(`^[A-Za-z0-9._/-]{1,256}$`)

func validPath(p string) bool {
	return safePath.MatchString(p) && !strings.Contains(p, "..") && !strings.HasPrefix(p, "/") && path.Clean(p) == p
}

func sum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Build creates a signed bundle zip. files must not contain manifest.json or signature.json.
func Build(m Manifest, files map[string][]byte, s *Signer) ([]byte, *Manifest, error) {
	m.BundleVersion = Version
	if m.BundleID == "" {
		m.BundleID = domain.NewID("bdl")
	}
	if m.CreatedAt == "" {
		m.CreatedAt = domain.Now().Format(time.RFC3339)
	}
	if err := checkTimes(&m); err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(files))
	for n := range files {
		if !validPath(n) || n == "manifest.json" || n == "signature.json" {
			return nil, nil, domain.E(domain.CodeInvalidInput, "invalid bundle path %q", n)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	m.Files = nil
	for _, n := range names {
		m.Files = append(m.Files, FileRef{Path: n, SHA256: sum(files[n]), Size: int64(len(files[n]))})
	}
	if err := releases.ValidateJSON(schemas.Bundle, m); err != nil {
		return nil, nil, err
	}
	mb, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, nil, err
	}
	sig := Signature{Algorithm: "ed25519", KeyID: KeyID(s.Pub), PublicKey: base64.StdEncoding.EncodeToString(s.Pub),
		Value: base64.StdEncoding.EncodeToString(ed25519.Sign(s.Priv, mb)), ManifestSHA256: sum(mb)}
	sb, _ := json.MarshalIndent(sig, "", "  ")
	cs := checksums(m.Files)
	if err := checkBuildLimits(names, files, mb, sb, cs); err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fixed := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC) // reproducible archives
	write := func(name string, b []byte) error {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: fixed})
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}
	if err := write("manifest.json", mb); err != nil {
		return nil, nil, err
	}
	if err := write("signature.json", sb); err != nil {
		return nil, nil, err
	}
	if err := write("checksums.sha256", cs); err != nil {
		return nil, nil, err
	}
	for _, n := range names {
		if err := write(n, files[n]); err != nil {
			return nil, nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	if int64(buf.Len()) > limits.bundleBytes {
		return nil, nil, domain.E(domain.CodeResourceLimit, "bundle is %d bytes, above the importable limit of %d", buf.Len(), limits.bundleBytes)
	}
	return buf.Bytes(), &m, nil
}

// checkBuildLimits refuses what Inspect would refuse: too many entries, an entry above the entry
// limit, or more uncompressed bytes than the total limit (manifest, signature and checksums included).
func checkBuildLimits(names []string, files map[string][]byte, mb, sb, cs []byte) error {
	if n := len(names) + 3; n > limits.entries {
		return domain.E(domain.CodeResourceLimit, "bundle would have %d entries, above the importable limit of %d", n, limits.entries)
	}
	total := int64(len(mb) + len(sb) + len(cs))
	for _, n := range names {
		size := int64(len(files[n]))
		if size > limits.entryBytes {
			return domain.E(domain.CodeResourceLimit, "bundle entry %q is %d bytes, above the importable limit of %d", n, size, limits.entryBytes)
		}
		total += size
	}
	for name, b := range map[string][]byte{"manifest.json": mb, "signature.json": sb, "checksums.sha256": cs} {
		if int64(len(b)) > limits.entryBytes {
			return domain.E(domain.CodeResourceLimit, "bundle entry %q is %d bytes, above the importable limit of %d", name, len(b), limits.entryBytes)
		}
	}
	if total > limits.totalBytes {
		return domain.E(domain.CodeResourceLimit, "bundle would expand to %d bytes, above the importable limit of %d", total, limits.totalBytes)
	}
	return nil
}

// checksums renders checksums.sha256 (sha256sum format) from the signed file list. Inspect
// requires byte equality, so the file is effectively covered by the manifest signature.
func checksums(files []FileRef) []byte {
	var b strings.Builder
	for _, f := range files {
		fmt.Fprintf(&b, "%s  %s\n", f.SHA256, f.Path)
	}
	return []byte(b.String())
}

// checkTimes requires createdAt and (when present) expiresAt to be RFC 3339 timestamps: an
// unparsable expiry must never mean "does not expire" (RL-FR-27).
func checkTimes(m *Manifest) error {
	if _, err := time.Parse(time.RFC3339, m.CreatedAt); err != nil {
		return domain.E(domain.CodeInvalidInput, "createdAt %q is not an RFC 3339 timestamp", m.CreatedAt)
	}
	if m.ExpiresAt != "" {
		if _, err := time.Parse(time.RFC3339, m.ExpiresAt); err != nil {
			return domain.E(domain.CodeInvalidInput, "expiresAt %q is not an RFC 3339 timestamp", m.ExpiresAt)
		}
	}
	return nil
}

// Report is the result of inspecting an untrusted bundle.
type Report struct {
	Valid          bool              `json:"valid"`
	SignatureValid bool              `json:"signatureValid"`
	Trusted        bool              `json:"trusted"`
	KeyID          string            `json:"keyId,omitempty"`
	Expired        bool              `json:"expired"`
	Manifest       *Manifest         `json:"manifest,omitempty"`
	Problems       []string          `json:"problems,omitempty"`
	Files          map[string][]byte `json:"-"`
	Digest         string            `json:"digest"`
}

// Inspect validates a bundle without executing anything: size and entry caps, path safety, no
// links, checksums, manifest schema and signature. trusted lists accepted key ids (empty = none).
func Inspect(data []byte, trusted []string, now time.Time) *Report {
	r := &Report{Files: map[string][]byte{}, Digest: "sha256:" + sum(data)}
	bad := func(f string, a ...any) { r.Problems = append(r.Problems, fmt.Sprintf(f, a...)) }
	if int64(len(data)) > limits.bundleBytes {
		bad("bundle exceeds %d bytes", limits.bundleBytes)
		return r
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		bad("not a zip archive: %v", err)
		return r
	}
	if len(zr.File) > limits.entries {
		bad("too many entries (%d)", len(zr.File))
		return r
	}
	var total int64
	for _, f := range zr.File {
		name := f.Name
		if !validPath(name) {
			bad("unsafe entry path %q", name)
			continue
		}
		mode := f.Mode()
		if mode&os.ModeSymlink != 0 || mode&os.ModeDevice != 0 || mode.IsDir() && !strings.HasSuffix(name, "/") {
			bad("entry %q is not a regular file", name)
			continue
		}
		if _, dup := r.Files[name]; dup {
			bad("duplicate entry %q", name)
			continue
		}
		if f.UncompressedSize64 > uint64(limits.entryBytes) {
			bad("entry %q too large", name)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			bad("entry %q: %v", name, err)
			continue
		}
		b, err := io.ReadAll(io.LimitReader(rc, limits.entryBytes+1))
		rc.Close()
		if err != nil || int64(len(b)) > limits.entryBytes {
			bad("entry %q unreadable or over limit", name)
			continue
		}
		total += int64(len(b))
		if total > limits.totalBytes {
			bad("bundle expands beyond %d bytes", limits.totalBytes)
			return r
		}
		r.Files[name] = b
	}
	mb, ok := r.Files["manifest.json"]
	if !ok {
		bad("manifest.json missing")
		return r
	}
	var m Manifest
	dec := json.NewDecoder(bytes.NewReader(mb))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		bad("manifest.json: %v", err)
		return r
	}
	if err := releases.ValidateJSON(schemas.Bundle, m); err != nil {
		bad("manifest schema: %v", err)
	}
	r.Manifest = &m
	listed := map[string]bool{"manifest.json": true, "signature.json": true, "checksums.sha256": true}
	for _, f := range m.Files {
		listed[f.Path] = true
		b, ok := r.Files[f.Path]
		switch {
		case !ok:
			bad("listed file %s missing", f.Path)
		case sum(b) != f.SHA256 || int64(len(b)) != f.Size:
			bad("file %s does not match its digest (tampered)", f.Path)
		}
	}
	for name := range r.Files {
		if !listed[name] {
			bad("unlisted file %s", name)
		}
	}
	if cb, ok := r.Files["checksums.sha256"]; !ok {
		bad("checksums.sha256 missing")
	} else if !bytes.Equal(cb, checksums(m.Files)) {
		bad("checksums.sha256 does not match the signed manifest file list")
	}
	var sig Signature
	if sb, ok := r.Files["signature.json"]; !ok {
		bad("signature.json missing")
	} else if err := json.Unmarshal(sb, &sig); err != nil {
		bad("signature.json: %v", err)
	} else {
		pub, err1 := base64.StdEncoding.DecodeString(sig.PublicKey)
		val, err2 := base64.StdEncoding.DecodeString(sig.Value)
		if err1 != nil || err2 != nil || len(pub) != ed25519.PublicKeySize || sig.Algorithm != "ed25519" {
			bad("signature encoding invalid")
		} else {
			r.KeyID = KeyID(pub)
			// keyId is a label; bundles from before full fingerprints carry the short form.
			labelOK := sig.KeyID == r.KeyID || sig.KeyID == ShortKeyID(pub)
			r.SignatureValid = ed25519.Verify(pub, mb, val) && labelOK
			if !r.SignatureValid {
				bad("signature does not verify")
			} else {
				// Trust compares the full fingerprint and only for a verified signature.
				for _, t := range trusted {
					if t == r.KeyID {
						r.Trusted = true
					}
				}
			}
		}
	}
	if _, err := time.Parse(time.RFC3339, m.CreatedAt); err != nil {
		bad("createdAt %q is not an RFC 3339 timestamp", m.CreatedAt)
	}
	if m.ExpiresAt != "" {
		t, err := time.Parse(time.RFC3339, m.ExpiresAt)
		switch {
		case err != nil:
			// Unknown expiry is treated as expired: never as "valid forever".
			r.Expired = true
			bad("expiresAt %q is not an RFC 3339 timestamp", m.ExpiresAt)
		case now.After(t):
			r.Expired = true
			bad("bundle expired at %s", m.ExpiresAt)
		}
	}
	r.Valid = len(r.Problems) == 0
	return r
}

// TrustedKeys parses ROLLOUTLAB_TRUSTED_KEYS: comma-separated full fingerprints
// (ed25519:<64 hex>) or base64 ed25519 public keys, which are normalized to their fingerprint.
// Other entries are kept verbatim so ValidateTrustAnchors can reject them loudly; they never match.
func TrustedKeys(s string) []string {
	var out []string
	for _, k := range strings.Split(s, ",") {
		if k = strings.TrimSpace(k); k == "" {
			continue
		}
		if !strings.HasPrefix(k, "ed25519:") {
			if pub, err := base64.StdEncoding.DecodeString(k); err == nil && len(pub) == ed25519.PublicKeySize {
				k = KeyID(pub)
			}
		}
		out = append(out, k)
	}
	return out
}

// ExtractInputs writes the bundle's inputs/ tree to dir for a replay (data only, validated paths).
func ExtractInputs(r *Report, dir string) error {
	if !r.Valid {
		return domain.E(domain.CodeInvalidInput, "refusing to extract an invalid bundle")
	}
	for name, b := range r.Files {
		rel, ok := strings.CutPrefix(name, "inputs/")
		if !ok {
			continue
		}
		dst := filepath.Join(dir, filepath.FromSlash(rel))
		if !strings.HasPrefix(dst, filepath.Clean(dir)+string(os.PathSeparator)) {
			return domain.E(domain.CodeInvalidInput, "path escapes replay dir: %s", name)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, b, 0o644); err != nil { // never executable
			return err
		}
	}
	return nil
}
