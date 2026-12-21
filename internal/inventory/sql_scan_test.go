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
	const lines = 300000 // about 9 MiB, 300k literals
	var b strings.Builder
	for i := 0; i < lines; i++ {
		fmt.Fprintf(&b, "q%d = \"SELECT status FROM orders\"\n", i)
	}
	if b.Len() < 8<<20 {
		t.Fatalf("test file too small: %d", b.Len())
	}
	start := time.Now()
	u := ScanSource(map[string][]byte{"app/big.py": []byte(b.String())}, "abcdef1234567890", s)
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("scan of %d literals took %s; it must be linear in the file size", lines, d)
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
