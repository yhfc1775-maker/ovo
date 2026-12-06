package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// B-R1-03: repeated quarantines of the same base name must keep only
// the newest MaxQuarantinedFiles files, delete the older ones, leave
// unrelated files alone, and name every deleted file in the log.
func TestPruneQuarantinedFilesKeepsNewestThree(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "gost.json")

	// Five quarantined files with increasing numeric suffixes (the
	// production naming is .corrupt-<unixnano> / .corrupt-<unix>).
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("%s.corrupt-%d", base, 1000+i)
		if err := os.WriteFile(name, []byte("corrupt"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	// Files that must never be touched: the live config, its backup,
	// and a quarantine file of a different base name.
	for _, p := range []string{base, base + ".bak", filepath.Join(dir, "other.json.corrupt-9999")} {
		if err := os.WriteFile(p, []byte("keep me"), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	var logs []string
	logf := func(msg string) {
		logs = append(logs, msg)
	}
	PruneQuarantinedFiles(fmt.Sprintf("%s.corrupt-%d", base, 1005), MaxQuarantinedFiles, logf)

	// Only the newest 3 survive.
	for i := 1; i <= 5; i++ {
		name := fmt.Sprintf("%s.corrupt-%d", base, 1000+i)
		_, err := os.Stat(name)
		if i <= 2 {
			if !os.IsNotExist(err) {
				t.Fatalf("old quarantine %s must have been deleted, stat err=%v", name, err)
			}
		} else {
			if err != nil {
				t.Fatalf("newest quarantine %s must be kept, stat err=%v", name, err)
			}
		}
	}
	// Unrelated files untouched.
	for _, p := range []string{base, base + ".bak", filepath.Join(dir, "other.json.corrupt-9999")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("unrelated file %s must be kept, stat err=%v", p, err)
		}
	}
	// The log must name both deleted files.
	joined := strings.Join(logs, "\n")
	for _, deleted := range []string{"gost.json.corrupt-1001", "gost.json.corrupt-1002"} {
		if !strings.Contains(joined, deleted) {
			t.Fatalf("prune log must name deleted file %s, got logs:\n%s", deleted, joined)
		}
	}
	if len(logs) != 2 {
		t.Fatalf("want exactly 2 prune log lines (one per deleted file), got %d:\n%s", len(logs), joined)
	}
}

// Pruning when there is nothing in excess deletes nothing and logs nothing.
func TestPruneQuarantinedFilesKeepsAllWhenUnderLimit(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "gost.json")
	for i := 1; i <= 2; i++ {
		name := fmt.Sprintf("%s.corrupt-%d", base, 1000+i)
		if err := os.WriteFile(name, []byte("corrupt"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	var logs []string
	PruneQuarantinedFiles(fmt.Sprintf("%s.corrupt-%d", base, 1002), MaxQuarantinedFiles, func(msg string) {
		logs = append(logs, msg)
	})
	if len(logs) != 0 {
		t.Fatalf("no pruning expected, got logs: %v", logs)
	}
	for i := 1; i <= 2; i++ {
		if _, err := os.Stat(fmt.Sprintf("%s.corrupt-%d", base, 1000+i)); err != nil {
			t.Fatalf("quarantine file must be kept: %v", err)
		}
	}
}

// A nil logf must not panic: pruning still happens, silently.
func TestPruneQuarantinedFilesNilLogf(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "gost.json")
	for i := 1; i <= 4; i++ {
		name := fmt.Sprintf("%s.corrupt-%d", base, 1000+i)
		if err := os.WriteFile(name, []byte("corrupt"), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	PruneQuarantinedFiles(fmt.Sprintf("%s.corrupt-%d", base, 1004), MaxQuarantinedFiles, nil)
	matches, err := filepath.Glob(base + ".corrupt-*")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	if len(matches) != 3 {
		t.Fatalf("want 3 quarantine files after prune, got %v", matches)
	}
}
