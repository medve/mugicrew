package franky

import (
	"encoding/hex"
	"fmt"
	"strings"

	"jayulabs.org/mugicrew/bd"
	"jayulabs.org/mugicrew/git"
)

// pinBrowse narrows the resolved Corpus mainline tip to the exact revision
// requested by a Browse Build. The queue hashes argv, including this revision.
func pinBrowse(b bd.Bead, argv []string) error {
	pin := ""
	for line := range strings.SplitSeq(b.Description, "\n") {
		value, found := strings.CutPrefix(strings.TrimSpace(line), "Browse Corpus:")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		if _, err := hex.DecodeString(value); pin != "" || len(value) != 40 || err != nil {
			return fmt.Errorf("expected one Browse Corpus: <full commit SHA>")
		}
		pin = strings.ToLower(value)
	}
	if pin == "" {
		return nil
	}
	if len(argv) != 6 {
		return fmt.Errorf("missing Browse source arguments")
	}
	source := git.Repo(argv[4])
	if !source.IsAncestor(pin, argv[5]) {
		return fmt.Errorf("Browse Corpus commit %s must be available on Corpus mainline", pin)
	}
	argv[5] = pin
	return nil
}
