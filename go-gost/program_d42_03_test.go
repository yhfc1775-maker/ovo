package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/go-gost/x/config"
)

// D42-03 regression tests: tryBackupConfig must refuse a non-regular
// .bak before reading it. The backup write side (backupConfigFile)
// already does this check (D41-03 follow-up); the recovery read side
// was still a bare os.ReadFile, and opening a FIFO O_RDONLY waits
// for a writer that never comes — recovery boot hung forever.
//
// The FIFO case runs in a goroutine with a 5s timeout so a
// regression hangs this test, not the suite (same shape as
// TestWriteConfigFileSkipsNonRegularFile in x/config). A non-regular
// .bak is not a damaged backup: it must be left in place, never
// quarantined.

func TestTryBackupConfigD4203(t *testing.T) {
	t.Run("FIFO backup returns false without blocking", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		bakPath := livePath + ".bak"
		if err := syscall.Mkfifo(bakPath, 0o600); err != nil {
			t.Fatalf("mkfifo: %v", err)
		}
		setupD4103Globals(t, livePath)

		type result struct {
			cfg *config.Config
			ok  bool
		}
		done := make(chan result, 1)
		go func() {
			cfg, ok := tryBackupConfig(livePath)
			done <- result{cfg, ok}
		}()
		select {
		case r := <-done:
			if r.ok {
				t.Fatal("tryBackupConfig over a FIFO .bak returned ok=true, want false")
			}
			if r.cfg != nil {
				t.Fatalf("tryBackupConfig over a FIFO .bak returned a config, want nil")
			}
		case <-time.After(5 * time.Second):
			t.Fatal("tryBackupConfig over a FIFO .bak did not return within 5s (recovery read blocked on the FIFO)")
		}

		// The FIFO is not a damaged backup: it stays exactly where
		// it was, not quarantined and not removed.
		fi, err := os.Stat(bakPath)
		if err != nil {
			t.Fatalf("FIFO .bak missing after tryBackupConfig: %v", err)
		}
		if fi.Mode().IsRegular() {
			t.Fatalf("FIFO .bak mode = %v, want a FIFO (was it replaced?)", fi.Mode())
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		for _, e := range entries {
			if strings.Contains(e.Name(), ".corrupt-") {
				t.Fatalf("quarantine file %s created for a FIFO .bak", e.Name())
			}
		}
	})

	t.Run("corrupt regular backup is quarantined and returns false", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		if err := os.WriteFile(livePath+".bak", []byte("{{{ not json either"), 0o644); err != nil {
			t.Fatalf("write corrupt backup: %v", err)
		}
		setupD4103Globals(t, livePath)

		if cfg, ok := tryBackupConfig(livePath); ok || cfg != nil {
			t.Fatalf("tryBackupConfig over a corrupt .bak returned ok=%v cfg=%v, want false/nil", ok, cfg)
		}
		findD4103Quarantine(t, dir, "gost.json.bak")
		if _, err := os.Stat(livePath + ".bak"); !os.IsNotExist(err) {
			t.Fatalf("corrupt .bak still in place after tryBackupConfig (err=%v)", err)
		}
	})

	t.Run("good regular backup still restores", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		if err := os.WriteFile(livePath+".bak", []byte(`{"log": {"level": "debug"}}`), 0o644); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		setupD4103Globals(t, livePath)

		cfg, ok := tryBackupConfig(livePath)
		if !ok || cfg == nil {
			t.Fatal("tryBackupConfig over a good .bak returned false/nil, want the restored config")
		}
		if cfg.Log == nil || cfg.Log.Level != "debug" {
			t.Fatalf("restored config log level = %v, want debug", cfg.Log)
		}
		if _, err := os.Stat(livePath + ".bak"); err != nil {
			t.Fatalf("good .bak missing after restore: %v", err)
		}
		// The staged parse copy is ephemeral and must be gone.
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatalf("read dir: %v", err)
		}
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), ".gost-restore-") {
				t.Fatalf("staged parse file %s left behind", e.Name())
			}
		}
	})
}
