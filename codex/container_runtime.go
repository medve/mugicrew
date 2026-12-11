package codex

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const containerRuntimeEnv = "MUGICREW_CODEX_CONTAINER_RUNTIME"

// VerificationRuntime names the operator-approved container for local tests.
// A host-sandbox Codex profile delegates no such execution to the controller.
func (b *Backend) VerificationRuntime() string {
	return b.Env[containerRuntimeEnv]
}

// VerifyVerificationRuntime repeats the named-runtime check when a resumed
// controller is about to launch a persisted test.
func VerifyVerificationRuntime(name string) error {
	return verifyContainerRuntime(name)
}

// The operator explicitly delegates isolation to this one named container.
// This guard prevents accidental use on the host or a different container; it
// is not an authentication boundary against someone controlling Docker itself.
func verifyContainerRuntime(name string) error {
	fail := func(reason string) error {
		return fmt.Errorf("Codex: container runtime %q: %s", name, reason)
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`).MatchString(name) {
		return fail("expected a Docker container name")
	}
	if runtime.GOOS != "linux" {
		return fail("not Linux")
	}
	if _, err := os.Stat("/.dockerenv"); err != nil {
		return fail("Docker marker missing")
	}
	mounts, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return fail("cannot read mount namespace")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	// Project only identity and liveness; never retrieve container environment.
	out, err := exec.CommandContext(ctx, "docker", "inspect", "--type", "container", "--format", `{"id":{{json .Id}},"name":{{json .Name}},"running":{{json .State.Running}}}`, name).Output()
	if err != nil {
		return fail("cannot verify running container identity")
	}
	var container struct {
		ID      string
		Name    string
		Running bool
	}
	if json.Unmarshal(out, &container) != nil || !matchesContainerMount(name, container.ID, container.Name, container.Running, string(mounts)) {
		return fail("current mount namespace does not match running named container")
	}
	return nil
}

func matchesContainerMount(expected, id, name string, running bool, mounts string) bool {
	if len(id) != 64 || strings.Trim(id, "0123456789abcdef") != "" || name != "/"+expected || !running {
		return false
	}
	for _, line := range strings.Split(mounts, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 6 && fields[4] == "/etc/hostname" && strings.HasSuffix(fields[3], "/containers/"+id+"/hostname") {
			return true
		}
	}
	return false
}

func (b *Backend) stagePrompt(prompt string, readOnly bool) string {
	if b.Env[containerRuntimeEnv] != "" && readOnly {
		return prompt + "\n\nThis is a read-only stage. The operator-approved container runtime provides isolation, not a technical read-only filesystem. Do not edit files, commit, modify Beads or external systems, or run commands with side effects. Only inspect and report. All existing task and user permission restrictions remain in force.\n"
	}
	return prompt
}
