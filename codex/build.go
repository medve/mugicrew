package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// A Build needs working files only. Exclude shared temporary directories
// (including the dispatcher's publish intent) and use no socket or Git grants.
func buildOptions(b *Backend) launchOptions {
	opts := b.options(false)
	opts.overrides = append(opts.overrides, `approval_policy="never"`, "sandbox_workspace_write.exclude_slash_tmp=true", "sandbox_workspace_write.exclude_tmpdir_env_var=true", "sandbox_workspace_write.network_access=false", "sandbox_workspace_write.writable_roots=[]",
		`web_search="disabled"`, "features.apps=false", "features.browser_use_external=false", "features.plugins=false", "features.skill_mcp_dependency_install=false")
	return opts
}

func buildEnv(env []string) []string {
	var clean []string
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		// The worker uses the operator's native CLI login and local tools.
		// Keep the controller's DB, Git routing and proxy environment private.
		switch key {
		case "PATH", "HOME", "USER", "LOGNAME", "LANG", "TERM", "TZ", "CODEX_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "CODEX_SANDBOX_NETWORK_DISABLED":
			clean = append(clean, entry)
		default:
			if strings.HasPrefix(key, "LC_") {
				clean = append(clean, entry)
			}
		}
	}
	return append(clean, "GIT_OPTIONAL_LOCKS=0")
}

// An empty mcp_servers table merges with the user's configuration. Disable
// each effective server for this invocation and verify the resulting list
// before any prompt diagnostic or model process runs.
func localBuildTools(loader *instructionLoader, opts *launchOptions) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for attempt := 0; attempt < 2; attempt++ {
		args := append(opts.probeArgs(), "mcp", "list", "--json")
		data, ok := loader.probe(ctx, args, 256<<10)
		var servers []struct {
			Name    string
			Enabled *bool
		}
		if !ok || json.Unmarshal(data, &servers) != nil || servers == nil || len(servers) > 64 {
			return errors.New("cannot verify local-only Build tools with codex mcp list")
		}
		enabled := false
		for _, s := range servers {
			if s.Enabled == nil || !serverName.MatchString(s.Name) {
				return errors.New("unrecognized server in Build tool configuration")
			}
			if !*s.Enabled {
				continue
			}
			if attempt != 0 {
				return fmt.Errorf("MCP server %q remains enabled for the Build", s.Name)
			}
			enabled = true
			opts.overrides = append(opts.overrides, "mcp_servers."+s.Name+".enabled=false")
		}
		if !enabled {
			loader.configArgs = opts.probeArgs()
			return nil
		}
	}
	return errors.New("could not isolate Build tools")
}

var serverName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
