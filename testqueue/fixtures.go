package testqueue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"jayulabs.org/mugicrew/contract"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"jayulabs.org/mugicrew/git"
)

// Only private E2E projects of this checkout can qualify. A shared dev
// project or an arbitrary Compose override never belongs to the queue.
func (e Entry) platformProject() string {
	if e.Plan == nil || !e.Plan.Platform || len(e.Argv) == 0 || e.Argv[0] != projectHelper || os.Getenv("COMPOSE_FILE") != "" {
		return ""
	}
	return "mugi-" + e.Request.id()[:24]
}

func fixtureProjects(e Entry) map[string]string {
	if !git.IsTempWorktree(e.Root) || e.Root != filepath.Clean(e.Root) || filepath.Dir(filepath.Dir(e.Root)) != os.TempDir() || filepath.Dir(e.Dir) != e.Root || filepath.Clean(e.Dir) != e.Dir {
		return nil
	}
	projects := map[string]string{}
	switch filepath.Base(e.Dir) {
	case "caselaw-corpus":
		for _, app := range []string{"caselaw-corpus-api-db-e2e", "caselaw-corpus-api-e2e"} {
			dir := filepath.Join(e.Dir, "apps", app)
			digest := sha256.Sum256([]byte(dir))
			projects[dir] = fmt.Sprintf("%s-%x", app, digest[:12])
		}
	case "caselaw-project":
		if name := e.platformProject(); name != "" {
			projects[filepath.Join(e.Dir, "apps/caselaw-platform-api-db-e2e")] = name
		} else if helperPrefix(e.Argv) == 4 {
			name := strings.TrimPrefix(e.Argv[3], "E2E_COMPOSE_PROJECT_NAME=")
			if name == strings.ReplaceAll(e.Owner, ".", "-")+"-pgtap" {
				projects[filepath.Join(e.Dir, "apps/caselaw-platform-api-db-e2e")] = name
			}
		}
	}
	return projects
}

type dockerCall func(context.Context, ...string) ([]byte, error)

func localDocker(ctx context.Context, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, "docker", append([]string{"--host", "unix:///var/run/docker.sock"}, args...)...).Output()
}

// Docker ANDs the two exact label filters. Never parse container labels or
// interpolate them into commands. Only the daemon's full IDs can reach stop.
func fixtureIDs(ctx context.Context, call dockerCall, dir, project string, all bool) ([]string, error) {
	args := []string{"ps", "--no-trunc", "--quiet", "--filter", "label=com.docker.compose.project=" + project, "--filter", "label=com.docker.compose.project.working_dir=" + dir}
	if all {
		args = append(args, "--all")
	}
	data, err := call(ctx, args...)
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(data))
	for _, id := range ids {
		if b, err := hex.DecodeString(id); err != nil || len(b) != 32 {
			return nil, fmt.Errorf("invalid Docker container ID")
		}
	}
	return ids, nil
}

const fixtureMarker = "fixtures.json"

type emptyProjects struct {
	Request string
	Names   []string
}

