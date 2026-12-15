package main

import (
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/cfglayer"
	"jayulabs.org/mugicrew/eventlog"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/testqueue"
)

// Journal records never participate in scheduling. Keep them outside issues so
// a new observation does not update a ticket's activity or trigger a worker.
const journalSchema = "CREATE TABLE IF NOT EXISTS mugicrew_stalls (id CHAR(64) PRIMARY KEY, stamp VARCHAR(30), bead VARCHAR(255), source VARCHAR(16), category VARCHAR(64), detail TEXT)"

type stallRow struct{ ID, Stamp, Bead, Source, Category, Detail string }

func stallID(parts ...string) string {
	b, _ := json.Marshal(parts)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

var stallCode = regexp.MustCompile("^[a-zA-Z0-9_.:-]{1,128}$")

func stallEvent(e eventlog.Event) (stallRow, bool) {
	r := stallRow{Stamp: e.Time.UTC().Format(stampFormat), Bead: e.Bead, Source: "engine", Category: e.Msg}
	if !stallCode.MatchString(e.Bead) || e.Time.IsZero() {
		return stallRow{}, false
	}
	switch e.Msg {
	case "agent.stall":
		status, _ := e.Raw["status"].(string)
		switch status {
		case "retry", "hold", "behind-mainline":
		default:
			return stallRow{}, false
		}
		r.Source, r.Category = "agent", status
		// Only copy the validated outcome. The worker's explanation stays
		// on the bead rather than being copied into this journal.
		cause, _ := e.Raw["cause"].(string)
		switch cause {
		case "local-check", "migration-conflict", "test-environment", "technical-repair":
			status += " (" + cause + ")"
		}
		r.Detail = status + ". Check the stage record and bd comments " + e.Bead + " --json."
		r.ID = stallID(r.Stamp, e.Pid, e.Msg, e.Bead)
		return r, true
	case "sprint.idle", "sprint.testing", "sprint.assessed", "sprint.qa_return", "sprint.stage", "sprint.unavailable", "sprint.wait_ended", "effort.resumed", "handoff.unowned", "handoff.write_failed", "progression.stalled", "effort.paused", "hitl.failed", "session.failed", "effort.failed", "integrate.failed", "land.failed", "land.stalled", "land.pipeline_failed", "reconcile.failed", "claim.failed", "progression.awaiting_decision", "test_queue.rejected", "test_queue.completed":
	default:
		return stallRow{}, false
	}
	// Never copy stderr, raw error strings, task text, prompts or model output.
	fields := map[string]string{}
	for _, key := range []string{"kind", "parent", "cause", "status", "effort", "exit", "class", "request", "head", "dur_ms", "since", "profile", "pipeline", "ticket"} {
		if v, ok := e.Raw[key]; ok && stallCode.MatchString(fmt.Sprint(v)) {
			fields[key] = fmt.Sprint(v)
		}
	}
	if fields["cause"] == "" {
		if c := failureCause(e); c != "" {
			fields["cause"] = c
		}
	}
	data, _ := json.Marshal(fields)
	r.Detail = string(data)
	r.ID = stallID(r.Stamp, e.Pid, e.Msg, e.Bead)
	if e.Msg == "progression.stalled" && fields["since"] != "" {
		r.ID = stallID(e.Msg, e.Bead, fmt.Sprint(e.Raw["session"]), fields["cause"], fields["since"])
	}
	return r, true
}

// Use only hex literals for variable data. Never echo an SQL command on error.
func stallSQL(query string) (string, error) {
	out, err := bd.RunIn("", "sql", "--csv", query)
	if err != nil {
		return "", errors.New("stall journal database operation failed (check bd sql support and journal setup)")
	}
	return out, nil
}
func stallHex(s string) string { return fmt.Sprintf("X'%x'", s) }
func ensureLocal() error {
	check, err := readStalls("SELECT ignored FROM dolt_ignore WHERE pattern='mugicrew_stalls'")
	if err != nil || len(check) != 1 || check[0][0] != "1" {
		return errors.New("cannot confirm local Dolt ignore rule for the stall journal")
	}
	tracked, err := readStalls("SHOW TABLES AS OF 'HEAD' LIKE 'mugicrew_stalls'")
	if err != nil || len(tracked) > 0 {
		return errors.New("cannot write journal to a versioned table")
	}
	return nil
}
func saveStalls(rows []stallRow) error {
	if len(rows) == 0 {
		return nil
	}
	if err := ensureLocal(); err != nil {
		return err
	}
	const insert = "INSERT IGNORE INTO mugicrew_stalls (id,stamp,bead,source,category,detail) VALUES "
	var values []string
	size := 0
	flush := func() error {
		if len(values) == 0 {
			return nil
		}
		_, err := stallSQL(insert + strings.Join(values, ","))
		values = nil
		size = 0
		return err
	}
	for _, r := range rows {
		if len(r.Detail) > 48000 {
			return errors.New("stall journal record exceeds 48000 bytes")
		}
		v := "(" + strings.Join([]string{stallHex(r.ID), stallHex(r.Stamp), stallHex(r.Bead), stallHex(r.Source), stallHex(r.Category), stallHex(r.Detail)}, ",") + ")"
		if size+len(v) > 100000 {
			if err := flush(); err != nil {
				return err
			}
		}
		values = append(values, v)
		size += len(v) + 1
	}
	if err := flush(); err != nil {
		return err
	}
	p, err := readRetention(cfglayer.LocalPath("."))
	if err != nil {
		slog.Warn("stalls.cleanup_skipped")
		return nil
	}
	return trimHistory(p, readStalls, stallSQL)
}

type stallCursor struct {
	offset  eventlog.State
	pending map[string]bool
}

func syncStalls(path string, state *stallCursor) error {
	events, skipped, next, full, err := eventlog.ReadFrom(path, state.offset)
	if err != nil {
		return err
	}
	p, configErr := readRetention(cfglayer.LocalPath("."))
	cutoff := p.cutoff(time.Now())
	var rows []stallRow
	pending := maps.Clone(state.pending)
	if full || pending == nil {
		pending = map[string]bool{}
	}
	for _, e := range events {
		if configErr == nil && e.Time.Before(cutoff) {
			continue
		}
		if pending[e.Bead] && recordsOutcome(e) {
			delete(pending, e.Bead)
			stamp := e.Time.UTC().Format(stampFormat)
			rows = append(rows, stallRow{ID: stallID(stamp, e.Pid, e.Msg, e.Bead), Stamp: stamp, Bead: e.Bead, Source: "outcome", Category: e.Msg, Detail: "{}"})
		}
		if r, ok := stallEvent(e); ok {
			if e.Msg == "test_queue.completed" {
				r = completedRun(filepath.Dir(path), e, r)
			}
			if r.Source == "engine" {
				pending[e.Bead] = true
			}
			rows = append(rows, r)
		}
	}
	if err := saveStalls(rows); err != nil {
		return err
	}
	*state = stallCursor{offset: next, pending: pending}
	if skipped > 0 {
		slog.Warn("stalls.skipped", "lines", skipped)
	}
	return nil
}

func stallGraph(marker string, enable bool) (string, error) {
	data, err := os.ReadFile(marker)
	if err != nil && !(enable && os.IsNotExist(err)) {
		return "", err
	}
	id, err := git.GraphID()
	if err != nil {
		return "", err
	}
	if id == "" || (data != nil && string(data) != id) {
		return "", errors.New("stall journal belongs to a different Beads graph")
	}
	return id, nil
}

func collectStalls(common string, stop <-chan struct{}, gauge *capacityGauge) {
	path := filepath.Join(common, "mugicrew", "events.jsonl")
	var state stallCursor
	var meter resourceWindow
	var lastClean time.Time
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		if _, err := stallGraph(path+".stalls-enabled", false); err == nil {
			if err := meter.record(time.Now(), gauge); err != nil {
				slog.Warn("stalls.sample_failed")
			}
			if time.Since(lastClean) >= 24*time.Hour {
				testqueue.AtCommon(common).RecoverFixtures(func(owner string) bool {
					if !stallCode.MatchString(owner) {
						return false
					}
					rows, err := readStalls("SELECT id FROM issues WHERE status='closed' AND id=" + stallHex(owner))
					return err == nil && len(rows) == 1 && len(rows[0]) == 1 && rows[0][0] == owner
				})
				if err := expireMetrics(time.Now(), filepath.Dir(path)); err != nil {
					slog.Warn("stalls.cleanup_failed")
				} else {
					lastClean = time.Now()
				}
			}
			if err := syncStalls(path, &state); err != nil {
				slog.Warn("stalls.sync_failed", "err", err.Error())
			}
		} else if !os.IsNotExist(err) {
			slog.Warn("stalls.graph_unavailable")
		}
		select {
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// Preserve exact Markdown bytes and order. A changed or reordered prefix
// cannot silently replace a prior import. A partially completed import resumes.
func legacyRows(data string) ([]stallRow, error) {
	if !utf8.ValidString(data) || data == "" {
		return nil, errors.New("expected a nonempty UTF-8 journal")
	}
	var rows []stallRow
	start := time.Now().UTC()
	for line := range strings.SplitAfterSeq(data, "\n") {
		if line == "" {
			continue
		}
		n := fmt.Sprintf("%012d", len(rows)+1)
		rows = append(rows, stallRow{ID: stallID("legacy", n), Stamp: start.Add(time.Duration(len(rows))).Format(stampFormat), Source: "legacy", Category: "markdown", Detail: line})
	}
	return rows, nil
}
func readStalls(query string) ([][]string, error) {
	out, err := stallSQL(query)
	if err != nil {
		return nil, err
	}
	rec, err := csv.NewReader(strings.NewReader(out)).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rec) == 0 {
		return nil, nil
	}
	return rec[1:], nil
}
func legacyText() (string, error) {
	rows, err := readStalls("SELECT stamp,HEX(detail) FROM mugicrew_stalls WHERE source='legacy' ORDER BY stamp")
	if err != nil {
		return "", err
	}
	var b strings.Builder
	for _, r := range rows {
		if len(r) != 2 {
			return "", errors.New("invalid journal line order")
		}
		data, err := hex.DecodeString(r[1])
		if err != nil {
			return "", err
		}
		b.Write(data)
	}
	return b.String(), nil
}
func importStalls(path string, w io.Writer) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	rows, err := legacyRows(string(data))
	if err != nil {
		return err
	}
	p, err := readRetention(cfglayer.LocalPath("."))
	if err != nil {
		return err
	}
	old, err := legacyText()
	if err != nil {
		return err
	}
	if !strings.HasPrefix(string(data), old) || (len(old) < len(data) && old != "" && !strings.HasSuffix(old, "\n")) {
		return errors.New("existing journal differs, refusing to overwrite")
	}
	lineCount := len(rows)
	if old == string(data) {
		rows = nil
	} else {
		rows = rows[strings.Count(old, "\n"):]
	}
	used, err := journalSize(readStalls)
	if err != nil {
		return err
	}
	if err := checkImportSize(rows, p, used); err != nil {
		return err
	}
	if err := saveStalls(rows); err != nil {
		return err
	}
	got, err := legacyText()
	if err != nil {
		return err
	}
	if got != string(data) {
		return errors.New("import verification failed")
	}
	fmt.Fprintf(w, "Verified %d lines, %d bytes, SHA256 %x\n", lineCount, len(data), sha256.Sum256(data))
	return nil
}

func runStalls(args []string, w io.Writer) error {
	usage := errors.New("usage: mugicrew stalls enable | sync | status | import FILE | export | list|incidents|tests|load [--bead ID] [--limit N] | note ID --role agent|orchestrator --text TEXT [--incident ID]")
	if len(args) == 0 {
		return usage
	}
	path, err := eventlog.Resolve()
	if err != nil {
		return err
	}
	marker := path + ".stalls-enabled"
	id, err := stallGraph(marker, args[0] == "enable" && len(args) == 1)
	if os.IsNotExist(err) {
		return errors.New("stall journal disabled; use mugicrew stalls enable in the workspace first")
	}
	if err != nil {
		return err
	}
	if args[0] == "enable" && len(args) == 1 {
		if _, err = stallSQL("INSERT IGNORE INTO dolt_ignore (pattern,ignored) VALUES ('mugicrew_stalls',1)"); err != nil {
			return err
		}
		if err := ensureLocal(); err != nil {
			return err
		}
		if _, err = stallSQL(journalSchema); err != nil {
			return err
		}
		if err = syncStalls(path, &stallCursor{}); err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(marker), 0700); err != nil {
			return err
		}
		return os.WriteFile(marker, []byte(id), 0600)
	}
	fs := flag.NewFlagSet("stalls", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	switch args[0] {
	case "sync":
		if len(args) == 1 {
			if err := expireMetrics(time.Now(), filepath.Dir(path)); err != nil {
				return err
			}
			return syncStalls(path, &stallCursor{})
		}
	case "import":
		if len(args) == 2 {
			return importStalls(args[1], w)
		}
	case "export":
		if len(args) == 1 {
			data, err := legacyText()
			if err != nil {
				return err
			}
			_, err = io.WriteString(w, data)
			return err
		}
	case "note":
		role := fs.String("role", "", "")
		incident := fs.String("incident", os.Getenv(eventlog.EffortEnv), "")
		text := fs.String("text", "", "")
		if len(args) < 2 || !stallCode.MatchString(args[1]) || fs.Parse(args[2:]) != nil || fs.NArg() != 0 || (*role != "agent" && *role != "orchestrator") || strings.TrimSpace(*text) == "" || len(*text) > 2048 {
			return usage
		}
		if _, err := bd.Show(args[1]); err != nil {
			return err
		}
		if *incident == "" {
			last, err := readStalls("SELECT id FROM mugicrew_stalls WHERE source='engine' AND bead=" + stallHex(args[1]) + " AND category NOT IN ('progression.waiting','test_queue.started','test_queue.queued') ORDER BY stamp DESC LIMIT 1")
			if err != nil {
				return err
			}
			if len(last) > 0 {
				*incident = last[0][0]
			}
		}
		r := stallRow{ID: stallID(args[1], *incident, *role, *text), Stamp: time.Now().UTC().Format(stampFormat), Bead: args[1], Source: *role, Category: "note", Detail: *text}
		return saveStalls([]stallRow{r})
	case "status":
		if len(args) != 1 {
			return usage
		}
		out, err := stallSQL("SELECT source, COUNT(*) AS records, SUM(OCTET_LENGTH(detail)) AS detail_bytes, MAX(stamp) AS latest_utc_or_line FROM mugicrew_stalls GROUP BY source ORDER BY source")
		if err == nil {
			fmt.Fprintln(w, out)
		}
		return err
	case "list", "incidents", "tests", "load":
		bead := fs.String("bead", "", "")
		limit := fs.Int("limit", 30, "")
		if fs.Parse(args[1:]) != nil || fs.NArg() != 0 || *limit < 1 || *limit > 1000 {
			return usage
		}
		where := " WHERE source NOT IN ('load','test','outcome')"
		if args[0] == "incidents" {
			where = " WHERE source IN ('engine','outcome')"
		}
		if args[0] == "tests" {
			where = " WHERE source='test'"
		}
		if args[0] == "load" {
			where = " WHERE source='load'"
		}
		if *bead != "" {
			if !stallCode.MatchString(*bead) {
				return usage
			}
			where += " AND (bead=" + stallHex(*bead) + " OR (source='legacy' AND LOCATE(" + stallHex(*bead) + ",detail)>0))"
		}
		fields := "stamp,bead,source,category,detail"
		if args[0] == "tests" {
			fields += ",COALESCE((SELECT MIN(label) FROM labels WHERE issue_id=bead AND label LIKE 'kind:%'),'unknown')"
		}
		rows, err := readStalls("SELECT " + fields + " FROM mugicrew_stalls" + where + " ORDER BY stamp DESC,id DESC LIMIT " + strconv.Itoa(*limit))
		if err != nil {
			return err
		}
		if args[0] == "incidents" {
			return writeIncidents(w, rows)
		}
		enc := json.NewEncoder(w)
		for _, r := range rows {
			if len(r) < 5 {
				return errors.New("invalid stall row")
			}
			var detail any = r[4]
			if r[2] == "engine" || r[2] == "load" || r[2] == "test" {
				detail = json.RawMessage(r[4])
			}
			out := map[string]any{"at": r[0], "bead": r[1], "source": r[2], "event": r[3], "detail": detail}
			if len(r) == 6 {
				out["stage"] = strings.TrimPrefix(r[5], "kind:")
			}
			if err := enc.Encode(out); err != nil {
				return err
			}
		}
		return nil
	}
	return usage
}
