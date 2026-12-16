package jira

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Only fingerprints and Jira references cross the observation boundary.
type Revision struct {
	Description, Assignment, Links string
	Comments                       map[string]CommentRevision
	Gap                            bool
}
type CommentRevision struct {
	Updated string
	Mention bool
}
type comment struct {
	ID, Updated string
	Author      struct{ AccountID string }
	Body        json.RawMessage
}
type commentPage struct {
	Total    *int
	StartAt  int
	Comments []comment
}

func digest(v any) string {
	b, _ := json.Marshal(v)
	return fmt.Sprintf("%x", sha256.Sum256(b))[:24]
}

// Only the account fingerprint and the boolean match reach the board.
type viewer struct {
	account string
	address *regexp.Regexp
}

func mentions(body json.RawMessage, self viewer) bool {
	if self.account == "" {
		return false
	}
	var node struct {
		Type    string
		Text    string
		Attrs   struct{ ID string }
		Content []json.RawMessage
	}
	if json.Unmarshal(body, &node) != nil {
		return false
	}
	if node.Type == "mention" && digest(node.Attrs.ID) == self.account {
		return true
	}
	if node.Type == "text" && self.address != nil && self.address.MatchString(node.Text) {
		return true
	}
	for _, n := range node.Content {
		if mentions(n, self) {
			return true
		}
	}
	return false
}

// ReadInbox discovers direct requests outside assigned sprint tickets and
// existing follow-ups. Jira search is an issue-level candidate filter only.
// Keep the regular detail cache, pagination and revision checks.
func ReadInbox(ctx context.Context, project string, skip []string, prior []SprintTicket, last time.Time) ([]SprintTicket, error) {
	if !ProjectKey.MatchString(project) {
		return nil, fmt.Errorf("invalid project")
	}
	var me []struct {
		Fields struct {
			Assignee struct{ AccountID, DisplayName string }
		}
	}
	search := []string{"jira", "workitem", "search", "--json", "--jql"}
	if err := readJSON(ctx, &me, "acli", append(search, "project = "+project+" AND assignee = currentUser()", "--fields", "key,assignee", "--limit", "1")...); err != nil || len(me) != 1 || me[0].Fields.Assignee.AccountID == "" {
		return nil, fmt.Errorf("Jira mention identity unavailable")
	}
	user := me[0].Fields.Assignee
	self := viewer{account: digest(user.AccountID)}
	minutes := 24 * 60
	if !last.IsZero() {
		minutes = max(minutes, int(time.Since(last).Minutes())+3)
	}
	query := fmt.Sprintf("project = %s AND updated >= -%dm AND (assignee = currentUser() OR assignee WAS currentUser() AFTER -%dm OR comment ~ currentUser()", project, minutes, minutes)
	if name := strings.TrimSpace(user.DisplayName); name != "" {
		query += fmt.Sprintf(" OR comment ~ %q", `"`+name+`"`)
		self.address = regexp.MustCompile(`(?i)(^|[^\pL\pN_])@` + regexp.QuoteMeta(name) + `($|[^\pL\pN_])`)
	}
	var hits []struct{ Key string }
	if err := readJSON(ctx, &hits, "acli", append(search, query+")", "--fields", "key,status", "--paginate")...); err != nil || hits == nil {
		return nil, fmt.Errorf("Jira inbox search incomplete")
	}
	var keys []string
	for _, hit := range hits {
		if Key(hit.Key) != hit.Key || !strings.HasPrefix(hit.Key, project+"-") {
			return nil, fmt.Errorf("invalid Jira inbox key")
		}
		if !slices.Contains(skip, hit.Key) {
			keys = append(keys, hit.Key)
		}
	}
	rows, err := readTracked(ctx, project, keys, prior, last, self)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		rows[i].MentionOnly = rows[i].Revision.Assignment != self.account
	}
	return rows, nil
}

func allComments(ctx context.Context, key string, page commentPage) (comments []comment, ok bool) {
	if page.Total == nil || page.StartAt != 0 || page.Comments == nil {
		return nil, false
	}
	if len(page.Comments) == *page.Total {
		return page.Comments, true
	}
	raw, err := exec.CommandContext(ctx, "acli", "jira", "workitem", "comment", "list", "--key", key, "--json", "--paginate").Output()
	if err != nil {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	for dec.More() {
		var p commentPage
		if dec.Decode(&p) != nil || p.Total == nil || *p.Total != *page.Total || (len(p.Comments) > 0 && p.StartAt != len(comments)) {
			return nil, false
		}
		comments = append(comments, p.Comments...)
	}
	return comments, len(comments) == *page.Total
}

func (t *SprintTicket) revision(ctx context.Context, item sprintItem, self viewer) {
	f := item.Fields
	var links []string
	for _, v := range f.IssueLinks {
		links = append(links, v.Type.Name+"/"+v.InwardIssue.Key+"/"+v.OutwardIssue.Key)
	}
	slices.Sort(links)
	r := Revision{Description: digest(f.Description), Assignment: digest(f.Assignee.AccountID), Links: digest(links), Comments: map[string]CommentRevision{}}
	if self.account == "" && f.Assignee.AccountID != "" {
		self.account = r.Assignment
	}
	comments, ok := allComments(ctx, t.Key, f.Comment)
	r.Gap = !ok || f.Comment.Comments == nil
	for _, c := range comments {
		if _, exists := r.Comments[c.ID]; exists || c.ID == "" || strings.Trim(c.ID, "0123456789") != "" || c.Updated == "" {
			r.Gap = true
			break
		}
		r.Comments[c.ID] = CommentRevision{c.Updated, mentions(c.Body, self)}
	}
	t.Revision = r
}

// ReadTracked keeps follow-ups and former assignments out of dispatch and QA.
func ReadTracked(ctx context.Context, project string, keys []string, prior []SprintTicket, last time.Time, self string) ([]SprintTicket, error) {
	return readTracked(ctx, project, keys, prior, last, viewer{account: self})
}

func readTracked(ctx context.Context, project string, keys []string, prior []SprintTicket, last time.Time, self viewer) ([]SprintTicket, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	for _, key := range keys {
		if Key(key) != key || !strings.HasPrefix(key, project+"-") {
			return nil, fmt.Errorf("invalid tracked key")
		}
	}
	if self.account == "" {
		self.account = "unknown"
	}
	rows, err := readIssues(ctx, project, prior, last, nil, keys, self)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(keys) {
		return nil, fmt.Errorf("tracked Jira read incomplete")
	}
	for i, row := range rows {
		rows[i].MentionOnly = false
		if !slices.Contains(keys, row.Key) {
			return nil, fmt.Errorf("unexpected tracked Jira key")
		}
	}
	return rows, nil
}
