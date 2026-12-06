package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/parsing/parser"
	xlogger "github.com/go-gost/x/logger"
)

// D41-03 regression tests: a whole-file corrupt gost.json must not
// Fatal-loop the agent. Start must quarantine the file, restore from
// gost.json.bak when usable, else come up with an empty config — and
// in both degraded cases the WS reporter must still start, so the
// panel can reconnect and push a fresh config.
//
// The viper-discovery subtest runs first: it relies on the default
// Load path (no -C flag, the production launch shape), and it must
// run before any explicit -C subtest points viper's resolved config
// file elsewhere in this shared process.

type stubD4103Reporter struct{ stopped bool }

func (s *stubD4103Reporter) Stop() { s.stopped = true }

// setupD4103Globals points the parser at cfgFileArg ("" = default
// viper discovery) and restores every touched global afterwards.
func setupD4103Globals(t *testing.T, cfgFileArg string) {
	t.Helper()
	savedCfgFile, savedServices, savedNodes := cfgFile, services, nodes
	savedDebug, savedTrace := debug, trace
	savedAPI, savedMetrics, savedFormat := apiAddr, metricsAddr, outputFormat
	savedPersistPath := config.PersistPath()
	savedGlobal := config.Global()
	savedLogger := logger.Default()
	// program.Start logs through logger.Default(); main() sets it
	// before svc.Run, but a test binary has no default logger (nil),
	// so install the same logger main() uses for the test.
	logger.SetDefault(xlogger.NewLogger())
	parser.Init(parser.Args{CfgFile: cfgFileArg})
	cfgFile = cfgFileArg
	services, nodes = nil, nil
	debug, trace = false, false
	apiAddr, metricsAddr, outputFormat = "", "", ""
	t.Cleanup(func() {
		cfgFile, services, nodes = savedCfgFile, savedServices, savedNodes
		debug, trace = savedDebug, savedTrace
		apiAddr, metricsAddr, outputFormat = savedAPI, savedMetrics, savedFormat
		config.SetPersistPath(savedPersistPath)
		config.Set(savedGlobal)
		if savedLogger != nil {
			// atomic.Value cannot store nil; a nil previous
			// default just stays replaced by the test logger.
			logger.SetDefault(savedLogger)
		}
		parser.Init(parser.Args{
			CfgFile:     savedCfgFile,
			Services:    savedServices,
			Nodes:       savedNodes,
			Debug:       savedDebug,
			Trace:       savedTrace,
			ApiAddr:     savedAPI,
			MetricsAddr: savedMetrics,
		})
	})
}

func startD4103Program(t *testing.T) (*program, bool) {
	t.Helper()
	started := false
	p := &program{startReporter: func() reporter {
		started = true
		return &stubD4103Reporter{}
	}}
	if err := p.Start(); err != nil {
		t.Fatalf("program.Start: %v", err)
	}
	t.Cleanup(func() { _ = p.Stop() })
	return p, started
}

func findD4103Quarantine(t *testing.T, dir, base string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), base+".corrupt-") {
			return filepath.Join(dir, e.Name())
		}
	}
	t.Fatalf("no quarantine file for %s in %s", base, dir)
	return ""
}

func readD4103JSON(t *testing.T, path string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("%s is not valid JSON: %v (content %q)", path, err, b)
	}
	return m
}

func assertD4103DegradedUp(t *testing.T, dir, livePath string) {
	t.Helper()
	findD4103Quarantine(t, dir, "gost.json")
	if _, err := os.Stat(livePath); err != nil {
		t.Fatalf("live gost.json missing after degraded start: %v", err)
	}
	readD4103JSON(t, livePath)
	if got := len(config.Global().Services); got != 0 {
		t.Fatalf("degraded start loaded %d services, want 0", got)
	}
}

