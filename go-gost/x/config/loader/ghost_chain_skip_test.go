package loader_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/loader"
	_ "github.com/go-gost/x/handler/auto"
	_ "github.com/go-gost/x/listener/tcp"
	"github.com/go-gost/x/registry"
)

// D-NEW-07 leftover: a service in the on-disk config that references a
// deleted (ghost) chain must not fail the whole load at startup. Before
// this fix the D-NEW-07 fail-closed parse made loader.Load return an
// error, and program.Start returned it, leaving the agent in a fatal
// restart loop until the poisoned entry was removed by hand. The loader
// now skips just that service — loudly, at ERROR level, naming the
// service and the missing chain — and loads the rest. Any other parse
// error still fails the load.
func TestLoaderSkipsServiceWithGhostChain(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		for name, svc := range registry.ServiceRegistry().GetAll() {
			if svc != nil {
				svc.Close()
			}
			registry.ServiceRegistry().Unregister(name)
		}
	}()
	// Load replaces the default logger with the config's logger; later
	// tests overwrite it on their own Load, as in reload_test.go.
	logFile := filepath.Join(t.TempDir(), "gost.log")
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Services: []*config.ServiceConfig{
			{Name: "good-service", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "ghost-handler", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "ghost-chain-dnew07"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "ghost-listener", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp", Chain: "ghost-chain-dnew07"}},
			{Name: "ghost-group", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", ChainGroup: &config.ChainGroupConfig{Chains: []string{"ghost-chain-dnew07"}}}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with ghost-chain services must succeed, got: %v", err)
	}
	if registry.ServiceRegistry().Get("good-service") == nil {
		t.Fatal("good service was not loaded")
	}
	for _, ghost := range []string{"ghost-handler", "ghost-listener", "ghost-group"} {
		if registry.ServiceRegistry().Get(ghost) != nil {
			t.Fatalf("service %q referencing a ghost chain must have been skipped", ghost)
		}
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{"ghost-handler", "ghost-listener", "ghost-group", "ghost-chain-dnew07", "skipping service"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}

	// A parse failure that is NOT a missing chain still fails the load:
	// the skip is narrow, not a blanket swallow.
	badCfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Services: []*config.ServiceConfig{
			{Name: "bad-listener", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	if err := loader.Load(badCfg); err == nil {
		t.Fatal("non-chain parse error must still fail the load")
	}
}
