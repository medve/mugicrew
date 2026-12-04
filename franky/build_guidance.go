package franky

import (
	"bytes"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// Only operator-selected ignored guidance that matches the primary repository
// can accompany the private checkout. Symlinks retain their canonical target;
// the worker sandbox grants no writes to that target. No hooks are executed.
func buildGuidance(dir, main, worker, patterns string) error {
	raw, err := buildGit(dir, "ls-files", "--others", "--ignored", "--exclude-standard", "-z")
	if err != nil {
		return err
	}
	if raw == "" {
		return nil
	}
	names := strings.Split(strings.TrimSuffix(raw, "\x00"), "\x00")
	if len(names) > 512 {
		return fmt.Errorf("too many ignored files in the assigned checkout")
	}
	for _, name := range names {
		approved := false
		for _, pattern := range strings.Fields(patterns) {
			match, e := path.Match(pattern, name)
			if e != nil {
				return e
			}
			if match {
				approved = true
				break
			}
		}
		if !approved || !filepath.IsLocal(name) || filepath.Clean(name) != name {
			return fmt.Errorf("unregistered ignored path %q in assigned checkout", name)
		}
		if err := copyBuildGuidance(dir, main, worker, name); err != nil {
			return fmt.Errorf("guidance %s: %w", name, err)
		}
	}
	return nil
}

func copyBuildGuidance(dir, main, worker, name string) error {
	src, original, dst := filepath.Join(dir, name), filepath.Join(main, name), filepath.Join(worker, name)
	for _, p := range []string{src, original} {
		parent := filepath.Dir(p)
		real, e := filepath.EvalSymlinks(parent)
		if e != nil || real != parent {
			return fmt.Errorf("unexpected source parent")
		}
	}
	a, err := os.Lstat(src)
	if err != nil {
		return err
	}
	b, err := os.Lstat(original)
	if err != nil {
		return err
	}
	if a.Mode().Type() != b.Mode().Type() {
		return fmt.Errorf("source type differs")
	}
	parent := filepath.Dir(dst)
	root, err := os.OpenRoot(worker)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := root.MkdirAll(filepath.Dir(name), 0700); err != nil {
		return err
	}
	rp, err := filepath.EvalSymlinks(parent)
	if err != nil || rp != parent {
		return fmt.Errorf("unexpected destination parent")
	}
	if _, err = os.Lstat(dst); !os.IsNotExist(err) {
		return fmt.Errorf("destination exists or is inaccessible")
	}
	if a.Mode()&os.ModeSymlink != 0 {
		target, err := filepath.EvalSymlinks(src)
		if err != nil {
			return err
		}
		ref, err := filepath.EvalSymlinks(original)
		if err != nil || ref != target {
			return fmt.Errorf("link target differs from primary checkout")
		}
		return os.Symlink(target, dst)
	}
	if !a.Mode().IsRegular() || a.Mode().Perm()&0111 != 0 || a.Size() > 65536 || a.Size() != b.Size() {
		return fmt.Errorf("expected a small regular guidance file")
	}
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	ref, err := os.ReadFile(original)
	if err != nil || !bytes.Equal(data, ref) {
		return fmt.Errorf("contents differ from primary checkout")
	}
	return os.WriteFile(dst, data, 0400)
}
