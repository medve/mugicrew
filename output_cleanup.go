package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// Only the fixed output file expires. Never follow a path from a receipt,
// remove a request directory, or invalidate a recorded test result.
func expireOutputs(dir string, cutoff time.Time, query func(string) ([][]string, error)) error {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var closed map[string]bool
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || len(id) != 64 {
			continue
		}
		if _, err := hex.DecodeString(id); err != nil {
			continue
		}
		log := filepath.Join(id, "output.log")
		result := filepath.Join(id, "result.json")
		if !oldRegular(root, log, cutoff) || !oldRegular(root, result, cutoff) {
			continue
		}
		var req historicalTest
		var receipt struct {
			Exit *int `json:"exit"`
		}
		if !readRecord(root, filepath.Join(id, "request.json"), &req) || req.ID != id || !stallCode.MatchString(req.Owner) || !readRecord(root, result, &receipt) || receipt.Exit == nil {
			continue
		}
		if closed == nil {
			rows, err := query("SELECT id FROM issues WHERE status='closed'")
			if err != nil {
				return err
			}
			closed = map[string]bool{}
			for _, row := range rows {
				if len(row) == 1 {
					closed[row[0]] = true
				}
			}
		}
		if closed[req.Owner] {
			if err := root.Remove(log); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}

func oldRegular(root *os.Root, path string, cutoff time.Time) bool {
	info, err := root.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff)
}

func readRecord(root *os.Root, path string, out any) bool {
	info, err := root.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return false
	}
	data, err := root.ReadFile(path)
	return err == nil && json.Unmarshal(data, out) == nil
}

// Keep the historical receipt types so malformed records cannot authorize log removal.
type historicalTest struct {
	ID, Owner, Class     string
	Argv                 []string
	Attempt              int
	ClassifierVersion    int    `json:"classifier_version"`
	ClassificationReason string `json:"classification_reason"`
	CommandSignature     string `json:"command_signature"`
}
