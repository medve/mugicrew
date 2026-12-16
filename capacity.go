package main

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/internal/loadsample"
)

// Historical requests are read only for diagnostics and log expiry.
type historicalTest struct {
	ID, Owner, Class     string
	Argv                 []string
	Attempt              int
	ClassifierVersion    int    `json:"classifier_version"`
	ClassificationReason string `json:"classification_reason"`
	CommandSignature     string `json:"command_signature"`
}

const stampFormat = "2006-01-02T15:04:05.000000000Z"

// Only pass counts off the scheduler. No database calls or file reads on its path.
type capacityGauge struct{ latest atomic.Pointer[capacity] }
type capacity struct{ Agents, Slots int }

func (g *capacityGauge) observe(a, s int) { g.latest.Store(&capacity{a, s}) }

type resourceWindow struct {
	groupCPU, loopCPU, reapedCPU cpuWindow

	sampler            loadsample.Sampler
	start              time.Time
	samples            int
	cpuSamples, cpuHot int
	cpuSum             float64
	peak               capacity
	high               map[string]float64
}

func (m *resourceWindow) record(now time.Time, g *capacityGauge) error {
	c := g.latest.Swap(nil)
	if c != nil && c.Agents > 0 {
		if m.samples == 0 {
			m.start = now
			m.high = map[string]float64{}
		}
		m.samples++
		m.peak = capacity{max(c.Agents, m.peak.Agents), c.Slots}
		sample := m.sampler.Sample()
		usage, ok := sample["cgroup_cpu_usage_usec"].(uint64)
		m.groupCPU.observe(now, usage, ok, m.high, "cgroup_cpu_mean_cores")
		m.loopCPU.read(now, syscall.RUSAGE_SELF, m.high, "loop_cpu_mean_cores")
		m.reapedCPU.read(now, syscall.RUSAGE_CHILDREN, m.high, "reaped_cpu_mean_cores")
		for k, v := range sample {
			var n float64
			switch x := v.(type) {
			case float64:
				n = x
			case uint64:
				n = float64(x)
			default:
				continue
			}
			if k == "cgroup_cpu_usage_usec" {
				continue
			}
			if k == "host_cpu_busy_pct" {
				m.observeCPU(n)
			}
			prev, ok := m.high[k]
			if !ok || (k == "host_mem_available_mb" && n < prev) || (k != "host_mem_available_mb" && n > prev) {
				m.high[k] = n
			}
		}
	}
	if m.samples == 0 || now.Sub(m.start) < 15*time.Minute {
		return nil
	}
	stamp := m.start.UTC().Format(stampFormat)
	data, err := json.Marshal(map[string]any{"samples": m.samples, "peak": m.peak, "resources": m.high})
	if err != nil {
		return err
	}
	row := stallRow{ID: stallID("load", stamp), Source: "load", Stamp: stamp, Category: "capacity", Detail: string(data)}
	if err := saveStalls([]stallRow{row}); err != nil {
		return err
	}
	*m = resourceWindow{}
	return nil
}

// The queue already persists each request, start marker and result. Read only
// that request, including for historical runs with no resource counters.
func completedRun(base string, e eventlog.Event, r stallRow) stallRow {
	request, _ := e.Raw["request"].(string)
	if b, err := hex.DecodeString(request); err != nil || len(b) != 32 {
		return r
	}
	r.Source = "test"
	r.ID = stallID("test", request)
	dir := filepath.Join(base, "test-queue", request)
	var fields map[string]any
	if json.Unmarshal([]byte(r.Detail), &fields) != nil {
		return r
	}
	for _, k := range []string{"cpu_ms", "wall_ms", "maxrss_kb", "tap_reports", "tap_assertions", "tests", "passed", "failed", "skipped", "slowest_seconds"} {
		if n, ok := e.Raw[k].(json.Number); ok {
			fields[k] = n
		}
	}
	if started, ok := e.Raw["process_started"].(bool); ok {
		fields["process_started"] = started
	}
	switch e.Raw["fixture"] {
	case "shared", "independent", "broad":
		fields["fixture"] = e.Raw["fixture"]
	}
	var q historicalTest
	file := filepath.Join(dir, "request.json")
	if data, err := os.ReadFile(file); err == nil && json.Unmarshal(data, &q) == nil && q.Owner == e.Bead && q.ID == request {
		if slices.Contains(q.Argv, "scripts/validate.sh") {
			r.Category = "scripts/validate.sh"
		}
		fields["class"] = q.Class
		if q.ClassifierVersion > 0 {
			fields["classifier_version"] = q.ClassifierVersion
		}
		if q.ClassificationReason != "" {
			fields["classification_reason"] = q.ClassificationReason
			fields["command_signature"] = q.CommandSignature
		}
		fields["attempt"] = q.Attempt
		started, err := os.Stat(filepath.Join(dir, "started"))
		if err == nil {
			fields["started_at"] = started.ModTime().UTC().Format(time.RFC3339Nano)
			if f, err := os.Stat(file); err == nil && !f.ModTime().After(started.ModTime()) {
				fields["wait_ms"] = started.ModTime().Sub(f.ModTime()).Milliseconds()
			}
			if fields["wall_ms"] == nil && e.Time.After(started.ModTime()) {
				fields["elapsed_ms"] = e.Time.Sub(started.ModTime()).Milliseconds()
			}
		}

	}
	data, _ := json.Marshal(fields)
	r.Detail = string(data)
	return r
}

// The first sample after startup has no preceding counter. Exclude missing
// readings from both denominators, even when other resources were sampled.
func (m *resourceWindow) observeCPU(n float64) {
	m.cpuSamples++
	m.cpuSum += n
	if n > 90 {
		m.cpuHot++
	}
	m.high["host_cpu_samples"] = float64(m.cpuSamples)
	m.high["host_cpu_mean_pct"] = m.cpuSum / float64(m.cpuSamples)
	m.high["host_cpu_over_90_pct"] = 100 * float64(m.cpuHot) / float64(m.cpuSamples)
}

// CPU time in the caller's cgroup includes the loop. Reaped children can
// report work done before this window, so keep each counter separate.
type cpuWindow struct {
	at         time.Time
	last, used uint64
	elapsed    time.Duration
}

func (w *cpuWindow) read(now time.Time, who int, out map[string]float64, key string) {
	var r syscall.Rusage
	err := syscall.Getrusage(who, &r)
	w.observe(now, uint64(r.Utime.Nano()+r.Stime.Nano())/1000, err == nil, out, key)
}

func (w *cpuWindow) observe(now time.Time, usage uint64, ok bool, out map[string]float64, key string) {
	if !ok {
		w.at = time.Time{}
		return
	}
	if !w.at.IsZero() && now.After(w.at) && usage >= w.last {
		w.elapsed += now.Sub(w.at)
		w.used += usage - w.last
		out[key] = float64(w.used) / 1e6 / w.elapsed.Seconds()
	}
	w.at, w.last = now, usage
}
