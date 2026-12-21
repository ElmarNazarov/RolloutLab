package bundle

import (
	"crypto/rand"
	"testing"
	"time"

	"github.com/rolloutlab/rolloutlab/internal/domain"
)

func setLimits(t *testing.T, l limitSet) {
	t.Helper()
	old := limits
	limits = l
	t.Cleanup(func() { limits = old })
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

// RL-FR-27, Master 17.3: Build refuses, with RESOURCE_LIMIT and before anything is written, exactly
// what Inspect would refuse, and a bundle at the limits round-trips. Limits are lowered for the test.
func TestBuildEnforcesImportLimits(t *testing.T) {
	s := signer(t)
	now := time.Now()
	base := limitSet{bundleBytes: 1 << 20, entryBytes: 4096, totalBytes: 16384, entries: 10}

	roundTrip := func(t *testing.T, files map[string][]byte) error {
		t.Helper()
		data, _, err := Build(sample(), files, s)
		if err != nil {
			return err
		}
		if r := Inspect(data, []string{KeyID(s.Pub)}, now); !r.Valid {
			t.Fatalf("a bundle that Build accepted is refused by Inspect: %v", r.Problems)
		}
		return nil
	}
	mustLimit := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || domain.CodeOf(err) != domain.CodeResourceLimit {
			t.Fatalf("want RESOURCE_LIMIT, got %v", err)
		}
	}

	t.Run("entry just below, at, just above", func(t *testing.T) {
		setLimits(t, base)
		for _, size := range []int{4095, 4096} {
			if err := roundTrip(t, map[string][]byte{"inputs/a": randomBytes(t, size)}); err != nil {
				t.Fatalf("entry of %d bytes refused: %v", size, err)
			}
		}
		mustLimit(t, roundTrip(t, map[string][]byte{"inputs/a": randomBytes(t, 4097)}))
	})
	t.Run("entry count", func(t *testing.T) {
		setLimits(t, base)
		mk := func(n int) map[string][]byte {
			m := map[string][]byte{}
			for i := 0; i < n; i++ {
				m["inputs/f"+string(rune('a'+i))] = []byte("x")
			}
			return m
		}
		// manifest, signature and checksums take 3 of the 10 entries.
		for _, n := range []int{6, 7} {
			if err := roundTrip(t, mk(n)); err != nil {
				t.Fatalf("%d files refused: %v", n, err)
			}
		}
		mustLimit(t, roundTrip(t, mk(8)))
	})
	t.Run("total uncompressed", func(t *testing.T) {
		l := base
		l.totalBytes = 10000
		setLimits(t, l)
		// the manifest, signature and checksums count too: find the exact slack by probing.
		fit := 0
		for n := 9000; n > 0; n -= 50 {
			if err := roundTrip(t, map[string][]byte{"inputs/a": randomBytes(t, n/2), "inputs/b": randomBytes(t, n-n/2)}); err == nil {
				fit = n
				break
			}
		}
		if fit == 0 {
			t.Fatal("no size fits below the total limit")
		}
		mustLimit(t, roundTrip(t, map[string][]byte{"inputs/a": randomBytes(t, 4000), "inputs/b": randomBytes(t, 4000), "inputs/c": randomBytes(t, 4000)}))
	})
	t.Run("compressed bundle size", func(t *testing.T) {
		l := base
		l.bundleBytes = 3000
		setLimits(t, l)
		if err := roundTrip(t, map[string][]byte{"inputs/a": randomBytes(t, 1000)}); err != nil {
			t.Fatalf("small bundle refused: %v", err)
		}
		mustLimit(t, roundTrip(t, map[string][]byte{"inputs/a": randomBytes(t, 4000)}))
	})
}
