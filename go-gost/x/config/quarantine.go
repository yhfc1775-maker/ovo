package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// MaxQuarantinedFiles is how many .corrupt-* quarantine files are kept
// per base name (B-R1-03). Quarantine files are forensic evidence, so
// they are never deleted outright at quarantine time — but without any
// cleanup a repeatedly corrupting file accumulates one copy per boot
// forever. Pruning keeps the newest few and drops the rest.
const MaxQuarantinedFiles = 3

// PruneQuarantinedFiles deletes all but the newest keep files that
// share the quarantine naming pattern of quarantinedPath
// (<base>.corrupt-<suffix>, where the suffix is a unixnano/unix
// timestamp). Only files matching that exact base pattern are touched;
// the live file, its .bak, and quarantine files of other base names
// are never deleted. The file that was just quarantined is never
// deleted either. Each deletion is reported through logf, which names
// the deleted file; a nil logf prunes silently. A failed deletion is
// reported through logf (when set) and is never fatal.
func PruneQuarantinedFiles(quarantinedPath string, keep int, logf func(msg string)) {
	if keep < 1 {
		keep = 1
	}
	const marker = ".corrupt-"
	idx := strings.LastIndex(quarantinedPath, marker)
	if idx < 0 {
		return
	}
	base := quarantinedPath[:idx]
	// Match by directory listing, not filepath.Glob: the base path
	// itself may contain glob metacharacters.
	dir := filepath.Dir(base)
	prefix := filepath.Base(base) + marker
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var matches []string
	for _, e := range dirEntries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		matches = append(matches, filepath.Join(dir, e.Name()))
	}
	if len(matches) <= keep {
		return
	}

	type candidate struct {
		path    string
		num     int64 // numeric suffix; unparseable sorts as oldest
		modTime int64
	}
	entries := make([]candidate, 0, len(matches))
	for _, m := range matches {
		c := candidate{path: m}
		if n, err := strconv.ParseInt(strings.TrimPrefix(m, base+marker), 10, 64); err == nil {
			c.num = n
		}
		if st, err := os.Stat(m); err == nil {
			c.modTime = st.ModTime().UnixNano()
		}
		entries = append(entries, c)
	}
	// Newest first: numeric suffix, then mtime, then name.
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].num != entries[j].num {
			return entries[i].num > entries[j].num
		}
		if entries[i].modTime != entries[j].modTime {
			return entries[i].modTime > entries[j].modTime
		}
		return entries[i].path > entries[j].path
	})

	excess := len(entries) - keep
	for i := len(entries) - 1; i >= 0 && excess > 0; i-- {
		victim := entries[i]
		if victim.path == quarantinedPath {
			// Never delete the file that was just quarantined.
			continue
		}
		if err := os.Remove(victim.path); err != nil {
			if logf != nil {
				logf(fmt.Sprintf("quarantine retention: failed to remove old quarantined file %s: %v (keeping newest %d)", victim.path, err, keep))
			}
			continue
		}
		if logf != nil {
			logf(fmt.Sprintf("quarantine retention: removed old quarantined file %s (keeping newest %d)", victim.path, keep))
		}
		excess--
	}
}
