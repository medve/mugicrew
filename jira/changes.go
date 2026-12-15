package jira

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os/exec"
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

func mentions(body json.RawMessage, account string) bool {
	if account == "" {
		return false
	}
	var node struct {
		Type    string
		Attrs   struct{ ID string }
		Content []json.RawMessage
	}
	if json.Unmarshal(body, &node) != nil {
		return false
	}
	if node.Type == "mention" && digest(node.Attrs.ID) == account {
		return true
	}
	for _, n := range node.Content {
		if mentions(n, account) {
			return true
		}
	}
	return false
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

func (t *SprintTicket) revision(ctx context.Context, item sprintItem, self string) {
	f := item.Fields
	var links []string
	for _, v := range f.IssueLinks {
		links = append(links, v.Type.Name+"/"+v.InwardIssue.Key+"/"+v.OutwardIssue.Key)
	}
	slices.Sort(links)
	r := Revision{Description: digest(f.Description), Assignment: digest(f.Assignee.AccountID), Links: digest(links), Comments: map[string]CommentRevision{}}
	if self == "" && f.Assignee.AccountID != "" {
		self = r.Assignment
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
	if len(keys) == 0 {
		return nil, nil
	}
	for _, key := range keys {
		if Key(key) != key || !strings.HasPrefix(key, project+"-") {
			return nil, fmt.Errorf("invalid tracked key")
		}
	}
	if self == "" {
		self = "unknown"
	}
	rows, err := readIssues(ctx, project, prior, last, nil, keys, self)
	if err != nil {
		return nil, err
	}
	if len(rows) != len(keys) {
		return nil, fmt.Errorf("tracked Jira read incomplete")
	}
	for _, row := range rows {
		if !slices.Contains(keys, row.Key) {
			return nil, fmt.Errorf("unexpected tracked Jira key")
		}
	}
	return rows, nil
}
