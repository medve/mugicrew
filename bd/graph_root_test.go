package bd

import (
	"errors"
	"jayulabs.org/mugicrew/git"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

const testGraphRoot = "0123456789abcdefghijklmnopqrstuv"

func marker(t *testing.T, data string) {
	t.Helper()
	common := t.TempDir()
	old := git.CommonDir
	t.Cleanup(func() { git.CommonDir = old })
	git.CommonDir = func() (string, error) { return common, nil }
	if data == "" {
		return
	}
	dir := filepath.Join(common, "mugicrew")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "events.jsonl.stalls-enabled"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRootWithoutUsableHint(t *testing.T) {
	old := runOnce
	t.Cleanup(func() { runOnce = old })
	runOnce = func(_ string, args ...string) (string, error) {
		if !slices.Equal(args, []string{"sql", "--csv", graphRootSQL}) {
			t.Fatalf("unexpected query: %v", args)
		}
		return "commit_hash\n" + testGraphRoot + "\n", nil
	}
	for _, hint := range []string{"", "x", testGraphRoot + "\n", testGraphRoot[:31] + "'"} {
		marker(t, hint)
		if got, err := readGraphRoot(); err != nil || got != testGraphRoot {
			t.Fatalf("%q: %s %v", hint, got, err)
		}
	}
}

func TestReadGraphRoot(t *testing.T) {
	marker(t, testGraphRoot)
	const valid = "commit_hash\n" + testGraphRoot + "\n"
	const empty = "commit_hash\n"
	const multiple = valid + "vvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv\n"
	const malformed = "commit_hash\n" + testGraphRoot + ",extra\n"
	const missingColumn = `Error: query error: Error 1105 (HY000): column "commit_order" could not be found in any table in scope`
	for _, tc := range []struct {
		name        string
		linear      string
		linearErr   error
		fallback    string
		fallbackErr error
		want        string
	}{
		{name: "linear root", linear: valid, want: testGraphRoot},
		{name: "nonlinear or multiple branches use all branches", linear: empty, fallback: valid, want: testGraphRoot},
		{name: "unsupported column", linearErr: exitErr(missingColumn), fallback: valid, want: testGraphRoot},
		{name: "unsupported scalar function", linearErr: exitErr("Error: query error: Error 1105 (HY000): function: 'dolt_hashof' not found"), fallback: valid, want: testGraphRoot},
		{name: "unsupported table function", linearErr: exitErr("Error: query error: Error 1105 (HY000): table function: 'dolt_branch_status' not found"), fallback: valid, want: testGraphRoot},
		{name: "unexpected candidate", linear: "commit_hash\nvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvvv\n"},
		{name: "ambiguous linear output", linear: multiple},
		{name: "bad CSV header", linear: "other\n" + testGraphRoot + "\n"},
		{name: "empty output is malformed"},
		{name: "null root", linear: "commit_hash\n<nil>\n"},
		{name: "extra CSV fields", linear: malformed},
		{name: "extra empty row", linear: valid + "\n"},
		{name: "trailing spaces", linear: "commit_hash\n" + testGraphRoot + " \n"},
		{name: "invalid base32", linear: "commit_hash\nw" + testGraphRoot[1:] + "\n"},
		{name: "unknown query failure", linearErr: exitErr("Error: query error: history unavailable")},
		{name: "error lookalike outside process stderr", linearErr: errors.New(missingColumn)},
		{name: "unrelated unknown column", linearErr: exitErr(`Error: query error: Error 1105 (HY000): column "issues" could not be found in any table in scope`)},
		{name: "missing root", linear: empty, fallback: empty},
		{name: "multiple roots", linear: empty, fallback: multiple},
		{name: "malformed authoritative result", linear: empty, fallback: malformed},
		{name: "unreadable authoritative history", linear: empty, fallbackErr: exitErr("Error: reading rows: missing commit")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			original := runOnce
			t.Cleanup(func() { runOnce = original })
			var queries []string
			runOnce = func(_ string, args ...string) (string, error) {
				if len(args) != 3 || !slices.Equal(args[:2], []string{"sql", "--csv"}) {
					t.Fatalf("unexpected args: %q", args)
				}
				queries = append(queries, args[2])
				if args[2] == linearGraphRootSQL(testGraphRoot) {
					return tc.linear, tc.linearErr
				}
				return tc.fallback, tc.fallbackErr
			}
			root, err := readGraphRoot()
			if root != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("readGraphRoot() = (%q, %v), want root %q", root, err, tc.want)
			}
			wantQueries := []string{linearGraphRootSQL(testGraphRoot)}
			if tc.fallback != "" || tc.fallbackErr != nil {
				wantQueries = append(wantQueries, graphRootSQL)
			}
			if !slices.Equal(queries, wantQueries) {
				t.Errorf("queries = %q, want %q", queries, wantQueries)
			}
		})
	}
}
