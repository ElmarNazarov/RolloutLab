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

// Signer holds the server's signing key.
type Signer struct {
	Priv ed25519.PrivateKey
	Pub  ed25519.PublicKey
}

func KeyID(pub ed25519.PublicKey) string {
	h := sha256.Sum256(pub)
	return "ed25519:" + hex.EncodeToString(h[:8])
}

// LoadOrCreateSigner reads an ed25519 seed (hex) from path, creating it with 0600 if absent.
func LoadOrCreateSigner(p string) (*Signer, error) {
	b, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		_, priv, gerr := ed25519.GenerateKey(rand.Reader)
		if gerr != nil {
			return nil, gerr
		}
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return nil, err
		}
		if err := os.WriteFile(p, []byte(hex.EncodeToString(priv.Seed())), 0o600); err != nil {
			return nil, err
		}
		return &Signer{Priv: priv, Pub: priv.Public().(ed25519.PublicKey)}, nil
	}
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, domain.E(domain.CodeInvalidInput, "signing key %s is malformed", p)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	return &Signer{Priv: priv, Pub: priv.Public().(ed25519.PublicKey)}, nil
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
	names := make([]string, 0, len(files))
	for n := range files {
		if !validPath(n) || n == "manifest.json" || n == "signature.json" {
			return nil, nil, domain.E(domain.CodeInvalidInput, "invalid bundle path %q", n)
		}
		names = append(names, n)
	}
	sort.Strings(names)
	m.Files = nil
	var checks strings.Builder
	for _, n := range names {
		m.Files = append(m.Files, FileRef{Path: n, SHA256: sum(files[n]), Size: int64(len(files[n]))})
		fmt.Fprintf(&checks, "%s  %s\n", sum(files[n]), n)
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
	if err := write("checksums.sha256", []byte(checks.String())); err != nil {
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
	return buf.Bytes(), &m, nil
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
	if len(data) > MaxBundleBytes {
		bad("bundle exceeds %d bytes", MaxBundleBytes)
		return r
	}
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		bad("not a zip archive: %v", err)
		return r
	}
	if len(zr.File) > MaxEntries {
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
		if f.UncompressedSize64 > MaxEntryBytes {
			bad("entry %q too large", name)
			continue
		}
		rc, err := f.Open()
		if err != nil {
			bad("entry %q: %v", name, err)
			continue
		}
		b, err := io.ReadAll(io.LimitReader(rc, MaxEntryBytes+1))
		rc.Close()
		if err != nil || int64(len(b)) > MaxEntryBytes {
			bad("entry %q unreadable or over limit", name)
			continue
		}
		total += int64(len(b))
		if total > MaxTotalBytes {
			bad("bundle expands beyond %d bytes", MaxTotalBytes)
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
			r.SignatureValid = ed25519.Verify(pub, mb, val) && sig.KeyID == r.KeyID
			if !r.SignatureValid {
				bad("signature does not verify")
			}
			for _, t := range trusted {
				if t == r.KeyID {
					r.Trusted = true
				}
			}
		}
	}
	if m.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339, m.ExpiresAt); err == nil && now.After(t) {
			r.Expired = true
			bad("bundle expired at %s", m.ExpiresAt)
		}
	}
	r.Valid = len(r.Problems) == 0
	return r
}

// TrustedKeys parses a comma-separated key id list (ROLLOUTLAB_TRUSTED_KEYS).
func TrustedKeys(s string) []string {
	var out []string
	for _, k := range strings.Split(s, ",") {
		if k = strings.TrimSpace(k); k != "" {
			out = append(out, k)
		}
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
