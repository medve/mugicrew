package codex

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"jayulabs.org/mugicrew/contract"
)

// InteractiveUsage meters a fresh, cleanly exited TUI. If its usage footer is
// absent or unusable, read the cumulative count for the exact native thread
// named by its exit footer. The two sources never contribute to the same meter.
func InteractiveUsage(screen string, began, ended time.Time) contract.Metered {
	if metered := ExitUsage(screen); len(metered.Models) > 0 {
		return metered
	}
	id := nativeExitThread(screen)
	cwd, err := os.Getwd()
	if err != nil || id == "" || ended.Before(began) || ended.Sub(began) > 31*24*time.Hour {
		return contract.Metered{}
	}
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return contract.Metered{}
		}
		home = filepath.Join(userHome, ".codex")
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return contract.Metered{}
	}
	defer root.Close()
	// The recorder uses local dates in paths and UTC in session metadata.
	start := began.UTC().AddDate(0, 0, -1)
	end := ended.UTC().AddDate(0, 0, 1).Format("2006/01/02")
	var rollout string
	for day := start; day.Format("2006/01/02") <= end; day = day.AddDate(0, 0, 1) {
		pattern := path.Join("sessions", day.Format("2006/01/02"), "rollout-*-"+id+".jsonl")
		matches, err := fs.Glob(root.FS(), pattern)
		if err != nil || len(matches) > 1 || len(matches) == 1 && rollout != "" {
			return contract.Metered{}
		}
		if len(matches) == 1 {
			rollout = matches[0]
		}
	}
	if rollout == "" {
		return contract.Metered{}
	}
	info, err := root.Lstat(rollout)
	if err != nil || !info.Mode().IsRegular() {
		return contract.Metered{}
	}
	f, err := root.Open(rollout)
	if err != nil {
		return contract.Metered{}
	}
	defer f.Close()
	return readRolloutUsage(f, id, cwd, began, ended)
}

func nativeExitThread(screen string) string {
	rows := visibleRows(screen)
	var id string
	for i, row := range rows {
		if resumeLine.MatchString(row.plain) {
			if id != "" || i == 0 || (rows[i-1].plain != "To continue this session, run:" && rows[i-1].plain != "To reconnect, run:") {
				return ""
			}
			id = strings.TrimPrefix(row.plain, "codex resume ")
		} else if id != "" && !strings.HasPrefix(row.plain, "Token usage") && !strings.HasPrefix(row.plain, "Or run codex resume and select ") {
			return ""
		}
	}
	return id
}

func readRolloutUsage(r io.Reader, id, cwd string, began, ended time.Time) contract.Metered {
	var empty contract.Metered
	limited := &io.LimitedReader{R: r, N: 64 << 20}
	scan := bufio.NewScanner(limited)
	scan.Buffer(make([]byte, 64<<10), 4<<20)
	if !scan.Scan() {
		return empty
	}
	var header struct {
		Type    string
		Payload struct {
			ID, Cwd, Source string
			ForkedFromID    string `json:"forked_from_id"`
			ParentThreadID  string `json:"parent_thread_id"`
			Timestamp       time.Time
		}
	}
	if json.Unmarshal(scan.Bytes(), &header) != nil || header.Type != "session_meta" {
		return empty
	}
	meta := header.Payload
	if meta.ID != id || meta.Cwd != cwd || meta.Source != "cli" || meta.ForkedFromID != "" || meta.ParentThreadID != "" ||
		meta.Timestamp.Before(began.Truncate(time.Millisecond)) || meta.Timestamp.After(ended) {
		return empty
	}
	type totals struct {
		Input  *int64 `json:"input_tokens"`
		Cached *int64 `json:"cached_input_tokens"`
		Output *int64 `json:"output_tokens"`
		Total  *int64 `json:"total_tokens"`
	}
	var latest totals
	for scan.Scan() {
		var event struct {
			Type      string
			Timestamp time.Time
			Payload   struct {
				Type string
				Info *struct {
					Total totals `json:"total_token_usage"`
				}
			}
		}
		if json.Unmarshal(scan.Bytes(), &event) != nil || event.Type == "session_meta" {
			return empty
		}
		if event.Type == "event_msg" && event.Payload.Type == "token_count" && event.Payload.Info != nil {
			if event.Timestamp.Before(meta.Timestamp) || event.Timestamp.After(ended) {
				return empty
			}
			latest = event.Payload.Info.Total
		}
	}
	if scan.Err() != nil || limited.N == 0 || latest.Total == nil || latest.Cached == nil || latest.Input == nil || latest.Output == nil ||
		*latest.Total <= 0 || *latest.Cached < 0 || *latest.Input < *latest.Cached || *latest.Output < 0 || *latest.Total-*latest.Input != *latest.Output {
		return empty
	}
	return contract.Metered{Cost: contract.Cost{Models: map[string]contract.ModelCost{
		"codex-default": {In: *latest.Input - *latest.Cached, CacheRead: *latest.Cached, Out: *latest.Output},
	}}}
}
