package bundle

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
