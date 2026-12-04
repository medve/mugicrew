package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuildToolsAndEnvironment(t *testing.T) {
	opts := buildOptions(&Backend{Env: map[string]string{"MUGICREW_CODEX_APPROVE_FOR_ME": "1", "MUGICREW_CODEX_BEADS_SOCKET": "/unavailable"}})
	dir := t.TempDir()
	exe := filepath.Join(dir, "codex")
	script := `#!/bin/sh
case "$*" in
  *'mcp_servers.fixture.enabled=false'*) printf '%s\n' '[{"name":"fixture","enabled":false}]' ;;
  *) printf '%s\n' '[{"name":"fixture","enabled":true}]' ;;
esac
`
	if err := os.WriteFile(exe, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	loader := instructionLoader{cwd: dir, exe: exe}
	if err := localBuildTools(&loader, &opts); err != nil {
		t.Fatal(err)
	}
	args := strings.Join(opts.launchArgs(), " ")
	for _, want := range []string{"--sandbox workspace-write", `approval_policy="never"`, "exclude_slash_tmp=true", "exclude_tmpdir_env_var=true", "network_access=false", "writable_roots=[]", `mcp_servers.fixture.enabled=false`} {
		if !strings.Contains(args, want) {
			t.Errorf("Build arguments missing %s", want)
		}
	}
	for _, bad := range []string{"--approve-for-me", "unix_sockets", "--trust", "--add-dir", "network_proxy=true"} {
		if strings.Contains(args, bad) {
			t.Errorf("unexpected permission %s", bad)
		}
	}
	if !slices.Equal(loader.configArgs, opts.probeArgs()) {
		t.Fatal("probe options differ from the Build configuration")
	}
	got := buildEnv([]string{"HOME=/home/fixture", "BEADS_DIR=/db", "MUGICREW_PUBLISH=/intent", "AUTH_TOKEN=x", "HTTPS_PROXY=x", "GIT_DIR=/admin"})
	if !slices.Equal(got, []string{"HOME=/home/fixture", "GIT_OPTIONAL_LOCKS=0"}) {
		t.Fatalf("Build environment = %q", got)
	}
	if err := os.WriteFile(exe, []byte("#!/bin/sh\necho '[{\"name\":\"fixture\",\"enabled\":true}]'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := localBuildTools(&loader, &opts); err == nil {
		t.Fatal("accepted an active server")
	}
}
