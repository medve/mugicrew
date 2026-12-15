package jira

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTrackedCommentPages(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "acli"), []byte(`#!/bin/sh
case "$*" in
 *"workitem search"*"key in (EX-1)"*) echo '[{"key":"EX-1","fields":{"status":{"name":"On Hold"},"priority":{"name":"High"},"issuetype":{"name":"Bug"}}}]';;
 *"workitem view"*"comment,description,assignee,parent"*) echo '{"key":"EX-1","fields":{"parent":{"key":"EX-2"},"description":"private criteria","assignee":{"accountId":"someone"},"status":{"name":"On Hold"},"issuelinks":[],"comment":{"total":2,"comments":[]}}}';;
 *"comment list"*"--paginate"*) echo '{"total":2,"comments":[{"id":"1","updated":"a"}]}'
 if [ -z "$TRUNCATE" ];then echo '{"total":2,"startAt":1,"comments":[{"id":"2","updated":"b","body":{"content":[{"type":"mention","attrs":{"id":"my-id"}}]}}]}';fi;;
 *) exit 4;;
esac`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, v := range []string{"", "yes"} {
		t.Setenv("TRUNCATE", v)
		ts, err := ReadTracked(context.Background(), "EX", []string{"EX-1"}, nil, time.Time{}, digest("my-id"))
		if err != nil || len(ts) != 1 || ts[0].Parent != "EX-2" || ts[0].Revision.Gap != (v != "") {
			t.Fatal(ts, err)
		}
		if v == "" && !ts[0].Revision.Comments["2"].Mention {
			t.Fatal(ts)
		}
		raw, _ := json.Marshal(ts)
		for _, secret := range []string{"my-id", "someone", "private criteria"} {
			if strings.Contains(string(raw), secret) {
				t.Fatal("payload persisted")
			}
		}
	}
}

func TestIncompleteTrackedReadIsDiscarded(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "acli"), []byte(`#!/bin/sh
case "$*" in
 *"workitem search"*) echo '[{"key":"EX-1","fields":{"status":{"name":"On Hold"},"priority":{"name":"High"},"issuetype":{"name":"Bug"}}}]';;
 *"workitem view"*) [ -z "$BROKEN" ] || exit 1
 echo '{"key":"EX-1","fields":{"status":{"name":"On Hold"},"issuelinks":[],"comment":{"total":0,"comments":[]}}}';;
esac`), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	for _, keys := range [][]string{{"EX-1", "EX-2"}, {"EX-1"}} {
		if len(keys) == 1 {
			t.Setenv("BROKEN", "1")
		}
		rows, err := ReadTracked(context.Background(), "EX", keys, nil, time.Time{}, "")
		if err == nil || rows != nil {
			t.Fatal(rows, err)
		}
	}
}
