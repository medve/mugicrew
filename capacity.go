package main

import (
	"encoding/json"
	"sync/atomic"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/internal/loadsample"
)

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
