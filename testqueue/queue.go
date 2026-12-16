// Package testqueue stores local verification requests and schedules their supervisors.
package testqueue

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/contract"
)

type Class string

const (
	Heavy Class = "heavy"
	Light Class = "light"
)

type Status string

const (
	Queued  Status = "queued"
	Running Status = "running"
	Done    Status = "done"
)

type Limits struct{ Heavy, Light int }

// Request is bound to the original stage and committed effort checkout. Root is
// the controller worktree and Dir is its repository (possibly nested).
// Attempt is incremented only for an intentional repeat of the same command.
type Request struct {
	Report       string   `json:"report,omitempty"`
	Continuation string   `json:"continuation,omitempty"`
	Owner        string   `json:"owner"`
	Head         string   `json:"head"`
	Root         string   `json:"root"`
	Dir          string   `json:"dir"`
	Argv         []string `json:"argv"`
	Attempt      int      `json:"attempt"`
	Runtime      string   `json:"runtime,omitempty"`
	RetryReason  string   `json:"retry_reason,omitempty"`
}

func (r Request) validate() error {
	if r.Owner == "" || !filepath.IsAbs(r.Dir) || !filepath.IsAbs(r.Root) || r.Attempt < 1 || len(r.Argv) == 0 || r.Argv[0] == "" {
		return errors.New("invalid test request owner, checkout, attempt or command")
	}
	if strings.TrimSpace(r.Runtime) == "" {
		return errors.New("test request needs an approved runtime")
	}
	if _, err := hex.DecodeString(r.Head); err != nil || len(r.Head) != 40 && len(r.Head) != 64 {
		return errors.New("test request needs a full Git revision")
	}
	return nil
}

// SameScope identifies the same effort repository within this workspace.
// The physical path still belongs to the request ID and worker checks.
func (r Request) SameScope(other Request) bool {
	if r.Owner != other.Owner || r.Head != other.Head || r.Runtime != other.Runtime {
		return false
	}
	rel, err := filepath.Rel(r.Root, r.Dir)
	return err == nil && filepath.IsLocal(rel) && filepath.Join(other.Root, rel) == other.Dir
}

// ProjectSetup produces files in one worktree. Only the checks using those
// files can survive its removal.
func ProjectSetup() []string { return []string{"bash", "scripts/worktree-refresh.sh"} }

// Only native check runners have portable evidence. Explicit shell commands
// and paths into the removed worktree stay in diagnostic history.
func (e Entry) portable() bool {
	a := e.Argv
	if len(a) < 2 || slices.ContainsFunc(a, func(arg string) bool { return strings.Contains(arg, e.Root) }) {
		return false
	}
	return a[0] == projectHelper && a[1] == "." ||
		a[0] == "scripts/ci/bin/test-shell" || StackName(a) != "" ||
		slices.Equal(a, []string{"bash", "scripts/test-corpus-go.sh", "connect"}) ||
		len(a) >= 8 && a[0] == "bash" && a[1] == "-ec" && a[2] == SchemaBatch ||
		len(a) == 2 && a[0] == "make" && (a[1] == "test-db" || a[1] == "test-api") ||
		slices.Equal(a, []string{"make", "-j", "check"}) ||
		len(a) == 4 && a[0] == "env" && strings.HasPrefix(a[1], "CASELAW_CI_ROOT=") && a[2] == "make" && a[3] == "all"
}

// Rejections issued by older controllers have no result of their own.
// Keep a local rejection addressable for a retry already in progress.
func (q Queue) duplicate(e Entry) bool {
	return e.Result != nil && e.Result.Exit == -1 && e.Result.Log == q.path(e.ID, "rejected.log") &&
		strings.HasPrefix(e.Result.Error, "No test ran. Request ") && strings.Contains(e.Result.Error, " already ran on this revision in another checkout.")
}

