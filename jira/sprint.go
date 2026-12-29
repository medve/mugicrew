package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
)

// SprintTicket deliberately keeps no Jira text, account identifiers or tokens.
type SprintTicket struct {
	MentionOnly           bool `json:",omitempty"`
	Key, Priority, Status string
	Revision              Revision
	Parent                string
	Updated               string
	Bug                   bool
	BlocksOn              []string
	MRs                   []string
	MRWait                bool
	Return                string
	QAAction              string
	Baseline              []string `json:"CompleteBaseline"` // Older boards could persist partial pages as Baseline.
	Feedback              []string
	Progress              int
	BlockedCount, Depth   int
	Inherited             string
	Cycle                 bool
	Boost                 int // Dispatch ceiling. Zero leaves the native priority alone.
	Idle                  string
	Owner                 string `json:",omitempty"`
	// Include done links for cache invalidation when a blocker reopens.
	Linked []string
	Blocks []string
}
type sprintItem struct {
	Key    string
	Fields struct {
		Status, Priority, IssueType struct{ Name string }
		Updated                     string
		IssueLinks                  []struct {
			Type         struct{ Name string }
			OutwardIssue struct{ Key string }
			InwardIssue  struct {
				Key    string
				Fields struct {
					Status struct{ StatusCategory struct{ Key string } }
				}
			}
		}
		Parent      struct{ Key string }
		Comment     commentPage
		Description json.RawMessage
		Assignee    struct{ AccountID string }
	}
}

var ProjectKey = regexp.MustCompile(`^[A-Z][A-Z0-9_]{1,25}$`)
var ticketKey = regexp.MustCompile(`\b[A-Z][A-Z0-9_]+-[0-9]+\b`)

func Key(title string) string { return ticketKey.FindString(title) }

func readJSON(ctx context.Context, dest any, cmd string, args ...string) error {
	out, err := exec.CommandContext(ctx, cmd, args...).Output()
	if err != nil {
		return fmt.Errorf("%s read failed", cmd)
	}
	return json.Unmarshal(out, dest)
}

// Only assigned issues may enter the board or QA workflow.
func ReadSprint(ctx context.Context, project string, prior []SprintTicket, last time.Time) ([]SprintTicket, error) {
	return readIssues(ctx, project, prior, last, nil, nil, viewer{})
}

// Peers are graph inputs only. Unlinked issues cannot affect a Blocks chain.
func ReadPeers(ctx context.Context, project string, prior []SprintTicket, last time.Time, owned []SprintTicket) ([]SprintTicket, error) {
	if len(owned) == 0 {
		return nil, nil
	}
	return readIssues(ctx, project, prior, last, owned, nil, viewer{})
}

