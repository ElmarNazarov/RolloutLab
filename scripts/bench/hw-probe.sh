#!/bin/sh
# Print what a benchmark container sees as key=value lines (RL-NFR-02, RL-NFR-04): CPU model,
# logical CPUs, cgroup CPU quota and CPU set, memory limit, kernel. POSIX sh, no dependencies.
cg=/sys/fs/cgroup
first() { for f in "$@"; do [ -r "$f" ] && { tr -d '\n' < "$f"; return; }; done; echo unknown; }
echo "cpu_model=$(grep -m1 'model name' /proc/cpuinfo 2>/dev/null | cut -d: -f2- | sed 's/^ *//')"
echo "container_nproc=$(nproc 2>/dev/null || getconf _NPROCESSORS_ONLN)"
echo "container_cpuset=$(first $cg/cpuset.cpus.effective $cg/cpuset/cpuset.effective_cpus $cg/cpuset/cpuset.cpus)"
echo "container_cpu_max=$(first $cg/cpu.max)"
echo "container_memory_max=$(first $cg/memory.max $cg/memory/memory.limit_in_bytes)"
echo "container_mem_total_kb=$(awk '/^MemTotal/ {print $2}' /proc/meminfo 2>/dev/null)"
echo "kernel=$(uname -r)"
echo "arch=$(uname -m)"
