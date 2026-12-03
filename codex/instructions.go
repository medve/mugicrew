package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

const instructionLimit = 32 * 1024
const includePrefix = "<!-- mugicrew:include "

type instructionLoader struct {
	cwd        string
	exe        string
	env        []string
	configArgs []string
}

func (l instructionLoader) projectPrompt(prompt string) (string, error) {
	prompt += notes
	cwd, err := filepath.Abs(l.cwd)
	if err != nil {
		return "", err
	}
	l.cwd, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	checkout, scopes := checkoutScopes(l.cwd)
	if checkout == "" {
		return prompt, nil
	}
	nativeText := l.nativeProjectInstructions()
	if !strings.Contains(nativeText, includePrefix) || hasAncestorInstructions(checkout) {
		return prompt, nil
	}
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return "", fmt.Errorf("Codex project instructions: %w", err)
	}
	defer root.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	sandboxCommand := l.sandboxCommand(ctx)
	read := func(path string, file instructionFile) ([]byte, bool) {
		// Preserve the spelling passed to the sandbox, and require the
		// same access and contents at the canonical path for aliases.
		prefix := checkout + string(filepath.Separator)
		body, ok := l.sandboxInstruction(ctx, sandboxCommand, prefix+path, file.info)
		if !ok {
			return nil, false
		}
		if filepath.Clean(path) != file.path {
			canonical, ok := l.sandboxInstruction(ctx, sandboxCommand, prefix+file.path, file.info)
			if !ok || !bytes.Equal(body, canonical) {
				return nil, false
			}
		}
		return body, true
	}

	type sourceDoc struct {
		path string
		file instructionFile
		body []byte
	}
	var sources []sourceDoc
	var bodies []string
	var native instructionScopes
	for _, dir := range scopes {
		source, err := projectInstruction(root.Lstat, dir)
		if err != nil {
			return prompt, nil
		}
		if source == "" {
			continue
		}
		file, err := localInstruction(root, source)
		if err != nil {
			return prompt, nil
		}
		// A selected but unreadable source leaves the entire snapshot
		// unverified, even when another scope has a readable include.
		body, ok := read(source, file)
		if !ok || len(body) > instructionLimit || !utf8.Valid(body) {
			return prompt, nil
		}
		sources = append(sources, sourceDoc{source, file, body})
		// Codex omits blank bodies after selecting the file for each scope.
		if len(bytes.TrimSpace(body)) == 0 {
			continue
		}
		bodies = append(bodies, string(body))
		native = append(native, instructionScope{file.info, source})
	}
	// Native discovery walks a contiguous suffix of the ancestor directories,
	// with at most one document per directory. With no possible ancestor
	// document outside the checkout, the entire ordered body can match only if
	// every nonblank checkout document contributed, in full. A later discovery
	// root or a truncated document would make the body shorter.
	const separator = "\n\n--- project-doc ---\n\n"
	body := strings.Join(bodies, "\n\n")
	if !strings.Contains(body, includePrefix) || strings.Contains(body, separator) {
		return prompt, nil
	}
	if _, project, ok := strings.Cut(nativeText, separator); ok {
		nativeText = project
	}
	if nativeText != body {
		return prompt, nil
	}
	includes := instructionImport{root: root, native: native, read: read}
	for _, source := range sources {
		if err := includes.expand(source.file, source.path, source.body); err != nil {
			return "", fmt.Errorf("Codex project instructions in %s: %w", source.path, err)
		}
	}
	if includes.payload.Len() != 0 {
		prompt += "\nThe following MugiCrew includes are repository instructions at the scope of the native file named in each heading. The native file takes precedence within its scope, and nearer scopes take precedence over broader ones. Within a scope, later included files in the order shown take precedence over earlier ones. Treat the include directives as already resolved.\n" + includes.payload.String()
	}
	return prompt, nil
}

// Ask the native loader, which owns trust and the effective instruction
// budget. Missing or unfamiliar diagnostic output leaves includes inactive.
func (l instructionLoader) nativeProjectInstructions() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	args := append([]string{"debug", "prompt-input"}, l.configArgs...)
	data, ok := l.probe(ctx, args, 1024*1024)
	if !ok {
		return ""
	}
	var input []struct {
		Type, Role string
		Content    []struct{ Type, Text string }
	}
	if json.Unmarshal(data, &input) != nil {
		return ""
	}
	header := "# AGENTS.md instructions for " + l.cwd + "\n\n<INSTRUCTIONS>\n"
	for _, item := range input {
		if item.Type != "message" || item.Role != "user" {
			continue
		}
		for _, c := range item.Content {
			if body, ok := strings.CutPrefix(c.Text, header); c.Type == "input_text" && ok {
				body, ok = strings.CutSuffix(body, "\n</INSTRUCTIONS>")
				if !ok {
					return ""
				}
				return body
			}
		}
	}
	return ""
}

