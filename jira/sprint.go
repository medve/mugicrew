package jira

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// SprintTicket deliberately keeps no Jira text, account identifiers or tokens.
type SprintTicket struct {
	Key, Priority, Status string
	Bug                   bool
	BlocksOn              []string
	MRs                   []string
	Return                string
	QAAction              string
	Baseline              []string
	Feedback              []string
	Progress              int
}
type sprintItem struct {
	Key    string
	Fields struct {
		Status, Priority, IssueType struct{ Name string }
		IssueLinks                  []struct {
			Type        struct{ Name string }
			InwardIssue struct {
				Key    string
				Fields struct {
					Status struct{ StatusCategory struct{ Key string } }
				}
			}
		}
		Comment struct {
			Total    int
			Comments []struct {
				ID, Updated string
				Author      struct{ AccountID string }
			}
		}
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

// Poll only assigned unfinished work. Refresh links on changes. A failed
// page or item invalidates the ranking rather than silently dropping work.
func ReadSprint(ctx context.Context, project string, prior []SprintTicket, last time.Time) ([]SprintTicket, error) {
	if !ProjectKey.MatchString(project) {
		return nil, fmt.Errorf("invalid sprint project")
	}
	scope := "project = " + project + " AND sprint in openSprints() AND assignee = currentUser() AND statusCategory != Done"
	search := func(extra string) ([]sprintItem, error) {
		var items []sprintItem
		err := readJSON(ctx, &items, "acli", "jira", "workitem", "search", "--jql", scope+extra, "--fields", "key,priority,issuetype,status", "--paginate", "--json")
		if items == nil && err == nil {
			err = fmt.Errorf("invalid sprint response")
		}
		return items, err
	}
	items, err := search("")
	if err != nil {
		return nil, err
	}
	returns, err := search(` AND status CHANGED FROM "In Testing" TO "In Progress" AFTER -14d`)
	if err != nil {
		return nil, err
	}
	returned := map[string]bool{}
	for _, r := range returns {
		returned[r.Key] = true
	}
	cache := map[string]SprintTicket{}
	if !last.IsZero() && time.Since(last) < time.Hour && time.Since(last) >= 0 {
		for _, t := range prior {
			cache[t.Key] = t
		}
		changed, err := search(fmt.Sprintf(" AND updated >= -%dm", int(time.Since(last).Minutes())+3))
		if err != nil {
			return nil, err
		}
		for _, c := range changed {
			delete(cache, c.Key)
		}
	}
	var out []SprintTicket
	for _, r := range items {
		f := r.Fields
		if Key(r.Key) != r.Key || !strings.HasPrefix(r.Key, project+"-") || f.Status.Name == "" || f.Priority.Name == "" || f.IssueType.Name == "" {
			return nil, fmt.Errorf("incomplete Jira row")
		}
		t := SprintTicket{Key: r.Key, Priority: f.Priority.Name, Status: f.Status.Name, Bug: strings.EqualFold(f.IssueType.Name, "bug")}
		old, ok := cache[r.Key]
		if ok && old.Status == t.Status && returned[t.Key] == (old.Return != "") {
			t.BlocksOn, t.Return, t.Feedback = old.BlocksOn, old.Return, old.Feedback
		} else {
			var detail sprintItem
			if err := readJSON(ctx, &detail, "acli", "jira", "workitem", "view", r.Key, "--fields", "status,issuelinks,comment", "--json"); err != nil {
				return nil, err
			}
			if detail.Key != r.Key || detail.Fields.Status.Name != t.Status {
				return nil, fmt.Errorf("Jira snapshot moved")
			}
			for _, link := range detail.Fields.IssueLinks {
				in := link.InwardIssue
				if link.Type.Name == "Blocks" && in.Key != "" && !strings.EqualFold(in.Fields.Status.StatusCategory.Key, "done") {
					t.BlocksOn = append(t.BlocksOn, in.Key)
				}
			}
			if t.Status == "In Testing" || (returned[t.Key] && t.Status == "In Progress") {
				if t.Status == "In Progress" {
					t.Return = "history"
				}
				for _, c := range detail.Fields.Comment.Comments {
					if c.ID != "" && c.Author.AccountID != "" {
						t.Feedback = append(t.Feedback, c.ID+"@"+c.Updated)
					}
				}
			}
		}
		out = append(out, t)
	}
	return out, nil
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
		for i, t := range items {
			if slices.Contains(keys, t.Key) {
				items[i].MRs = append(t.MRs, fmt.Sprintf("%s %.12s %s", m.WebURL, m.SHA, m.Detailed))
			}
		}
	}
	return nil
}