// Record only empty namespaces, including stopped containers in the check.
func armFixtures(e Entry, dir string, call dockerCall) func() {
	projects := fixtureProjects(e)
	if len(projects) == 0 {
		return func() {}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	empty := emptyProjects{Request: e.ID}
	for path, name := range projects {
		if ids, err := fixtureIDs(ctx, call, path, name, true); err == nil && len(ids) == 0 {
			empty.Names = append(empty.Names, name)
		}
	}
	marker := filepath.Join(dir, fixtureMarker)
	if len(empty.Names) == 0 || writeJSON(marker, empty) != nil {
		return func() {}
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		stopFixtures(ctx, e, marker, call)
	}
}

// Use the same lock as Corpus scripts/local/e2e-compose-test.sh. A direct
// runner or a child that outlived its supervisor may still own the project.
var corpusLockDir = fmt.Sprintf("/tmp/caselaw-corpus-e2e-locks-%d", os.Getuid())

// Corpus isolates containers per checkout but serializes local Compose
// runs per user. Leave capacity free during an external run. The runner
// still owns the actual lock, including races after this snapshot.
func (e Entry) waitingForCorpus() bool {
	if e.Class != Heavy || e.fixture != independent || os.Getenv("GITLAB_CI") == "true" || !isolatedCorpus(e.Request) {
		return false
	}
	f, err := os.OpenFile(filepath.Join(corpusLockDir, "local-harness"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return false
	}
	return syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB) == syscall.EWOULDBLOCK
}

func stopFixtures(ctx context.Context, e Entry, marker string, call dockerCall) {
	var empty emptyProjects
	if readJSON(marker, &empty) != nil || empty.Request != e.ID {
		return
	}
	for dir, name := range fixtureProjects(e) {
		if !slices.Contains(empty.Names, name) {
			continue
		}
		if filepath.Base(e.Dir) == "caselaw-corpus" {
			file := filepath.Join(corpusLockDir, fmt.Sprintf("project-%x", sha256.Sum256([]byte(name))))
			lock, err := acquire(file, syscall.LOCK_EX|syscall.LOCK_NB, false)
			if os.IsNotExist(err) {
				continue
			} // the runner never acquired a lock
			if err != nil {
				return
			}
			defer lock.Close()
		}
		ids, err := fixtureIDs(ctx, call, dir, name, false)
		if err == nil && len(ids) > 0 {
			_, err = call(ctx, append([]string{"stop", "--timeout", "8"}, ids...)...)
		}
		if err != nil {
			slog.Warn("test_queue.cleanup_pending", "request", e.ID)
			return
		}
		if len(ids) > 0 {
			slog.Info("test_queue.fixtures_stopped", "request", e.ID, "count", len(ids))
		}
	}
	_ = os.Remove(marker)
}

// Recover only a closed owner's retired checkout. Never wait on a live run.
func (q Queue) RecoverFixtures(closed func(string) bool) { q.recoverFixtures(closed, localDocker) }
func (q Queue) recoverFixtures(closed func(string) bool, call dockerCall) {
	markers, _ := filepath.Glob(filepath.Join(q.Dir, "*", fixtureMarker))
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	for _, marker := range markers {
		if ctx.Err() != nil {
			return
		}
		dir := filepath.Dir(marker)
		var e Entry
		if readJSON(filepath.Join(dir, "request.json"), &e) != nil || e.ID != filepath.Base(dir) || e.ID != e.Request.id() || len(fixtureProjects(e)) == 0 {
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "started")); err != nil {
			continue
		}
		if _, err := os.Lstat(e.Root); !os.IsNotExist(err) || !closed(e.Owner) {
			continue
		}
		lock, err := acquire(filepath.Join(dir, "run.lock"), syscall.LOCK_EX|syscall.LOCK_NB, false)
		if err != nil {
			continue
		}
		stopFixtures(ctx, e, marker, call)
		lock.Close()
	}
}

// Follow just this checkout's one-off exits. A stream avoids Docker's small
// event replay window during long suites. Nothing here authorizes a pass.
func observeServices(e Entry) func() *contract.ServiceProgress {
	none := func() *contract.ServiceProgress { return nil }
	if !fullCorpusDB(e.Request) {
		return none
	}
	dir := filepath.Join(e.Dir, "apps", "caselaw-corpus-api-db-e2e")
	project := fixtureProjects(e)[dir]
	if project == "" {
		return none
	}
	const recipe = "--up api-db --run pgtap --run historylock --run pacerexec --run reviewcopy --run pacerprep --run prodshape"
	if !strings.Contains(localFile(e.Dir, "Makefile"), "e2e-compose-test.sh "+recipe+"\n") {
		return none
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "docker", "--host", "unix:///var/run/docker.sock", "events", "--since", time.Now().UTC().Format(time.RFC3339Nano),
		"--filter", "type=container", "--filter", "event=die", "--filter", "label=com.docker.compose.project="+project,
		"--filter", "label=com.docker.compose.project.working_dir="+dir, "--filter", "label=com.docker.compose.oneoff=True",
		"--format", `{{index .Actor.Attributes "com.docker.compose.service"}} {{index .Actor.Attributes "exitCode"}}`)
	var events bytes.Buffer
	cmd.Stdout = &events
	if err := cmd.Start(); err != nil {
		cancel()
		return none
	}
	return func() *contract.ServiceProgress {
		cancel()
		_ = cmd.Wait()
		return serviceExits(events.String())
	}
}

var schemaServices = []string{"pgtap", "historylock", "pacerexec", "reviewcopy", "pacerprep", "prodshape"}

func serviceExits(raw string) *contract.ServiceProgress {
	order := schemaServices
	lines := strings.Split(strings.TrimSpace(raw), "\n")
	for i, line := range lines {
		name, code, _ := strings.Cut(line, " ")
		exit, err := strconv.ParseUint(code, 10, 8)
		if err != nil || i >= len(order) || name != order[i] {
			return nil
		}
		if exit != 0 {
			if i+1 != len(lines) {
				return nil
			}
			return &contract.ServiceProgress{Completed: order[:i], Remaining: order[i:]}
		}
	}
	return nil
}
