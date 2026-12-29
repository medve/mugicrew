package cfglayer

import (
	"bytes"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func capsRepo(t *testing.T, shared, local string) string {
	t.Helper()
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	for path, body := range map[string]string{
		filepath.Join(root, ".mugicrew", "config.toml"):        shared,
		filepath.Join(root, ".git", "mugicrew", "config.toml"): local,
	} {
		if body == "" {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func logs(t *testing.T) *bytes.Buffer {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestContextCapsDoNotDeclareContexts(t *testing.T) {
	const shared = `
[context.a]
repo = "one"
gate = "keep"
max_afk = 1
[context.b]
repo = "two"
max_afk = 3
[context.shared_limit]
max_afk = 4
`
	sharedContexts := map[string]Context{"a": {Repo: "one", Gate: "keep"}, "b": {Repo: "two"}}
	for _, tc := range []struct {
		name, local string
		want        map[string]Context
	}{
		{"shared cap alone", "", sharedContexts},
		{"local caps on existing and absent names", "[context.a]\nmax_afk = 2\n[context.absent]\nmax_afk = 5\n", sharedContexts},
		{"inline cap", "context = { a = { max_afk = 2 } }\n", sharedContexts},
		{"dotted cap", "context.a.max_afk = 2\n", sharedContexts},
		{"bad cap value", "[context.a]\nmax_afk = \"bad\"\n", sharedContexts},
		{"malformed TOML", "[context.a]\nmax_afk = [\n", sharedContexts},
		{"mistyped repo", "[context.a]\nmax_afk = 2\nrepo = 3\n", sharedContexts},
		{"explicit and mixed local declarations", "[context.a]\nmax_afk = 2\n[context.c]\nrepo = \"three\"\nmax_afk = 6\n", map[string]Context{"c": {Repo: "three"}}},
		{"blank declaration", "[context.a]\n", map[string]Context{"a": {}}},
		{"unknown sibling field", "[context.a]\nmax_afk = 2\n[context.a.future]\n", map[string]Context{"a": {}}},
		{"empty path field", "[context.a]\nmax_afk = 2\npath = \"\"\n", map[string]Context{"a": {}}},
		{"sequence field", "[context.a]\nmax_afk = 2\nsequences = []\n", map[string]Context{"a": {}}},
		{"gate field", "[context.a]\nmax_afk = 2\ngate = \"local\"\n", map[string]Context{"a": {Gate: "local"}}},
		{"invalid local declaration excludes shared", "[context.a]\nmax_afk = 2\nrepo = \"one\"\npath = \"two\"\n", map[string]Context{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Contexts(capsRepo(t, shared, tc.local)); !maps.Equal(got, tc.want) || got == nil {
				t.Errorf("Contexts = %v, want %v", got, tc.want)
			}
		})
	}

	root := capsRepo(t, shared, "[context.a]\nmax_afk = 2\n[context.absent]\nmax_afk = 5\n")
	if got := Repos(root); !maps.Equal(got, map[string]string{"a": "one", "b": "two"}) {
		t.Errorf("Repos = %v, want a and b", got)
	}
	if got := ResolveContextGate(root, "a"); got != (GateSpec{Kind: GateNix, Value: "keep"}) {
		t.Errorf("ResolveContextGate(a) = %+v, want keep", got)
	}
	if got := ContextCaps(root); !maps.Equal(got, map[string]int{"a": 2, "b": 3, "shared_limit": 4, "absent": 5}) {
		t.Errorf("ContextCaps = %v, want independent caps from both layers", got)
	}
	if got := Contexts(capsRepo(t, "[context.a]\nmax_afk = 1\n", "[context.b]\nmax_afk = 2\n")); got != nil {
		t.Errorf("Contexts = %v, want none when both layers only set caps", got)
	}
}

func TestContextCapsCaseInsensitiveKeyDoesNotDeclare(t *testing.T) {
	root := capsRepo(t, "[context.a]\nrepo = \"one\"\n", "[context.a]\nMAX_AFK = 2\n")
	if got := ContextCaps(root); !maps.Equal(got, map[string]int{"a": 2}) {
		t.Errorf("ContextCaps = %v, want a capped at 2", got)
	}
	if got := Repos(root); !maps.Equal(got, map[string]string{"a": "one"}) {
		t.Errorf("Repos = %v, want a routed to one", got)
	}
}

// Each context falls through per key from the local layer to the shared one, and a bad
// local value falls through to the shared value instead of uncapping the context.
func TestContextCapsFallThroughPerKey(t *testing.T) {
	for _, tc := range []struct {
		name, shared, local string
		want                map[string]int
	}{
		{"shared only", "[context.corpus]\nmax_afk = 1\n", "", map[string]int{"corpus": 1}},
		{"local overrides shared", "[context.corpus]\nmax_afk = 1\n", "[context.corpus]\nmax_afk = 3\n", map[string]int{"corpus": 3}},
		{"local declares another context, shared cap stays", "[context.corpus]\nmax_afk = 1\n", "[context.web]\npath = \"w\"\n", map[string]int{"corpus": 1}},
		{"local sets one context, shared the other", "[context.a]\nmax_afk = 1\n[context.b]\nmax_afk = 2\n", "[context.a]\nmax_afk = 4\n", map[string]int{"a": 4, "b": 2}},
		{"local bad value falls through", "[context.corpus]\nmax_afk = 1\n", "[context.corpus]\nmax_afk = \"x\"\n", map[string]int{"corpus": 1}},
		{"local malformed TOML falls through", "[context.corpus]\nmax_afk = 1\n", "[context.corpus\nmax_afk = 1\n", map[string]int{"corpus": 1}},
		{"zero is unusable", "[context.corpus]\nmax_afk = 0\n", "", nil},
		{"negative is unusable", "[context.corpus]\nmax_afk = -3\n", "", nil},
		{"float is unusable", "[context.corpus]\nmax_afk = 1.0\n", "", nil},
		{"string is unusable", "[context.corpus]\nmax_afk = \"1\"\n", "", nil},
		{"bool is unusable", "[context.corpus]\nmax_afk = true\n", "", nil},
		{"dotted key", "context.corpus.max_afk = 2\n", "", map[string]int{"corpus": 2}},
		{"no key", "[context.corpus]\nrepo = \"c\"\n", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ContextCaps(capsRepo(t, tc.shared, tc.local))
			if len(got) != len(tc.want) {
				t.Fatalf("ContextCaps = %v, want %v", got, tc.want)
			}
			for k, v := range tc.want {
				if got[k] != v {
					t.Errorf("ContextCaps = %v, want %v", got, tc.want)
				}
			}
		})
	}
}

// A key a context table does not read, and a top-level max_afk, are warned, not silent.
func TestContextCapsWarnOnUnknownKeys(t *testing.T) {
	for _, tc := range []struct{ name, shared, want string }{
		{"typo max-afk", "[context.corpus]\nrepo = \"c\"\nmax-afk = 1\n", "context.corpus.max-afk"},
		{"typo MaxAFK", "[context.corpus]\nMaxAFK = 1\n", "context.corpus.MaxAFK"},
		{"top level", "max_afk = 1\n[context.corpus]\nrepo = \"c\"\n", "max_afk belongs in a [context.<name>] table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			buf := logs(t)
			if got := ContextCaps(capsRepo(t, tc.shared, "")); len(got) != 0 {
				t.Errorf("ContextCaps = %v, want none", got)
			}
			if !strings.Contains(buf.String(), "config.unusable") || !strings.Contains(buf.String(), tc.want) {
				t.Errorf("no config.unusable naming %q:\n%s", tc.want, buf.String())
			}
		})
	}
	buf := logs(t)
	ContextCaps(capsRepo(t, "[context.corpus]\npath = \"c\"\ngate = \"g\"\ngate_command = \"\"\nmax_afk = 2\n", ""))
	if strings.Contains(buf.String(), "config.unusable") {
		t.Errorf("a context table's own keys warned:\n%s", buf.String())
	}
}