func (r Request) id() string {
	r.Report, r.Continuation, r.RetryReason = "", "", "" // Metadata must not create a second attempt.
	data, _ := json.Marshal(r)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

type Result struct {
	Services *contract.ServiceProgress `json:"services,omitempty"`
	CorpusDB bool                      `json:"corpus_db,omitempty"`
	Exit     int                       `json:"exit"` // -1 means the test could not complete
	Log      string                    `json:"log"`
	Error    string                    `json:"error,omitempty"`
}

type Rejection struct {
	Cause   string
	Message string
}

type Entry struct {
	Plan *ProjectPlan `json:"project_plan,omitempty"`
	ID   string       `json:"id"`
	Request
	Class                Class  `json:"class"`
	ClassificationReason string `json:"classification_reason,omitempty"`
	fixture              byte
	ClassifierVersion    int     `json:"classifier_version,omitempty"`
	CommandSignature     string  `json:"command_signature,omitempty"`
	Status               Status  `json:"-"`
	Result               *Result `json:"-"`
}

// AtCommon shares the queue among the controller's linked and nested worktrees.
func AtCommon(common string) Queue {
	if common == "" {
		return Queue{}
	}
	return Queue{Dir: filepath.Join(common, "mugicrew", "test-queue")}
}

type Queue struct{ Dir string }

func (q Queue) path(id, name string) string { return filepath.Join(q.Dir, id, name) }

// Submit persists one request. Repeating the same request returns the existing
// ID even across controller restarts. Pending entries stay in arrival order.
func (q Queue) Submit(r Request) (string, error) {
	return q.submit(r, Rejection{}, nil)
}

// SubmitRejected records a known prerequisite failure for the original stage
// without putting the test in line for a slot.
func (q Queue) SubmitRejected(r Request, rejection Rejection) (string, error) {
	return q.submit(r, rejection, nil)
}

func (q Queue) submit(r Request, rejection Rejection, plan *ProjectPlan) (string, error) {
	id := r.id()
	if err := r.validate(); err != nil {
		return "", err
	}
	return id, q.locked(true, func() error {
		entries, err := q.entries()
		if err != nil {
			return err
		}
		newerReceipt := false
		var prior Entry
		for i := len(entries) - 1; i >= 0; i-- {
			entry := entries[i]
			if entry.Owner != r.Owner {
				continue
			}
			if entry.ID == id {
				if newerReceipt {
					// Latest must return the requested receipt on resumption.
					entries = append(slices.Delete(entries, i, i+1), entry)
					return writeJSON(filepath.Join(q.Dir, "queue.json"), entries)
				}
				return nil
			}
			if entry.Status != Done {
				return errors.New("stage already has a pending test request")
			}
			if entry.Request.SameScope(r) && slices.Equal(entry.Argv, r.Argv) {
				if entry.Root != r.Root && (slices.Equal(r.Argv, ProjectSetup()) || q.duplicate(entry)) {
					continue
				}
				if prior.ID == "" || entry.Root == prior.Root && entry.Attempt > prior.Attempt {
					prior = entry
				}
			}
			newerReceipt = true
		}
		if prior.ID != "" && rejection.Cause == "" && prior.Result != nil && prior.Result.Exit > 0 && (prior.Plan != nil || prior.Argv[0] == projectHelper) &&
			projectReceipt(prior, contract.CheckReceipt{}, prior.Root != r.Root).NeedsChange {
			return errors.New("a changed test passed on the base; change the regression test or reviewed scope before retrying")
		}
		if prior.ID != "" && rejection.Cause == "" &&
			(r.Attempt != prior.Attempt+1 || !contract.RetryExplained(prior.ID, r.RetryReason)) {
			if prior.Root == r.Root {
				return errors.New("unchanged test requires the next attempt and a repair detail naming the previous receipt")
			}
			rejection = Rejection{"unchanged_check", fmt.Sprintf("Request %s already ran on this revision in another checkout. Reuse its result or explain the repair before retrying.", prior.ID)}
		}
		if err := os.MkdirAll(q.path(id, ""), 0700); err != nil {
			return err
		}
		entry := Entry{ID: id, Request: r, Plan: plan}
		entry.classify()
		if err := writeJSON(q.path(id, "request.json"), entry); err != nil {
			return err
		}
		// Keep worker evidence only in the immutable request, out of the hot queue index.
		entry.Report = ""
		if _, err := testHelperIndex(r.Argv); err != nil && rejection.Cause == "" {
			rejection = Rejection{Cause: "unsupported_helper", Message: err.Error()}
		}
		if rejection.Cause != "" {
			if err := q.reject(entry, rejection); err != nil {
				return err
			}
		}
		return writeJSON(filepath.Join(q.Dir, "queue.json"), append(entries, entry))
	})
}

// Report loads the original handoff only for a matching, completed request.
// Missing evidence (including older queue entries) needs a worker.
func (q Queue) Report(e Entry) string {
	var saved Entry
	if e.Continuation == "" || e.Status != Done || e.Request.id() != e.ID ||
		readJSON(q.path(e.ID, "request.json"), &saved) != nil || saved.ID != e.ID ||
		saved.Request.id() != e.ID || saved.Continuation != e.Continuation {
		return ""
	}
	return saved.Report
}

func (q Queue) Entries() (entries []Entry, err error) {
	err = q.locked(false, func() error {
		entries, err = q.entries()
		return err
	})
	return entries, err
}

func (q Queue) Latest(owner string) (Entry, error) {
	entries, err := q.Entries()
	for i := len(entries) - 1; i >= 0; i-- {
		if entries[i].Owner == owner {
			return entries[i], nil
		}
	}
	return Entry{}, err
}

// CheckResults indexes evidence by exact argv, including filters and base.
// A new worktree can reuse checks on the same clean committed effort.
func (q Queue) CheckResults(entries []Entry, r Request) map[string]contract.CheckReceipt {
	out := map[string]contract.CheckReceipt{}
	var pending []string
	positions := map[string]int{}
	for pos, e := range entries {
		if !e.Request.SameScope(r) {
			continue
		}
		moved := e.Root != r.Root
		if moved && !e.portable() {
			continue
		}
		key := contract.CommandKey(e.Argv)
		prev := out[key]
		// Attempts on older controllers restarted at 1 after a move.
		if i, ok := positions[key]; ok && entries[i].Root == e.Root && entries[i].Attempt > e.Attempt {
			continue
		}
		_, valid := q.HistoryEntry(e)
		if valid && q.duplicate(e) && (moved || prev.Passed || prev.Alternate || len(prev.Remaining) > 0) {
			continue
		}
		positions[key] = pos
		if valid && moved {
			info, err := os.Lstat(e.Result.Log)
			valid = err == nil && info.Mode().IsRegular()
		}
		if valid && (e.Plan != nil || e.Argv[0] == projectHelper) {
			out[key] = projectReceipt(e, prev, moved)
			if len(out[key].Remaining) > 0 {
				pending = append(pending, key)
			}
			continue
		}
		passed := valid && e.Result.Exit == 0 && e.Result.Error == "" && filepath.Base(e.Result.Log) == "output.log"
		if passed {
			if slices.Equal(e.Argv, []string{"make", "test-db"}) {
				passed = e.Result.CorpusDB
			}
			if e.Argv[0] == "scripts/ci/bin/test-shell" {
				passed = completeBats(e.Result.Log)
			}
			if len(e.Argv) > 1 && e.Argv[0] == "env" && e.Argv[1] == "GOFLAGS=-json" {
				counts, ok := readGoCounts(e.Result.Log)
				passed = ok && counts.Passed > 0 && counts.Failed+counts.Skipped == 0
			}
		}
		var services *contract.ServiceProgress
		if valid && e.Result.Exit > 0 && e.Result.Error == "" {
			services = e.Result.Services
		}
		out[key] = contract.CheckReceipt{Services: services, ID: e.ID, Attempt: e.Attempt, Passed: passed}
	}
	// Only later, strictly narrower receipts may finish an earlier check.
	for _, key := range slices.Backward(pending) {
		c := out[key]
		if len(c.Remaining) == 0 {
			continue
		}
		nextKey := contract.CommandKey(c.Remaining)
		if positions[nextKey] <= positions[key] {
			continue
		}
		next := out[nextKey]
		want := c.Remaining[3:]
		if next.Passed && sameTests(next.Completed, want) {
			c.Completed = append(c.Completed, want...)
			c.Remaining = nil
			c.Passed = len(c.Unmapped) == 0
			c.Alternate = !c.Passed
		} else if len(next.Remaining) > 0 && sameTests(append(slices.Clone(next.Completed), next.Remaining[3:]...), want) {
			c.Completed = append(c.Completed, next.Completed...)
			c.Remaining = next.Remaining
		}
		out[key] = c
	}
	return out
}

// HistoryEntry projects only the safe fields of a completed queue record.
func (q Queue) HistoryEntry(e Entry) (contract.LocalTestHistoryEntry, bool) {
	if e.Status != Done || e.Result == nil || e.Request.validate() != nil || e.ID != e.Request.id() {
		return contract.LocalTestHistoryEntry{}, false
	}
	log := e.Result.Log
	switch filepath.Base(log) {
	case "output.log", "rejected.log", "withdrawn.log":
		if log != q.path(e.ID, filepath.Base(log)) {
			return contract.LocalTestHistoryEntry{}, false
		}
	default:
		return contract.LocalTestHistoryEntry{}, false
	}
	signature := commandSignature(e.Argv)
	if len(signature) > 160 {
		signature = "multiple commands"
	}
	return contract.LocalTestHistoryEntry{
		ID: e.ID, Owner: e.Owner, Head: e.Head, Signature: signature,
		Log: log, Attempt: e.Attempt, Exit: e.Result.Exit,
	}, true
}

// Poll adopts existing supervisors before admitting pending requests. priority
// returns false for owners that are no longer eligible to start a test.
func (q Queue) Poll(limits Limits, priority func(Entry) (int, bool), executable string) error {
	return q.PollWithAdmission(limits, priority, executable, nil)
}

// PollWithAdmission checks each eligible request when there is a slot. A
// rejection completes the request and leaves the slot available.
func (q Queue) PollWithAdmission(limits Limits, priority func(Entry) (int, bool), executable string, admit func(Entry) Rejection) error {
	return q.locked(false, func() error {
		entries, err := q.entries()
		if err != nil {
			return err
		}
		// Upgrade waiting requests under the admission lock. A running
		// supervisor owns its original class and fixture until it exits.
		updated := false
		for i := range entries {
			e := &entries[i]
			if e.Status != Queued || e.ClassifierVersion >= classifierVersion {
				continue
			}
			file := q.path(e.ID, "request.json")
			var saved Entry
			if err := readJSON(file, &saved); err != nil {
				return err
			}
			if saved.ID != e.ID || saved.Request.id() != e.ID || e.Request.id() != e.ID {
				return errors.New("pending request identity mismatch")
			}
			info, err := os.Stat(file)
			if err != nil {
				return err
			}
			if i, _ := testHelperIndex(e.Argv); i >= 0 && e.Plan == nil && caseLawRepo(e.Dir, "caselaw-project") {
				if err := q.reject(*e, Rejection{"missing_preview", "Queued before Project selection was available. Resubmit with the next attempt to preview this checkout."}); err != nil {
					return err
				}
				e.Status = Done
				continue
			}
			e.classify()
			if err := writeJSON(file, *e); err != nil {
				return err
			}
			if err := os.Chtimes(file, info.ModTime(), info.ModTime()); err != nil {
				return err
			}
			updated = true
		}
		if updated {
			if err := writeJSON(filepath.Join(q.Dir, "queue.json"), entries); err != nil {
				return err
			}
		}
		free := map[Class]int{Heavy: limits.Heavy, Light: limits.Light}
		type candidate struct {
			Entry
			priority int
		}
		var candidates []candidate
		var active []Entry
		now := time.Now()
		for _, entry := range entries {
			switch entry.Status {
			case Running:
				free[entry.Class]--
				active = append(active, entry)
			case Queued:
				if p, ok := priority(entry); ok {
					// The request mtime dates from submission, even
					// across restarts. Age one level per full hour, up to
					// P0, so FIFO eventually wins against fresh arrivals.
					if info, err := os.Stat(q.path(entry.ID, "request.json")); err == nil && p > 0 {
						hours := max(0, int(now.Sub(info.ModTime())/time.Hour))
						p = max(0, p-hours)
					}
					candidates = append(candidates, candidate{entry, p})
				}
			}
		}
		slices.SortStableFunc(candidates, func(a, b candidate) int { return cmp.Compare(a.priority, b.priority) })
		for _, c := range candidates {
			if free[c.Class] < 1 {
				continue
			}
			c.fixture = fixtureClaim(c.Entry)
			if slices.ContainsFunc(active, c.Entry.conflicts) || c.waitingForCorpus() {
				continue
			}
			if admit != nil {
				if rejection := admit(c.Entry); rejection.Cause != "" {
					if err := q.reject(c.Entry, rejection); err != nil {
						return err
					}
					continue
				}
			}
			if err := q.start(c.Entry, executable); err != nil {
				return err
			}
			free[c.Class]--
			active = append(active, c.Entry)
			slog.Info("test_queue.started", "bead", c.Owner, "request", c.ID, "class", c.Class, "head", c.Head)
		}
		return nil
	})
}

func (q Queue) reject(e Entry, rejection Rejection) error {
	reason := "No test ran. " + rejection.Message
	log := q.path(e.ID, "rejected.log")
	if err := os.WriteFile(log, []byte(reason+"\n"), 0600); err != nil {
		return err
	}
	if err := writeJSON(q.path(e.ID, "result.json"), Result{Exit: -1, Log: log, Error: reason}); err != nil {
		return err
	}
	slog.Info("test_queue.rejected", "bead", e.Owner, "request", e.ID, "class", e.Class, "head", e.Head, "cause", rejection.Cause, "error", reason)
	return nil
}

func (q Queue) entries() ([]Entry, error) {
	var entries []Entry
	if err := readJSON(filepath.Join(q.Dir, "queue.json"), &entries); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	for i := range entries {
		if err := q.readStatus(&entries[i]); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func (q Queue) locked(create bool, fn func() error) error {
	if q.Dir == "" {
		if create {
			return errors.New("test queue has no workspace directory")
		}
		return nil
	}
	if create {
		if err := os.MkdirAll(q.Dir, 0700); err != nil {
			return err
		}
	}
	f, err := acquire(filepath.Join(q.Dir, "queue.lock"), syscall.LOCK_EX, create)
	if !create && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	return fn()
}

func acquire(path string, flags int, create bool) (*os.File, error) {
	mode := os.O_RDWR
	if create {
		mode |= os.O_CREATE
	}
	f, err := os.OpenFile(path, mode, 0600)
	if err != nil {
		return nil, err
	}
	for {
		if err = syscall.Flock(int(f.Fd()), flags); !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func readJSON(path string, dst any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, dst)
}

func writeJSON(path string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".write-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Withdraw releases only a queued request to its own stage. Poll takes the
// same lock before starting a supervisor. Keep the checkout and a negative
// receipt so the next session cannot mistake withdrawal for a passed check.
func (q Queue) Withdraw(owner, id string) error {
	missing := errors.New("no matching queued test for this owner")
	found := false
	err := q.locked(false, func() error {
		entries, err := q.entries()
		if err != nil {
			return err
		}
		for _, e := range entries {
			if e.Owner != owner || e.ID != id || e.Request.id() != id {
				continue
			}
			if e.Status != Queued {
				return fmt.Errorf("cannot withdraw a %s test", e.Status)
			}
			const reason = "Withdrawn before launch. No test ran. Read the owner's latest verification instructions before proceeding."
			log := q.path(id, "withdrawn.log")
			if err := os.WriteFile(log, []byte(reason+"\n"), 0600); err != nil {
				return err
			}
			if err := writeJSON(q.path(id, "result.json"), Result{Exit: -1, Log: log, Error: reason}); err != nil {
				return err
			}
			found = true
			slog.Info("test_queue.withdrawn", "bead", owner, "request", id, "head", e.Head)
			return nil
		}
		return missing
	})
	if err == nil && !found {
		return missing
	}
	return err
}
