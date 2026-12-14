package loadsample

import (
	"maps"
	"testing"
	"testing/fstest"
)

func TestLinux(t *testing.T) {
	file := func(s string) *fstest.MapFile { return &fstest.MapFile{Data: []byte(s)} }
	root := fstest.MapFS{
		"proc/loadavg":                        file("2.38 1.2 1.4 2/6 12\n"),
		"proc/meminfo":                        file("MemTotal: 4096 kB\nMemAvailable: 2048 kB\n"),
		"proc/pressure/cpu":                   file("some avg10=0.00 avg60=1.11\nfull avg10=42"),
		"proc/pressure/memory":                file("some avg10=3.45 avg60=2"),
		"proc/stat":                           file("cpu 10 0 0 2 0 0 0 0 3 0\ncpu0 0"),
		"proc/self/cgroup":                    file("0::/worker\n"),
		"sys/fs/cgroup/worker/cpu.max":        file("150000 100000"),
		"sys/fs/cgroup/worker/cpu.stat":       file("usage_usec 42\nuser_usec 30"),
		"sys/fs/cgroup/worker/memory.current": file("1048576"),
		"sys/fs/cgroup/worker/memory.max":     file("2097152"),
	}
	var s Sampler
	want := map[string]any{
		"process_cpus": 4, "effective_cpus": 1.5,
		"host_load1": 2.38, "host_mem_available_mb": uint64(2), "host_mem_total_mb": uint64(4),
		"host_cpu_psi_some_avg10": 0.0, "host_memory_psi_some_avg10": 3.45,
		"cgroup_cpu_limit_cores": 1.5, "cgroup_cpu_usage_usec": uint64(42),
		"cgroup_memory_current_mb": uint64(1), "cgroup_memory_limit_mb": uint64(2),
	}
	if got := s.sample(root, "linux", 4); !maps.Equal(got, want) {
		t.Fatalf("first sample %v, want %v", got, want)
	}
	root["proc/stat"] = file("cpu 12 0 1 2 1 0 0 0 4 0")
	want["host_cpu_busy_pct"] = 75.0
	if got := s.sample(root, "linux", 4); !maps.Equal(got, want) {
		t.Fatalf("second sample %v, want %v", got, want)
	}
	for _, stat := range []string{"cpu 12 0 1 2 1 0 0 0", "cpu 1 0 0 1 0 0 0 0", "", "cpu 20 0 1 3 1 0 0 0"} {
		root["proc/stat"] = file(stat)
		if _, ok := s.sample(root, "linux", 4)["host_cpu_busy_pct"]; ok {
			t.Errorf("reported busy after unchanged, reset or missing counters %q", stat)
		}
	}
}

func TestUnavailableAndUnlimited(t *testing.T) {
	var s Sampler
	root := fstest.MapFS{
		"proc/loadavg":             {Data: []byte("NaN")},
		"proc/pressure/cpu":        {Data: []byte("some avg10=+Inf")},
		"proc/self/cgroup":         {Data: []byte("0::/")},
		"sys/fs/cgroup/cpu.max":    {Data: []byte("max 100000")},
		"sys/fs/cgroup/memory.max": {Data: []byte("max")},
	}
	want := map[string]any{"process_cpus": 2, "effective_cpus": 2.0}
	if got := s.sample(root, "darwin", 2); !maps.Equal(got, want) {
		t.Fatalf("non-Linux sample %v", got)
	}
	want["cgroup_cpu_limit_cores"], want["cgroup_memory_limit_mb"] = "max", "max"
	if got := s.sample(root, "linux", 2); !maps.Equal(got, want) {
		t.Fatalf("partial sample %v", got)
	}
}
