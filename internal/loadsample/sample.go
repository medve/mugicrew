// Package loadsample reads resource counters without recording raw system files.
package loadsample

import (
	"io/fs"
	"math"
	"os"
	"runtime"
	"strconv"
	"strings"
)

// Sampler retains the preceding host CPU counters. Use one per serial collector.
type Sampler struct {
	last cpu
}

type cpu struct{ busy, idle uint64 }

// Sample reports available metrics only. Memory values are in MiB. Host load
// and pressure are system-wide. Cgroup counters describe the caller's v2 group.
func (s *Sampler) Sample() map[string]any {
	return s.sample(os.DirFS("/"), runtime.GOOS, runtime.NumCPU())
}

func (s *Sampler) sample(root fs.FS, platform string, cpus int) map[string]any {
	m := map[string]any{"process_cpus": cpus, "effective_cpus": float64(cpus)}
	if platform != "linux" {
		return m
	}
	read := func(path string) string {
		b, err := fs.ReadFile(root, path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(b))
	}
	load, _, _ := strings.Cut(read("proc/loadavg"), " ")
	if n, err := strconv.ParseFloat(load, 64); err == nil && n >= 0 && !math.IsInf(n, 0) {
		m["host_load1"] = n
	}
	for _, resource := range []string{"cpu", "memory"} {
		line, _, _ := strings.Cut(read("proc/pressure/"+resource), "\n")
		if rest, ok := strings.CutPrefix(line, "some avg10="); ok {
			value, _, _ := strings.Cut(rest, " ")
			if n, err := strconv.ParseFloat(value, 64); err == nil && n >= 0 && n <= 100 {
				m["host_"+resource+"_psi_some_avg10"] = n
			}
		}
	}
	for line := range strings.SplitSeq(read("proc/meminfo"), "\n") {
		f := strings.Fields(line)
		if len(f) != 3 || f[2] != "kB" {
			continue
		}
		if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
			switch f[0] {
			case "MemTotal:":
				m["host_mem_total_mb"] = n / 1024
			case "MemAvailable:":
				m["host_mem_available_mb"] = n / 1024
			}
		}
	}
	line, _, _ := strings.Cut(read("proc/stat"), "\n")
	now, prev := counters(line), s.last
	s.last = now
	if prev != (cpu{}) && now.busy >= prev.busy && now.idle >= prev.idle {
		busy, idle := now.busy-prev.busy, now.idle-prev.idle
		if busy+idle > 0 {
			m["host_cpu_busy_pct"] = 100 * float64(busy) / float64(busy+idle)
		}
	}

	for line := range strings.SplitSeq(read("proc/self/cgroup"), "\n") {
		group, ok := strings.CutPrefix(line, "0::/")
		if !ok || (group != "" && !fs.ValidPath(group)) {
			continue
		}
		dir := "sys/fs/cgroup/"
		if group != "" {
			dir += group + "/"
		}
		if f := strings.Fields(read(dir + "cpu.max")); len(f) == 2 {
			quota, err := strconv.ParseUint(f[0], 10, 64)
			period, perr := strconv.ParseUint(f[1], 10, 64)
			if f[0] == "max" {
				m["cgroup_cpu_limit_cores"] = "max"
			} else if err == nil && perr == nil && quota > 0 && period > 0 {
				cores := float64(quota) / float64(period)
				m["cgroup_cpu_limit_cores"] = cores
				m["effective_cpus"] = min(float64(cpus), cores)
			}
		}
		for row := range strings.SplitSeq(read(dir+"cpu.stat"), "\n") {
			if v, ok := strings.CutPrefix(row, "usage_usec "); ok {
				if n, err := strconv.ParseUint(v, 10, 64); err == nil {
					m["cgroup_cpu_usage_usec"] = n
				}
			}
		}
		if n, err := strconv.ParseUint(read(dir+"memory.current"), 10, 64); err == nil {
			m["cgroup_memory_current_mb"] = n / (1 << 20)
		}
		limit := read(dir + "memory.max")
		if limit == "max" {
			m["cgroup_memory_limit_mb"] = "max"
		} else if n, err := strconv.ParseUint(limit, 10, 64); err == nil {
			m["cgroup_memory_limit_mb"] = n / (1 << 20)
		}
		break
	}
	return m
}

// The first eight fields exclude guest ticks already counted in user/nice.
// Treat iowait as idle. A failed read resets the interval.
func counters(line string) cpu {
	f := strings.Fields(line)
	if len(f) < 9 || f[0] != "cpu" {
		return cpu{}
	}
	var c cpu
	for i, field := range f[1:9] {
		n, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpu{}
		}
		if i == 3 || i == 4 {
			c.idle += n
		} else {
			c.busy += n
		}
	}
	return c
}
