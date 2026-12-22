package benchlab

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Host is the hardware and software the benchmark ran on (published with the results).
type Host struct {
	CPUModel      string `json:"cpuModel"`
	LogicalCPUs   int    `json:"logicalCpus"`
	MemTotalBytes int64  `json:"memTotalBytes"`
	OS            string `json:"os"`
	Arch          string `json:"arch"`
	Kernel        string `json:"kernel,omitempty"`
	DockerVersion string `json:"dockerVersion,omitempty"`
	DockerOS      string `json:"dockerOs,omitempty"`
	DockerCPUs    int    `json:"dockerCpus,omitempty"`
	DockerMemory  int64  `json:"dockerMemoryBytes,omitempty"`
	GoVersion     string `json:"goVersion"`
}

// ParseCPUInfo returns the first "model name" of /proc/cpuinfo.
func ParseCPUInfo(s string) string {
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), ":")
		if ok && strings.TrimSpace(k) == "model name" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ParseMemInfo returns MemTotal of /proc/meminfo in bytes.
func ParseMemInfo(s string) int64 {
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) >= 2 && f[0] == "MemTotal:" {
			kb, err := strconv.ParseInt(f[1], 10, 64)
			if err == nil {
				return kb * 1024
			}
		}
	}
	return 0
}

// DetectHost reads the host facts visible to this process (inside the harness container these are
// the Docker host's CPU and the container's view of memory; the Docker daemon facts are added by
// the caller).
func DetectHost() Host {
	h := Host{LogicalCPUs: runtime.NumCPU(), OS: runtime.GOOS, Arch: runtime.GOARCH, GoVersion: runtime.Version()}
	if b, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		h.CPUModel = ParseCPUInfo(string(b))
	}
	if b, err := os.ReadFile("/proc/meminfo"); err == nil {
		h.MemTotalBytes = ParseMemInfo(string(b))
	}
	if b, err := os.ReadFile("/proc/sys/kernel/osrelease"); err == nil {
		h.Kernel = strings.TrimSpace(string(b))
	}
	return h
}
