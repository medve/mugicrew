package main

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/internal/loadsample"
	"jayulabs.org/mugicrew/testqueue"
)

const metricTTL = 14 * 24 * time.Hour
const stampFormat = "2006-01-02T15:04:05.000000000Z"

// Only pass counts off the scheduler. No database calls or file reads on its path.
type capacityGauge struct{ latest atomic.Pointer[capacity] }
type capacity struct{ Agents, Slots, Running, Waiting int }

func (g *capacityGauge) observe(a, s, r, w int) { g.latest.Store(&capacity{a, s, r, w}) }

type resourceWindow struct {
	sampler loadsample.Sampler
	start   time.Time
	samples int
	peak    capacity
	high    map[string]float64
}

func (m *resourceWindow) record(now time.Time, g *capacityGauge) error {
	c := g.latest.Swap(nil)
	if c != nil && (c.Agents > 0 || c.Running > 0) {
		if m.samples == 0 {
			m.start = now
			m.high = map[string]float64{}
		}
		m.samples++
		m.peak = capacity{max(c.Agents, m.peak.Agents), c.Slots, max(c.Running, m.peak.Running), max(c.Waiting, m.peak.Waiting)}
		for k, v := range m.sampler.Sample() {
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
func expireMetrics(now time.Time) error {
	if err := ensureLocal(); err != nil {
		return err
	}
	_, err := stallSQL("DELETE FROM mugicrew_stalls WHERE source IN ('load','test') AND stamp < " + stallHex(now.UTC().Add(-metricTTL).Format(stampFormat)))
	return err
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
	for _, k := range []string{"cpu_ms", "wall_ms", "maxrss_kb", "passed", "failed", "skipped", "slowest_seconds"} {
		if n, ok := e.Raw[k].(json.Number); ok {
			fields[k] = n
		}
	}
	var q testqueue.Entry
	file := filepath.Join(dir, "request.json")
	if data, err := os.ReadFile(file); err == nil && json.Unmarshal(data, &q) == nil && q.Owner == e.Bead && q.ID == request {
		r.Category = testqueue.SuiteLabel(q.Argv)
		fields["class"] = q.Class
		fields["attempt"] = q.Attempt
		started, err := os.Stat(filepath.Join(dir, "started"))
		if err == nil {
			if f, err := os.Stat(file); err == nil && !f.ModTime().After(started.ModTime()) {
				fields["wait_ms"] = started.ModTime().Sub(f.ModTime()).Milliseconds()
			}
			if fields["wall_ms"] == nil && e.Time.After(started.ModTime()) {
				fields["elapsed_ms"] = e.Time.Sub(started.ModTime()).Milliseconds()
			}
		}
		if r.Category == "scripts/validate.sh" {
			if name, secs, ok := testqueue.SlowestScript(filepath.Join(dir, "output.log")); ok {
				fields["slowest_script"] = name
				fields["slowest_seconds"] = secs
			}
		}
	}
	data, _ := json.Marshal(fields)
	r.Detail = string(data)
	return r
}