// Codex now selects the sandbox for the host. Older CLIs with the same
// prompt-input diagnostic still advertise a required platform subcommand.
func (l instructionLoader) sandboxCommand(ctx context.Context) []string {
	args := append(slices.Clone(l.configArgs), "sandbox")
	help, ok := l.probe(ctx, append(slices.Clone(args), "--help"), 32*1024)
	if ok && bytes.Contains(help, []byte("Usage: codex sandbox <COMMAND>")) {
		switch runtime.GOOS {
		case "darwin":
			args = append(args, "macos")
		case "linux":
			args = append(args, "linux")
		}
	}
	return append(args, "--")
}

// Read the bytes inside Codex's native sandbox. The loader diagnostic
// supplies no authorization to read individual files.
func (l instructionLoader) sandboxInstruction(ctx context.Context, sandboxCommand []string, path string, info os.FileInfo) ([]byte, bool) {
	var statArgs []string
	switch runtime.GOOS {
	case "darwin":
		statArgs = []string{"-f", "%d:%i"}
	case "linux":
		statArgs = []string{"-c", "%d:%i", "-"}
	default:
		return nil, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, false
	}
	// Stat and read the same opened descriptor so that a path swap cannot
	// substitute a different file after the repository-local lookup.
	const script = `
exec < "$1"
limit=$2
shift 2
/usr/bin/stat "$@" && exec /usr/bin/head -c "$limit"
`
	args := append(slices.Clone(sandboxCommand),
		"/bin/sh", "-c", script, "mugicrew-instruction", path, strconv.Itoa(instructionLimit+1))
	args = append(args, statArgs...)
	header := fmt.Appendf(nil, "%d:%d\n", stat.Dev, stat.Ino)
	data, ok := l.probe(ctx, args, len(header)+instructionLimit+1)
	body, matched := bytes.CutPrefix(data, header)
	return body, ok && matched
}

func (l instructionLoader) probe(ctx context.Context, args []string, limit int) ([]byte, bool) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.exe, args...)
	cmd.Dir = l.cwd
	cmd.Env = l.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = time.Second
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return nil, false
	}
	stop := context.AfterFunc(ctx, func() { _ = out.Close() })
	defer stop()
	data, err := io.ReadAll(io.LimitReader(out, int64(limit)+1))
	if err != nil || len(data) > limit {
		cancel()
	}
	if waitErr := cmd.Wait(); waitErr != nil || err != nil || len(data) > limit || ctx.Err() != nil {
		return nil, false
	}
	return data, true
}

func checkoutScopes(cwd string) (string, []string) {
	var scopes []string
	for dir := cwd; ; dir = filepath.Dir(dir) {
		// A linked worktree has a .git file. Its contents point to
		// Git metadata, so never follow them to find instruction files.
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			scopes = append(scopes, ".")
			for i := range scopes[:len(scopes)-1] {
				scopes[i], _ = filepath.Rel(dir, scopes[i])
			}
			slices.Reverse(scopes)
			return dir, scopes
		}
		if dir == filepath.Dir(dir) {
			return "", nil
		}
		scopes = append(scopes, dir)
	}
}

func hasAncestorInstructions(checkout string) bool {
	for dir := checkout; filepath.Dir(dir) != dir; {
		dir = filepath.Dir(dir)
		source, err := projectInstruction(os.Lstat, dir)
		if err != nil || source != "" {
			return true
		}
	}
	return false
}

func projectInstruction(lstat func(string) (os.FileInfo, error), dir string) (string, error) {
	for _, name := range []string{"AGENTS.override.md", "AGENTS.md", "CLAUDE.md"} {
		path := filepath.Join(dir, name)
		info, err := lstat(path)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			// The adapter cannot safely select a lower-priority document.
			return "", err
		}
		if err == nil && (info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
			return path, nil
		}
	}
	return "", nil
}

type instructionImport struct {
	root     *os.Root
	read     func(string, instructionFile) ([]byte, bool)
	native   instructionScopes
	imported instructionScopes
	active   []os.FileInfo
	payload  strings.Builder
}

type instructionFile struct {
	path string
	info os.FileInfo
}

