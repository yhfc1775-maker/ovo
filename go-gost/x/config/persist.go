package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"gopkg.in/yaml.v3"
)

var (
	persistPath   string
	persistMu     sync.Mutex
	persistEnable bool
)

// SetPersistPath sets the file path where runtime config changes will be
// automatically persisted. Call this once during agent startup before any
// OnUpdate mutations occur.
func SetPersistPath(path string) {
	persistMu.Lock()
	defer persistMu.Unlock()
	persistPath = path
}

func PersistPath() string {
	persistMu.Lock()
	defer persistMu.Unlock()
	return persistPath
}

// ConfigFileUsed returns the config file path the loader resolved for
// the last ReadFile/Load call (viper's ConfigFileUsed). It is set
// before the file is read, so it still names the file when the read
// or unmarshal failed — the D41-03 degraded startup path uses it to
// find the corrupt file when the agent was started without an
// explicit -C flag. Empty when no file was resolved (e.g. no gost.*
// file exists anywhere on the search paths).
func ConfigFileUsed() string {
	return v.ConfigFileUsed()
}

// SetLoadedConfigFile tells the loader that path is the persisted
// config file in force. D41-03: after quarantining a corrupt file
// and restoring from backup / starting empty, viper still points at
// the quarantined or backup path; the next Parse/SIGHUP reload must
// read the restored gost.json, not the quarantine or the .bak.
func SetLoadedConfigFile(path string) {
	v.SetConfigFile(path)
}

// EnablePersist turns on automatic persistence. Call this after the initial
// config has been loaded (e.g. after program.Start) so that startup loading
// does not trigger redundant disk writes.
func EnablePersist() {
	persistMu.Lock()
	defer persistMu.Unlock()
	persistEnable = true
}

// PersistNow writes cfg to the configured persist path atomically, without
// requiring persistence to be enabled. Used by startup self-heal: after
// deduplicating a poisoned persisted config, the healed config must reach
// disk before the next start reads it again, otherwise the next start
// would read the poisoned file once more.
func PersistNow(cfg *Config) error {
	persistMu.Lock()
	path := persistPath
	persistMu.Unlock()

	if path == "" {
		return errors.New("config persist: persist path not set")
	}
	if cfg == nil {
		return errors.New("config persist: nil config")
	}
	return writeConfigFile(path, cfg)
}

// persist writes the current global config to the configured file atomically.
func persist() error {
	return persistCandidate(Global())
}

// Does not read Global: OnUpdate holds globalMux while committing a candidate.
func persistCandidate(cfg *Config) error {
	persistMu.Lock()
	defer persistMu.Unlock()
	path := persistPath
	enabled := persistEnable

	if !enabled || path == "" {
		return nil
	}

	if cfg == nil {
		return nil
	}

	return writeConfigFile(path, cfg)
}

// writeConfigFile marshals cfg as indented JSON and replaces path atomically
// (temp file + rename). It prints the same diagnostics persist() used to.
//
// D41-03: two durability guarantees. (1) Before replacing path, the
// current file is copied to path+".bak" when it still parses as a
// usable config — exactly one backup is kept, and a corrupt current
// file is never allowed to overwrite a good backup. (2) The temp file
// is fsynced before the rename (and the directory is fsynced after
// it), so a power loss cannot leave a torn/empty gost.json behind.
func writeConfigFile(path string, cfg *Config) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(cfg); err != nil {
		fmt.Printf("⚠️ config persist: marshal failed: %v\n", err)
		return fmt.Errorf("config persist: marshal failed: %w", err)
	}

	// Backup first: a failure here must not block the new write.
	if err := backupConfigFile(path); err != nil {
		fmt.Printf("⚠️ config persist: backup previous config failed: %v\n", err)
	}

	// Atomic write: write to temp file then rename
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".gost-*.tmp")
	if err != nil {
		fmt.Printf("⚠️ config persist: create temp file failed: %v\n", err)
		return fmt.Errorf("config persist: create temp file failed: %w", err)
	}
	tmpName := tmp.Name()

	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		fmt.Printf("⚠️ config persist: write failed: %v\n", err)
		return fmt.Errorf("config persist: write failed: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		fmt.Printf("⚠️ config persist: sync temp file failed: %v\n", err)
		return fmt.Errorf("config persist: sync temp file failed: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		fmt.Printf("⚠️ config persist: close temp file failed: %v\n", err)
		return fmt.Errorf("config persist: close temp file failed: %w", err)
	}

	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		fmt.Printf("⚠️ config persist: rename failed: %v\n", err)
		return fmt.Errorf("config persist: rename failed: %w", err)
	}
	syncDir(dir)

	fmt.Printf("💾 节点配置已持久化到 %s\n", path)
	return nil
}

// backupConfigFile copies the current file at path to path+".bak"
// (single most-recent backup, itself written atomically with fsync).
// It is a no-op when there is no current file, and it refuses to
// back up a current file that no longer parses — overwriting the
// last good backup with corrupt bytes would destroy the very
// recovery the backup exists for. A backup failure is returned so
// the caller can warn; it must never block the new write.
//
// Only a regular file holds a previous good config worth backing
// up. Anything else (a FIFO, a socket, a device) must be skipped
// before any read: os.ReadFile opens O_RDONLY, and opening a FIFO
// for reading waits for a writer that may never come. The first
// config persist after startup hung exactly that way whenever the
// agent was started with a FIFO config path (the lifecycle test
// does this on purpose), and the panel never got its AddService
// response back.
func backupConfigFile(path string) error {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	if !parseableConfig(raw) {
		return nil
	}

	bakPath := path + ".bak"
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".gost-bak-*.tmp")
	if err != nil {
		return fmt.Errorf("config persist: create backup temp file failed: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("config persist: write backup failed: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return fmt.Errorf("config persist: sync backup failed: %w", err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("config persist: close backup failed: %w", err)
	}
	if err := os.Rename(tmpName, bakPath); err != nil {
		os.Remove(tmpName)
		return fmt.Errorf("config persist: rename backup failed: %w", err)
	}
	syncDir(dir)
	return nil
}

// parseableConfig reports whether raw parses as a Config, in JSON
// (what writeConfigFile writes) or YAML (what a hand-edited
// persisted file may be). Empty input never counts as parseable.
func parseableConfig(raw []byte) bool {
	if len(bytes.TrimSpace(raw)) == 0 {
		return false
	}
	var cfg Config
	if json.Unmarshal(raw, &cfg) == nil {
		return true
	}
	return yaml.Unmarshal(raw, &cfg) == nil
}

// syncDir best-effort fsyncs a directory so a rename inside it is
// durable. Failures are ignored: the rename already happened and
// the data file itself was fsynced before it.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	_ = d.Sync()
}
