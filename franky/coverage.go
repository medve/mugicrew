package franky

import (
	"jayulabs.org/mugicrew/contract"

	"os"
	"path/filepath"
	"slices"
)

// A narrowed retry is diagnostic. Returning the old request for the original
// HEAD can otherwise cycle between a previous failure and a partial pass.
func focusedRetry(owner, head string, receipt *contract.LocalTestReceipt) ([]string, error) {
	if head == receipt.Head {
		return nil, invalidResult("use @failed after committing the repair; for an environment-only retry submit the explicit command and increment its attempt")
	}
	repo, err := effortRepo(owner)
	if err != nil {
		return nil, err
	}
	argv := receipt.FailedCommand
	start := slices.Index(argv, "--files")
	if start < 0 {
		return nil, invalidResult("missing focused files")
	}
	for _, file := range argv[start+1:] {
		if file == "--base" {
			break
		}
		if !filepath.IsLocal(file) {
			return nil, invalidResult("non-local retry path")
		}
		if info, err := os.Lstat(filepath.Join(string(repo), file)); err != nil || !info.Mode().IsRegular() {
			return nil, invalidResult("a failing file moved; use the current repository mapping")
		}
	}
	return argv, nil
}