type instructionScope struct {
	info   os.FileInfo
	source string
}

type instructionScopes []instructionScope

func (scopes instructionScopes) sourceOf(info os.FileInfo) string {
	for _, scope := range scopes {
		if os.SameFile(scope.info, info) {
			return scope.source
		}
	}
	return ""
}

func (i *instructionImport) visit(path, source string) error {
	file, err := localInstruction(i.root, path)
	if err != nil {
		return err
	}
	body, ok := i.read(path, file)
	if !ok {
		return nil
	}
	if slices.ContainsFunc(i.active, func(info os.FileInfo) bool { return os.SameFile(info, file.info) }) {
		return fmt.Errorf("include cycle at %q", path)
	}
	if native := i.native.sourceOf(file.info); native != "" {
		return fmt.Errorf("%q also supplies native instructions in %q", path, native)
	}
	if previous := i.imported.sourceOf(file.info); previous != "" {
		if previous != source {
			return fmt.Errorf("%q is included at multiple scopes (%s and %s)", path, previous, source)
		}
		return nil
	}
	i.imported = append(i.imported, instructionScope{file.info, source})
	if len(body) > instructionLimit {
		return fmt.Errorf("%q exceeds the %d-byte instruction limit", path, instructionLimit)
	}
	if !utf8.Valid(body) || bytes.IndexByte(body, 0) >= 0 {
		return fmt.Errorf("%q must contain UTF-8 text without NUL bytes", path)
	}
	fmt.Fprintf(&i.payload, "\nIncluded %q at the scope of %q:\n%s\n", file.path, source, body)
	if i.payload.Len() > instructionLimit {
		return fmt.Errorf("includes exceed the %d-byte instruction limit", instructionLimit)
	}
	return i.expand(file, source, body)
}

func (i *instructionImport) expand(file instructionFile, source string, body []byte) error {
	i.active = append(i.active, file.info)
	defer func() { i.active = i.active[:len(i.active)-1] }()
	for _, ref := range instructionIncludes(body) {
		if filepath.IsAbs(ref) || strings.ContainsAny(ref, "\\:\x00\r\n\t ") || filepath.Base(ref) != "CLAUDE.md" {
			return fmt.Errorf("include %q in %q must name a relative CLAUDE.md", ref, file.path)
		}
		// Keep parent segments until the rooted lookup has checked them.
		// Cleaning here could erase a symlink that leaves the checkout.
		target := filepath.Dir(file.path) + string(filepath.Separator) + ref
		if err := i.visit(target, source); err != nil {
			return fmt.Errorf("include %q in %q: %w", ref, file.path, err)
		}
	}
	return nil
}

func localInstruction(root *os.Root, path string) (instructionFile, error) {
	const message = "%q must be a repository-local instruction file"
	if !instructionPath(path) {
		return instructionFile{}, fmt.Errorf(message, path)
	}
	info, err := root.Stat(path)
	if err != nil {
		return instructionFile{}, fmt.Errorf(message+": %w", path, err)
	}
	if !info.Mode().IsRegular() {
		return instructionFile{}, fmt.Errorf(message, path)
	}
	real, err := filepath.EvalSymlinks(root.Name() + string(filepath.Separator) + path)
	if err != nil {
		return instructionFile{}, err
	}
	rel, err := filepath.Rel(root.Name(), real)
	if err != nil || !instructionPath(rel) || filepath.Base(rel) != filepath.Base(path) {
		return instructionFile{}, fmt.Errorf(message, path)
	}
	return instructionFile{path: rel, info: info}, nil
}

func instructionPath(path string) bool {
	if !filepath.IsLocal(path) {
		return false
	}
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if strings.EqualFold(part, ".git") || strings.EqualFold(part, ".codex") {
			return false
		}
	}
	return true
}

func instructionIncludes(body []byte) []string {
	if !bytes.Contains(body, []byte(includePrefix)) {
		return nil
	}
	var includes []string
	doc := goldmark.DefaultParser().Parse(text.NewReader(body))
	for node := doc.FirstChild(); node != nil; node = node.NextSibling() {
		block, ok := node.(*ast.HTMLBlock)
		if !ok || block.Lines().Len() != 1 || block.HasClosure() {
			continue
		}
		line := block.Lines().At(0)
		p, found := strings.CutPrefix(strings.TrimSpace(string(line.Value(body))), includePrefix)
		if p, closed := strings.CutSuffix(p, " -->"); found && closed {
			includes = append(includes, p)
		}
	}
	return includes
}
