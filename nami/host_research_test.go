package nami

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/bd/bdtest"
	"jayulabs.org/mugicrew/contexts/contextstest"
	"jayulabs.org/mugicrew/contract"
)

func TestHostResearchPromptKeepsAgentOffPublication(t *testing.T) {
	p := hostResearchPrompt("test-123")
	for _, want := range []string{"test-123", "exactly one file", "dispatcher will validate", researchDocPointer} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, unwanted := range []string{"Then run", "mugicrew chart append", "%!", "bd close"} {
		if strings.Contains(p, unwanted) {
			t.Errorf("unexpected %q", unwanted)
		}
	}
}

func hostResearchFixture(t *testing.T, nested bool) (string, string, string, bd.Bead, *bdtest.Fake) {
	t.Helper()
	ws, child := contextstest.Workspace(t)
	labels := []string{contextstest.Label}
	prefix := "kid/"
	if nested {
		contextstest.Git(t, ws, "checkout", "--detach", "-q")
	} else {
		child, labels, prefix = ws, nil, ""
	}
	contextstest.Git(t, child, "branch", "chart/chart")
	contextstest.Git(t, child, "checkout", "-q", "-b", "effort/research")
	doc := "docs/research/finding.md"
	if err := os.MkdirAll(filepath.Join(child, "docs/research"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(child, doc), []byte("Finding\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	contextstest.Git(t, child, "add", doc)
	contextstest.Git(t, child, "commit", "-qm", "research")
	bead := bd.Bead{ID: "research", Parent: "chart", Kind: contract.KindResearch, Status: "open"}
	f := bdtest.New(t, bead, bd.Bead{ID: "chart", Kind: contract.KindChart, Status: "open", Labels: labels, Description: "## Decisions-so-far\n"})
	return ws, child, prefix + doc, bead, f
}

func TestHostResearchPublishesNestedCommittedDocument(t *testing.T) {
	for _, nested := range []bool{true, false} {
		t.Run(map[bool]string{true: "nested", false: "root"}[nested], func(t *testing.T) {
			ws, _, doc, bead, f := hostResearchFixture(t, nested)
			called := false
			swap(t, &integrate, func(io.Writer) int {
				called = true
				cwd, _ := os.Getwd()
				if cwd != ws {
					t.Fatalf("integration moved from host %s to %s", ws, cwd)
				}
				return contract.ExitIntegrated
			})
			if err := publishHostResearch(bead, "Wrote "+doc+": finding"); err != nil {
				t.Fatal(err)
			}
			if !called {
				t.Fatal("document was not integrated")
			}
			chart, err := f.Show("chart")
			if err != nil || !strings.Contains(chart.Description, doc) {
				t.Fatalf("missing workspace-qualified Chart index: %+v %v", chart, err)
			}
		})
	}
}

func TestHostResearchNestedPublicationGuards(t *testing.T) {
	for _, scenario := range []string{"wrong-prefix", "unqualified", "wrong-effort", "missing-child-git", "extra-file", "symlink", "integrate-failed"} {
		t.Run(scenario, func(t *testing.T) {
			_, child, doc, bead, f := hostResearchFixture(t, true)
			called := false
			swap(t, &integrate, func(io.Writer) int { called = true; return 1 })
			switch scenario {
			case "wrong-prefix":
				doc = "other/" + strings.TrimPrefix(doc, "kid/")
			case "unqualified":
				doc = strings.TrimPrefix(doc, "kid/")
			case "wrong-effort":
				contextstest.Git(t, child, "checkout", "-qb", "effort/other")
			case "missing-child-git":
				if err := os.RemoveAll(filepath.Join(child, ".git")); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(filepath.Join(child, ".git"), 0o755); err != nil {
					t.Fatal(err)
				}
			case "extra-file":
				if err := os.WriteFile(filepath.Join(child, "extra"), []byte("extra"), 0o644); err != nil {
					t.Fatal(err)
				}
				contextstest.Git(t, child, "add", "extra")
				contextstest.Git(t, child, "commit", "-qm", "extra")
			case "symlink":
				file := filepath.Join(child, strings.TrimPrefix(doc, "kid/"))
				if err := os.Remove(file); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("elsewhere", file); err != nil {
					t.Fatal(err)
				}
				contextstest.Git(t, child, "add", "docs")
				contextstest.Git(t, child, "commit", "-qm", "symlink")
			}
			if err := publishHostResearch(bead, "Wrote "+doc+": finding"); err == nil {
				t.Fatal("invalid publication succeeded")
			}
			if called != (scenario == "integrate-failed") {
				t.Fatalf("unexpected integration call: %v", called)
			}
			if strings.Contains(f.Bead("chart").Description, "finding") {
				t.Fatal("failed publication changed Chart index")
			}
		})
	}
}

func TestHostResearchRejectsUnsafePointers(t *testing.T) {
	b := bd.Bead{ID: "test-123", Parent: "test-456"}
	for _, doc := range []string{"/docs/research/x.md", "../docs/research/x.md", "a/../docs/research/x.md", "a\\b/docs/research/x.md"} {
		err := publishHostResearch(b, "Wrote "+doc+": finding")
		if err == nil || !strings.Contains(err.Error(), "invalid document pointer") {
			t.Errorf("%q: %v", doc, err)
		}
	}
}
