package franky

import (
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/git"
	"jayulabs.org/mugicrew/internal/projecttest"
)

func TestBrowseCorpusPin(t *testing.T) {
	dir := t.TempDir()
	projecttest.Git(t, dir, "init", "-b", "main", "--template=")
	commit := func(s string) string {
		projecttest.WriteFile(t, dir+"/file", s)
		projecttest.Commit(t, dir)
		rev, err := git.Repo(dir).Head("HEAD")
		if err != nil {
			t.Fatal(err)
		}
		return rev
	}
	old, tip, newer := commit("old"), commit("tip"), commit("newer")
	for _, tc := range []struct{ line, want string }{
		{"Description mentions Corpus " + old, tip},
		{"Queue: @browse:AC1\nBrowse Corpus: " + old + "\nOther", old},
		{"Browse Corpus: " + tip, tip},
		{"Browse Corpus: " + newer, ""},
		{"Browse Corpus: " + old[:8], ""},
		{"Browse Corpus: " + strings.Repeat("z", 40), ""},
		{"Browse Corpus: ", ""},
		{"Browse Corpus: " + old + "\nBrowse Corpus: " + tip, ""},
	} {
		cmd := []string{"bash", "-ec", "fixture", "browse", dir, tip}
		err := pinBrowse(bd.Bead{Description: tc.line}, cmd)
		if (err != nil) != (tc.want == "") || err == nil && cmd[5] != tc.want || err != nil && cmd[5] != tip {
			t.Errorf("pin %q: got %s, err %v, want %q", tc.line, cmd[5], err, tc.want)
		}
	}
}