func readIssues(ctx context.Context, project string, prior []SprintTicket, last time.Time, owned []SprintTicket, tracked []string, self viewer) ([]SprintTicket, error) {
	peers := owned != nil
	if !ProjectKey.MatchString(project) {
		return nil, fmt.Errorf("invalid sprint project")
	}
	scope := "project = " + project + " AND sprint in openSprints() AND statusCategory != Done"
	if tracked != nil {
		scope = "project = " + project + " AND key in (" + strings.Join(tracked, ",") + ")"
	} else if peers {
		scope += ` AND (assignee != currentUser() OR assignee IS EMPTY) AND issueLinkType in ("blocks", "is blocked by")`
	} else {
		scope += " AND assignee = currentUser()"
	}
	search := func(jql string) ([]sprintItem, error) {
		var items []sprintItem
		err := readJSON(ctx, &items, "acli", "jira", "workitem", "search", "--jql", jql, "--fields", "key,priority,issuetype,status", "--paginate", "--json")
		if items == nil && err == nil {
			err = fmt.Errorf("invalid sprint response")
		}
		return items, err
	}
	items, err := search(scope)
	if err != nil {
		return nil, err
	}
	returned := map[string]bool{}
	if !peers && tracked == nil {
		returns, err := search(scope + ` AND status CHANGED FROM "In Testing" TO "In Progress" AFTER -14d`)
		if err != nil {
			return nil, err
		}
		for _, r := range returns {
			returned[r.Key] = true
		}
	}
	out := make([]SprintTicket, len(items))
	seen := map[string]bool{}
	for i, r := range items {
		f := r.Fields
		if seen[r.Key] || Key(r.Key) != r.Key || !strings.HasPrefix(r.Key, project+"-") || f.Status.Name == "" || f.Priority.Name == "" || f.IssueType.Name == "" {
			return nil, fmt.Errorf("incomplete Jira row")
		}
		seen[r.Key] = true
		out[i] = SprintTicket{Key: r.Key, Priority: f.Priority.Name, Status: f.Status.Name, Bug: strings.EqualFold(f.IssueType.Name, "bug")}
	}
	cache := map[string]SprintTicket{}
	if age := time.Since(last); !last.IsZero() && age >= 0 && len(prior) > 0 {
		var keys []string
		for _, t := range prior {
			if !seen[t.Key] {
				continue
			}
			if t.Status == "In Testing" && (t.Baseline == nil || t.Feedback == nil) || t.Return != "" && t.Feedback == nil {
				continue // missing or pre-upgrade feedback needs a fresh read
			}
			if t.Linked == nil || !peers && (t.Revision.Description == "" || t.Revision.Gap) || !peers && t.Status == "In Progress" && t.Updated == "" {
				continue
			} // old board
			keys = append(keys, t.Key)
			keys = append(keys, t.Linked...)
			cache[t.Key] = t
		}
		if len(keys) > 0 {
			slices.Sort(keys)
			keys = slices.Compact(keys)
			for _, key := range keys {
				if key == "" || Key(key) != key {
					return nil, fmt.Errorf("invalid cached issue key")
				}
			}
			// Cover the four-minute poll and rounding. A missing key is
			// never evidence that an issue or its blockers stayed unchanged.
			minutes := int(age.Minutes()) + 5
			unchanged, err := search(fmt.Sprintf("key in (%s) AND updated < -%dm", strings.Join(keys, ","), minutes))
			if err != nil {
				if age < time.Hour || ctx.Err() != nil {
					return nil, err
				}
				unchanged = nil // Preserve the full refresh after a long gap.
			}
			confirmed := map[string]bool{}
			for _, row := range unchanged {
				confirmed[row.Key] = true
			}
			for k, t := range cache {
				if !confirmed[k] || slices.ContainsFunc(t.Linked, func(key string) bool { return !confirmed[key] }) {
					delete(cache, k)
				}
			}
		}
	}
	// acli search cannot project issuelinks. Bound concurrent detail reads
	// and fail the whole snapshot if any requested item is incomplete.
	load := func(batch []SprintTicket) error {
		var wg sync.WaitGroup
		slots := make(chan struct{}, 4)
		errs := make([]error, len(batch))
		for i, t := range batch {
			if old, ok := cache[t.Key]; ok && old.Status == t.Status && returned[t.Key] == (old.Return != "") {
				batch[i].BlocksOn, batch[i].Linked, batch[i].Blocks = old.BlocksOn, old.Linked, old.Blocks
				batch[i].Updated = old.Updated
				batch[i].Revision = old.Revision
				batch[i].Parent = old.Parent
				batch[i].Return, batch[i].Feedback = old.Return, old.Feedback
				continue
			}
			slots <- struct{}{}
			wg.Go(func() {
				defer func() { <-slots }()
				errs[i] = batch[i].detail(ctx, peers, returned[t.Key], self)
			})
		}
		wg.Wait()
		for _, err := range errs {
			if err != nil {
				return err
			}
		}
		return nil
	}
	if !peers {
		return out, load(out)
	}
	// Fetch only reachable peer details, once even in a diamond or cycle.
	remaining := map[string]SprintTicket{}
	for _, t := range out {
		remaining[t.Key] = t
	}
	for _, t := range owned {
		if _, ok := remaining[t.Key]; ok {
			return nil, fmt.Errorf("Jira assignment moved")
		}
	}
	var reachable []SprintTicket
	for frontier := owned; len(frontier) > 0; {
		var next []SprintTicket
		for _, t := range frontier {
			for _, key := range t.Blocks {
				if peer, ok := remaining[key]; ok {
					next = append(next, peer)
					delete(remaining, key)
				}
			}
		}
		if err := load(next); err != nil {
			return nil, err
		}
		reachable = append(reachable, next...)
		frontier = next
	}
	if err := checkLinks(slices.Concat(owned, reachable)); err != nil {
		return nil, err
	}
	return reachable, nil
}

// Search and view are separate reads. Never infer a promotion from a
// one-sided link when both endpoints were in this snapshot.
func checkLinks(all []SprintTicket) error {
	byKey := make(map[string]SprintTicket, len(all))
	for _, t := range all {
		byKey[t.Key] = t
	}
	for _, t := range all {
		for _, key := range t.Blocks {
			if child, ok := byKey[key]; ok && !slices.Contains(child.BlocksOn, t.Key) {
				return fmt.Errorf("inconsistent Jira Blocks link %s to %s", t.Key, key)
			}
		}
		for _, key := range t.BlocksOn {
			if parent, ok := byKey[key]; ok && !slices.Contains(parent.Blocks, t.Key) {
				return fmt.Errorf("inconsistent Jira Blocks link %s to %s", key, t.Key)
			}
		}
	}
	return nil
}

