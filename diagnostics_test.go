package main

import (
	"bytes"
	"encoding/json"
	"jayulabs.org/mugicrew/eventlog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestActiveCPU(t *testing.T) {
	m := resourceWindow{samples: 6, high: map[string]float64{}}
	for _, v := range []float64{10, 90, 100, 100} {
		m.observeCPU(v)
	}
	if m.high["host_cpu_samples"] != 4 || m.high["host_cpu_mean_pct"] != 75 || m.high["host_cpu_over_90_pct"] != 50 {
		t.Fatal(m.high)
	}
}

func TestIncidentAttribution(t *testing.T) {
	e := eventlog.Event{Time: time.Unix(123, 0), Bead: "x-1", Msg: "reconcile.failed", Raw: map[string]any{"effort": "e1", "err": "verification needs a native retry: private"}}
	r, _ := stallEvent(e)
	if strings.Contains(r.Detail, "private") {
		t.Fatal(r)
	}
	var b bytes.Buffer
	rows := [][]string{
		{"1970-01-01T00:03:00Z", "x-2", "outcome", "effort.ended", "{}"},
		{"1970-01-01T00:02:10Z", "x-1", "outcome", "effort.ended", "{}"},
		{"1970-01-01T00:02:05Z", "x-1", "engine", "effort.failed", `{"cause":"child_exit","effort":"e1"}`},
		{r.Stamp, r.Bead, r.Source, r.Category, r.Detail},
		{r.Stamp, "x-3", "engine", "hitl.failed", "{}"},
		{r.Stamp, "x-3", "engine", "hitl.failed", "{}"},
	}
	if err := writeIncidents(&b, rows); err != nil {
		t.Fatal(err)
	}
	var got []incident
	for dec := json.NewDecoder(&b); dec.More(); {
		var item incident
		if err := dec.Decode(&item); err != nil {
			t.Fatal(err)
		}
		got = append(got, item)
	}
	if len(got) != 3 || got[0].Cause != "verification_retry" || got[0].Delay != 7000 || len(got[0].Events) != 2 || got[1].NextSuccess != "" {
		t.Fatal(got)
	}
}

func TestExpireOnlyClosedFinishedOutput(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	old := now.Add(-time.Hour)
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "0"} {
		id := strings.Repeat(name, 64)
		path := filepath.Join(dir, id)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		for file, data := range map[string]string{"result.json": `{"exit":0,"log":"../private"}`, "output.log": "text", "request.json": `{"id":"` + id + `","owner":"` + name + `"}`} {
			if name == "0" && file == "request.json" {
				data = `{"id":"` + id + `","owner":"0","attempt":"bad"}`
			}
			if name == "c" && file == "result.json" {
				continue
			}
			if name == "e" && file == "result.json" {
				data = "{}"
			}
			f := filepath.Join(path, file)
			if name == "f" && file == "output.log" {
				if err := os.Symlink("../private", f); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.WriteFile(f, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			if name != "d" {
				if err := os.Chtimes(f, old, old); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if err := expireOutputs(dir, now.Add(-time.Minute), func(string) ([][]string, error) { return [][]string{{"a"}, {"c"}, {"d"}, {"e"}, {"f"}, {"0"}}, nil }); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "0"} {
		path := filepath.Join(dir, strings.Repeat(name, 64))
		if _, err := os.Lstat(filepath.Join(path, "output.log")); os.IsNotExist(err) != (name == "a") {
			t.Fatal(name, err)
		}
		if _, err := os.Stat(filepath.Join(path, "request.json")); err != nil {
			t.Fatal(err)
		}
		if name != "c" {
			if _, err := os.Stat(filepath.Join(path, "result.json")); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestTestWaitIsNotRecovery(t *testing.T) {
	e := eventlog.Event{Time: time.Now(), Bead: "x-1", Msg: "effort.ended", Raw: map[string]any{"test_wait": true}}
	if recordsOutcome(e) {
		t.Fatal("test handoff counted as recovery")
	}
	delete(e.Raw, "test_wait")
	if !recordsOutcome(e) {
		t.Fatal("missed later successful effort")
	}
}

func TestCPUWindow(t *testing.T) {
	var w cpuWindow
	out := map[string]float64{}
	observe := func(sec int64, usage uint64, ok bool) { w.observe(time.Unix(sec, 0), usage, ok, out, "cores") }
	observe(0, 9000000, true)
	observe(1, 0, false)
	observe(2, 11000000, true)
	observe(3, 0, true)
	if len(out) != 0 {
		t.Fatal("missing or reset counters", out)
	}
	observe(4, 2000000, true)
	if out["cores"] != 2 {
		t.Fatal(out)
	}
	observe(7, 2000000, true)
	if out["cores"] != 0.5 {
		t.Fatal("expected a time-weighted mean", out)
	}
}
