package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"jayulabs.org/mugicrew/contract"
)

func TestInteractiveUsageFallbackRequiresExactFreshRollout(t *testing.T) {
	const id = "00000000-0000-0000-0000-000000000001"
	const other = "00000000-0000-0000-0000-000000000002"
	const footer = "To continue this session, run:\n  codex resume " + id + "\n"
	const totals = `{"input_tokens":20,"cached_input_tokens":6,"output_tokens":3,"total_tokens":23}`
	const earlier = `{"input_tokens":10,"cached_input_tokens":3,"output_tokens":2,"total_tokens":12}`
	began := time.Date(2026, 12, 14, 23, 59, 59, 0, time.UTC)
	created := began.Add(2 * time.Second)
	ended := created.Add(time.Minute)
	for _, tc := range []struct {
		name, footer, id, cwd, extra string
		stale, duplicate, broken     bool
		want                         contract.ModelCost
	}{
		{name: "exact match across midnight", footer: footer, want: contract.ModelCost{In: 14, CacheRead: 6, Out: 3}},
		{name: "footer wins", footer: "Token usage: total=42 input=39 output=3\n" + footer, want: contract.ModelCost{In: 39, Out: 3}},
		{name: "foreign thread in matching filename", footer: footer, id: other},
		{name: "foreign workspace", footer: footer, cwd: "/different/worktree"},
		{name: "requires native context", footer: "codex resume " + id + "\n"},
		{name: "unexpected trailing output", footer: footer + "extra content"},
		{name: "missing thread id"},
		{name: "ambiguous thread", footer: footer + footer},
		{name: "previous session", footer: footer, stale: true},
		{name: "ambiguous matching files", footer: footer, duplicate: true},
		{name: "fork", footer: footer, extra: `,"forked_from_id":"` + other + `"`},
		{name: "parent", footer: footer, extra: `,"parent_thread_id":"` + other + `"`},
		{name: "partial total", footer: footer, broken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			cwd, err := os.Getwd()
			if err != nil {
				t.Fatal(err)
			}
			if tc.cwd != "" {
				cwd = tc.cwd
			}
			threadID := id
			if tc.id != "" {
				threadID = tc.id
			}
			timestamp := created
			if tc.stale {
				timestamp = began.Add(-time.Hour)
			}
			home := t.TempDir()
			t.Setenv("CODEX_HOME", home)
			dir := filepath.Join(home, "sessions", created.Format("2006/01/02"))
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			record := func(total string) string {
				return fmt.Sprintf(`{"type":"event_msg","timestamp":%q,"payload":{"type":"token_count","info":{"total_token_usage":%s}}}`+"\n",
					created.Add(time.Second).Format(time.RFC3339Nano), total)
			}
			data := fmt.Sprintf(`{"type":"session_meta","payload":{"id":%q,"cwd":%q,"source":"cli","timestamp":%q%s}}`+"\n",
				threadID, cwd, timestamp.Format(time.RFC3339Nano), tc.extra) + record(earlier) + record(totals) + record(totals)
			if tc.broken {
				data += record(`{"input_tokens":20,"output_tokens":3,"total_tokens":23}`)
			}
			write := func(prefix string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "rollout-"+prefix+"-"+id+".jsonl"), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("2026-12-15T00-00-01")
			if tc.duplicate {
				write("2026-12-15T00-00-02")
			}
			got := InteractiveUsage(tc.footer, began, ended).Models["codex-default"]
			if got != tc.want {
				t.Fatalf("usage=%+v, want %+v", got, tc.want)
			}
		})
	}
}