func (t *SprintTicket) detail(ctx context.Context, peers, returned bool, self viewer) error {
	fields := "status,issuelinks,updated"
	feedback := !peers && (t.Status == "In Testing" || returned && t.Status == "In Progress")
	if !peers {
		fields += ",comment,description,assignee,parent"
	}
	var detail sprintItem
	if err := readJSON(ctx, &detail, "acli", "jira", "workitem", "view", t.Key, "--fields", fields, "--json"); err != nil {
		return fmt.Errorf("%s: %w", t.Key, err)
	}
	if detail.Key != t.Key || detail.Fields.Status.Name != t.Status || detail.Fields.IssueLinks == nil {
		return fmt.Errorf("Jira snapshot moved or missing links")
	}
	t.Updated = detail.Fields.Updated
	if !peers {
		t.Parent = detail.Fields.Parent.Key
		t.revision(ctx, detail, self)
	}
	t.Linked = []string{}
	for _, link := range detail.Fields.IssueLinks {
		if link.Type.Name != "Blocks" {
			continue
		}
		if key := link.OutwardIssue.Key; key != "" {
			if Key(key) != key || link.InwardIssue.Key != "" {
				return fmt.Errorf("invalid Jira dependent")
			}
			t.Blocks = append(t.Blocks, key)
			continue
		}
		in := link.InwardIssue
		if in.Key == "" {
			return fmt.Errorf("missing Jira link endpoint")
		}
		if Key(in.Key) != in.Key || in.Fields.Status.StatusCategory.Key == "" {
			return fmt.Errorf("incomplete Jira blocker")
		}
		t.Linked = append(t.Linked, in.Key)
		if !strings.EqualFold(in.Fields.Status.StatusCategory.Key, "done") {
			t.BlocksOn = append(t.BlocksOn, in.Key)
		}
	}
	if feedback {
		if t.Status == "In Progress" {
			t.Return = "history"
		}
		// nil means unknown. Only an explicit, complete empty page proves
		// there was no feedback. Never compare a truncated Jira page.
		page := detail.Fields.Comment
		if page.Total == nil || page.StartAt != 0 || len(page.Comments) != *page.Total || page.Comments == nil {
			return nil
		}
		feedback := make([]string, 0, *page.Total)
		seen := map[string]bool{}
		for _, c := range page.Comments {
			if c.ID == "" || c.Author.AccountID == "" || c.Updated == "" || seen[c.ID] {
				return nil
			}
			seen[c.ID] = true
			feedback = append(feedback, c.ID+"@"+c.Updated)
		}
		t.Feedback = feedback
	}
	return nil
}

// Read authored open MRs independently. Partial reads never assert a clean pipeline.
func ReadMRs(ctx context.Context, items []SprintTicket) error {
	var mrs []struct {
		Title        string
		SourceBranch string `json:"source_branch"`
		WebURL       string `json:"web_url"`
		Detailed     string `json:"detailed_merge_status"`
		SHA          string
	}
	if err := readJSON(ctx, &mrs, "glab", "api", "merge_requests?scope=created_by_me&state=opened&per_page=100"); err != nil {
		return err
	}
	if len(mrs) >= 100 || mrs == nil {
		return fmt.Errorf("incomplete merge request read")
	}
	for _, m := range mrs {
		keys := ticketKey.FindAllString(m.SourceBranch+" "+m.Title, -1)
		owner := mrOwner(m.SourceBranch, m.Title)
		for i, t := range items {
			if slices.Contains(keys, t.Key) {
				items[i].MRs = append(t.MRs, fmt.Sprintf("%s %.12s %s", m.WebURL, m.SHA, m.Detailed))
				if owner == t.Key && (m.Detailed == "not_approved" || m.Detailed == "ci_still_running" || m.Detailed == "preparing") {
					items[i].MRWait = true
				}
			}
		}
	}
	return nil
}

func mrOwner(branch, title string) string {
	keys := ticketKey.FindAllString(branch, -1)
	if len(keys) == 0 {
		keys = ticketKey.FindAllString(title, -1)
	}
	if keys = slices.Compact(keys); len(keys) == 1 {
		return keys[0]
	}
	return ""
}
