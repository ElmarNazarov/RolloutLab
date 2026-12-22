package inventory

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// RL-FR-27, RL-FR-04, Master 17.3: scanning a large untrusted source file full of SQL-looking literals
// is linear in its size (line numbers are counted incrementally, the file is not copied per literal),
// and still reports the right line for every literal.
func TestScanSourceLargeFileIsLinear(t *testing.T) {
	s := NewSchema()
	ApplyDDL(s, "CREATE TABLE orders (id bigserial PRIMARY KEY, sku text, status text);")
	build := func(lines int) []byte {
		var b strings.Builder
		for i := 0; i < lines; i++ {
			fmt.Fprintf(&b, "q%d = \"SELECT status FROM orders\"\n", i)
		}
		return []byte(b.String())
	}
	const small, lines = 75000, 300000 // the large file is about 9 MiB, 300k literals
	smallSrc, bigSrc := build(small), build(lines)
	if len(bigSrc) < 8<<20 {
		t.Fatalf("test file too small: %d", len(bigSrc))
	}
	// Linearity is judged by the ratio of scan times for a 4x larger file, which does not depend
	// on how fast the machine is: linear scanning gives about 4x, quadratic about 16x. The best
	// of three runs of each size damps scheduler noise; the absolute cap only catches a hang.
	best := func(src []byte) (time.Duration, Usage) {
		var min time.Duration
		var u Usage
		for i := 0; i < 3; i++ {
			start := time.Now()
			u = ScanSource(map[string][]byte{"app/big.py": src}, "abcdef1234567890", s)
			if d := time.Since(start); i == 0 || d < min {
				min = d
			}
		}
		return min, u
	}
	ds, _ := best(smallSrc)
	dl, u := best(bigSrc)
	if dl > 8*ds+200*time.Millisecond || dl > 60*time.Second {
		t.Fatalf("scan of %d literals took %s against %s for %d; it must be linear in the file size", lines, dl, ds, small)
	}
	if len(u.Evidence) != lines {
		t.Fatalf("got %d evidence entries, want %d", len(u.Evidence), lines)
	}
	if first, last := u.Evidence[0], u.Evidence[lines-1]; first != "app/big.py@abcdef123456:1" || last != fmt.Sprintf("app/big.py@abcdef123456:%d", lines) {
		t.Fatalf("wrong line numbers: first %q last %q", first, last)
	}
}

// RL-FR-27: a file that is not a source file is skipped without being copied or scanned.
func TestScanSourceSkipsNonSourceFiles(t *testing.T) {
	s := NewSchema()
	ApplyDDL(s, "CREATE TABLE orders (id bigserial PRIMARY KEY, status text);")
	u := ScanSource(map[string][]byte{"data/blob.bin": []byte("\"SELECT status FROM orders\"")}, "c", s)
	if len(u.Evidence) != 0 || len(u.Reads) != 0 {
		t.Fatalf("non-source file scanned: %+v", u)
	}
}
