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

// D41-02/D41-05: a service in the on-disk config that references a
// deleted limiter or resolver — and a chain that references a deleted
// hop — must not fail the whole load at startup. The loader skips
// just the poisoned unit, loudly at ERROR level naming the service /
// chain and the missing name, and loads the rest. Any other parse
// error still fails the load.
func TestD41LoaderSkipsServiceWithGhostLimiterResolver(t *testing.T) {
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
	logFile := filepath.Join(t.TempDir(), "gost.log")
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Chains: []*config.ChainConfig{
			{Name: "d41-ghost-chain", Hops: []*config.HopConfig{{Name: "d41-missing-hop"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "d41-good", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "d41-ghost-traffic", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}, Limiter: "d41-missing-traffic-limiter"},
			{Name: "d41-ghost-conn", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}, CLimiter: "d41-missing-conn-limiter"},
			{Name: "d41-ghost-handler", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Limiter: "d41-missing-handler-limiter"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "d41-ghost-resolver", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}, Resolver: "d41-missing-resolver"},
			{Name: "d41-ghost-chain-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "d41-ghost-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with ghost limiter/resolver/chain services must succeed, got: %v", err)
	}
	if registry.ServiceRegistry().Get("d41-good") == nil {
		t.Fatal("good service was not loaded")
	}
	for _, ghost := range []string{"d41-ghost-traffic", "d41-ghost-conn", "d41-ghost-handler", "d41-ghost-resolver", "d41-ghost-chain-svc"} {
		if registry.ServiceRegistry().Get(ghost) != nil {
			t.Fatalf("service %q referencing a deleted limiter/resolver/chain must have been skipped", ghost)
		}
	}
	if registry.ChainRegistry().IsRegistered("d41-ghost-chain") {
		t.Fatal("chain referencing a deleted hop must have been skipped")
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"d41-ghost-traffic", "d41-missing-traffic-limiter",
		"d41-ghost-conn", "d41-missing-conn-limiter",
		"d41-ghost-handler", "d41-missing-handler-limiter",
		"d41-ghost-resolver", "d41-missing-resolver",
		"d41-ghost-chain", "d41-missing-hop",
		"d41-ghost-chain-svc",
		"skipping service", "skipping chain",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}

	// A parse failure that is NOT a missing limiter/resolver/chain
	// still fails the load: the skip is narrow, not a blanket swallow.
	badCfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Services: []*config.ServiceConfig{
			{Name: "d41-bad-listener", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	if err := loader.Load(badCfg); err == nil {
		t.Fatal("non-ghost parse error must still fail the load")
	}
}
