package config

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestReadFileSetsPersistPath(t *testing.T) {
	originalPath := persistPath
	originalEnabled := persistEnable
	persistPath = ""
	persistEnable = false
	t.Cleanup(func() {
		persistPath = originalPath
		persistEnable = originalEnabled
	})

	dir := t.TempDir()
	configFile := filepath.Join(dir, "custom-gost.yaml")
	if err := os.WriteFile(configFile, []byte("services: []\n"), 0o644); err != nil {
		t.Fatalf("write config file: %v", err)
	}

	var cfg Config
	if err := cfg.ReadFile(configFile); err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if persistPath != configFile {
		t.Fatalf("expected persistPath %q, got %q", configFile, persistPath)
	}
}

// D41-03: writeConfigFile keeps exactly one backup of the last usable
// config, fsyncs before rename, and never lets a corrupt current file
// overwrite a good backup.
func TestWriteConfigFileBackupAndFsync(t *testing.T) {
	originalPath := persistPath
	originalEnabled := persistEnable
	persistPath = ""
	persistEnable = false
	t.Cleanup(func() {
		persistPath = originalPath
		persistEnable = originalEnabled
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "gost.json")
	marshal := func(cfg *Config) []byte {
		var buf bytes.Buffer
		if err := cfg.Write(&buf, "json"); err != nil {
			t.Fatalf("marshal config: %v", err)
		}
		return buf.Bytes()
	}
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("read %s: %v", p, err)
		}
		return b
	}

	cfg1 := &Config{Services: []*ServiceConfig{{Name: "svc-a"}}}
	cfg2 := &Config{Services: []*ServiceConfig{{Name: "svc-b"}}}
	cfg3 := &Config{Services: []*ServiceConfig{{Name: "svc-c"}}}

	// First write: no previous file, so no .bak yet.
	if err := writeConfigFile(path, cfg1); err != nil {
		t.Fatalf("writeConfigFile cfg1: %v", err)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("unexpected .bak after first write (err=%v)", err)
	}
	if got := read(path); !bytes.Equal(got, marshal(cfg1)) {
		t.Fatalf("live file = %s, want cfg1", got)
	}

	// Second write: .bak holds cfg1, live file holds cfg2.
	if err := writeConfigFile(path, cfg2); err != nil {
		t.Fatalf("writeConfigFile cfg2: %v", err)
	}
	if got := read(path + ".bak"); !bytes.Equal(got, marshal(cfg1)) {
		t.Fatalf(".bak = %s, want cfg1", got)
	}
	if got := read(path); !bytes.Equal(got, marshal(cfg2)) {
		t.Fatalf("live file = %s, want cfg2", got)
	}

	// Corrupt the live file, then write again: the good .bak must
	// survive — a corrupt current file is never backed up over it.
	if err := os.WriteFile(path, []byte("{{{ not json"), 0o644); err != nil {
		t.Fatalf("corrupt live file: %v", err)
	}
	if err := writeConfigFile(path, cfg3); err != nil {
		t.Fatalf("writeConfigFile cfg3: %v", err)
	}
	if got := read(path + ".bak"); !bytes.Equal(got, marshal(cfg1)) {
		t.Fatalf(".bak = %s after corrupt live file, want cfg1 untouched", got)
	}
	if got := read(path); !bytes.Equal(got, marshal(cfg3)) {
		t.Fatalf("live file = %s, want cfg3", got)
	}

	// No stray temp files left behind by the writes or the backup.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if e.Name() != "gost.json" && e.Name() != "gost.json.bak" {
			t.Fatalf("stray temp file left: %s", e.Name())
		}
	}
}

// D41-03: a current file that does not parse (empty / garbage) is
// never backed up, and a YAML current file is backed up verbatim.
func TestWriteConfigFileBackupSkipsUnparseable(t *testing.T) {
	originalPath := persistPath
	originalEnabled := persistEnable
	persistPath = ""
	persistEnable = false
	t.Cleanup(func() {
		persistPath = originalPath
		persistEnable = originalEnabled
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "gost.json")
	cfg := &Config{Services: []*ServiceConfig{{Name: "svc-a"}}}

	// Empty current file: write succeeds, no .bak is created.
	if err := os.WriteFile(path, []byte{}, 0o644); err != nil {
		t.Fatalf("write empty file: %v", err)
	}
	if err := writeConfigFile(path, cfg); err != nil {
		t.Fatalf("writeConfigFile over empty file: %v", err)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("empty current file produced a .bak (err=%v)", err)
	}

	// YAML current file: it parses, so it is backed up verbatim.
	yamlCfg := []byte("services:\n  - name: svc-yaml\n")
	if err := os.WriteFile(path, yamlCfg, 0o644); err != nil {
		t.Fatalf("write yaml file: %v", err)
	}
	if err := writeConfigFile(path, cfg); err != nil {
		t.Fatalf("writeConfigFile over yaml file: %v", err)
	}
	got, err := os.ReadFile(path + ".bak")
	if err != nil {
		t.Fatalf("read .bak: %v", err)
	}
	if !bytes.Equal(got, yamlCfg) {
		t.Fatalf(".bak = %s, want the yaml bytes verbatim", got)
	}
}

// D41-03 follow-up (CI blocker): the backup read must never block on a
// non-regular config path. The lifecycle test starts the agent with a
// FIFO config path on purpose; before this fix, the first persist
// (AddService) hung forever in backupConfigFile — os.ReadFile opens a
// FIFO O_RDONLY and waits for a writer that never comes — and the panel
// never got its response back. The write itself runs in a goroutine
// with a timeout so a regression hangs this test, not the suite.
func TestWriteConfigFileSkipsNonRegularFile(t *testing.T) {
	originalPath := persistPath
	originalEnabled := persistEnable
	persistPath = ""
	persistEnable = false
	t.Cleanup(func() {
		persistPath = originalPath
		persistEnable = originalEnabled
	})

	dir := t.TempDir()
	path := filepath.Join(dir, "gost.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatalf("mkfifo: %v", err)
	}

	cfg := &Config{Services: []*ServiceConfig{{Name: "svc-a"}}}
	done := make(chan error, 1)
	go func() { done <- writeConfigFile(path, cfg) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("writeConfigFile over FIFO: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("writeConfigFile over FIFO did not return within 10s (backup read blocked on the FIFO)")
	}

	// The FIFO entry was replaced by a regular file holding the new
	// config, and no .bak was created — there was no previous good
	// config to preserve.
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat live file: %v", err)
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("live file mode = %v, want a regular file", fi.Mode())
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Fatalf("FIFO path produced a .bak (err=%v)", err)
	}
}