func TestProgramStartCorruptPersistedConfig(t *testing.T) {
	t.Run("viper discovery garbage no backup", func(t *testing.T) {
		if os.Getenv("D4103_VIPER_SUBPROCESS") != "1" {
			// Viper resolves its "." search path to an absolute
			// path at process start, so t.Chdir cannot redirect
			// it: relaunch this test binary with its working
			// directory set to a temp dir holding a corrupt
			// gost.json — the production launch shape (the agent
			// process starts in the install dir).
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "gost.json"), []byte("{{{ not json"), 0o644); err != nil {
				t.Fatalf("write corrupt gost.json: %v", err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatalf("os.Executable: %v", err)
			}
			cmd := exec.Command(exe,
				"-test.run", "TestProgramStartCorruptPersistedConfig/viper_discovery_garbage_no_backup",
				"-test.v", "-test.count=1")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "D4103_VIPER_SUBPROCESS=1")
			out, err := cmd.CombinedOutput()
			t.Logf("viper-discovery subprocess output:\n%s", out)
			if err != nil {
				t.Fatalf("viper-discovery subprocess failed: %v", err)
			}
			return
		}
		// Child process: its working directory is the temp dir, so
		// viper's "." search path points at the corrupt gost.json.
		dir, err := os.Getwd()
		if err != nil {
			t.Fatalf("os.Getwd: %v", err)
		}
		livePath := filepath.Join(dir, "gost.json")
		setupD4103Globals(t, "")
		_, started := startD4103Program(t)
		if !started {
			t.Fatalf("WS reporter was not started on degraded boot")
		}
		assertD4103DegradedUp(t, dir, livePath)
	})

	t.Run("explicit -C garbage with good backup", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		if err := os.WriteFile(livePath, []byte("{{{ not json"), 0o644); err != nil {
			t.Fatalf("write corrupt gost.json: %v", err)
		}
		if err := os.WriteFile(livePath+".bak", []byte(`{"log": {"level": "debug"}}`), 0o644); err != nil {
			t.Fatalf("write backup: %v", err)
		}
		setupD4103Globals(t, livePath)
		_, started := startD4103Program(t)
		if !started {
			t.Fatalf("WS reporter was not started on backup-restored boot")
		}
		findD4103Quarantine(t, dir, "gost.json")
		m := readD4103JSON(t, livePath)
		logCfg, _ := m["log"].(map[string]any)
		if logCfg["level"] != "debug" {
			t.Fatalf("live gost.json log.level = %v, want debug (backup not restored)", logCfg["level"])
		}
		if g := config.Global(); g.Log == nil || g.Log.Level != "debug" {
			t.Fatalf("running config log level = %v, want debug", g.Log)
		}
		if _, err := os.Stat(livePath + ".bak"); err != nil {
			t.Fatalf("backup file missing after restore: %v", err)
		}
		if got := config.PersistPath(); got != livePath {
			t.Fatalf("persist path = %q, want %q", got, livePath)
		}
	})

	t.Run("explicit -C garbage with corrupt backup", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		if err := os.WriteFile(livePath, []byte("{{{ not json"), 0o644); err != nil {
			t.Fatalf("write corrupt gost.json: %v", err)
		}
		if err := os.WriteFile(livePath+".bak", []byte("{{{ not json either"), 0o644); err != nil {
			t.Fatalf("write corrupt backup: %v", err)
		}
		setupD4103Globals(t, livePath)
		_, started := startD4103Program(t)
		if !started {
			t.Fatalf("WS reporter was not started on degraded boot")
		}
		assertD4103DegradedUp(t, dir, livePath)
		findD4103Quarantine(t, dir, "gost.json.bak")
	})

	t.Run("explicit -C type error no backup", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		if err := os.WriteFile(livePath, []byte(`{"services": "not-a-list"}`), 0o644); err != nil {
			t.Fatalf("write type-broken gost.json: %v", err)
		}
		setupD4103Globals(t, livePath)
		_, started := startD4103Program(t)
		if !started {
			t.Fatalf("WS reporter was not started on degraded boot")
		}
		assertD4103DegradedUp(t, dir, livePath)
	})

	t.Run("explicit -C empty file no backup", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json")
		if err := os.WriteFile(livePath, []byte{}, 0o644); err != nil {
			t.Fatalf("write empty gost.json: %v", err)
		}
		setupD4103Globals(t, livePath)
		_, started := startD4103Program(t)
		if !started {
			t.Fatalf("WS reporter was not started on degraded boot")
		}
		assertD4103DegradedUp(t, dir, livePath)
	})

	t.Run("missing file still fails", func(t *testing.T) {
		dir := t.TempDir()
		livePath := filepath.Join(dir, "gost.json") // does not exist
		setupD4103Globals(t, livePath)
		p := &program{startReporter: func() reporter { return &stubD4103Reporter{} }}
		if err := p.Start(); err == nil {
			_ = p.Stop()
			t.Fatalf("program.Start succeeded with no config file at all, want the original error preserved")
		}
		if _, err := os.Stat(livePath); !os.IsNotExist(err) {
			t.Fatalf("missing gost.json was created by a failed start (err=%v)", err)
		}
	})
}
