package benchlab

import "testing"

func TestParseHostFacts(t *testing.T) {
	cpu := "processor\t: 0\nvendor_id\t: GenuineIntel\nmodel name\t: Intel(R) Xeon(R) Gold 6338 CPU @ 2.00GHz\nprocessor\t: 1\nmodel name\t: other\n"
	if got := ParseCPUInfo(cpu); got != "Intel(R) Xeon(R) Gold 6338 CPU @ 2.00GHz" {
		t.Fatalf("cpu %q", got)
	}
	if got := ParseMemInfo("MemTotal:       32768000 kB\nMemFree: 1 kB\n"); got != 32768000*1024 {
		t.Fatalf("mem %d", got)
	}
	if ParseCPUInfo("") != "" || ParseMemInfo("x") != 0 {
		t.Fatal("empty input")
	}
	if h := DetectHost(); h.LogicalCPUs <= 0 || h.GoVersion == "" {
		t.Fatalf("%+v", h)
	}
}
