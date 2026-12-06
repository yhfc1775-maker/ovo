// D42-01 (load path): a chain whose hops array holds a JSON null
// (the on-disk form of chains[].hops[] containing null) must not
// fail loader.Load. Before the fix ParseChain returned a bare error
// for the nil hop, the loader recognised neither HopNotFoundError
// nor ResolverNotFoundError, so it returned the error, Load failed,
// main Fatal'd, and systemd restarted the agent into the same
// failure — panel unreachable, all forwarding stopped.
//
// Fixed behaviour: the nil hop is skipped loudly inside ParseChain
// (Warnf naming the hop index and the chain name), the chain loads
// with its remaining hops, the good service loads, and Load returns
// no error.
package loader_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/loader"
	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	_ "github.com/go-gost/x/handler/auto"
	_ "github.com/go-gost/x/listener/tcp"
	"github.com/go-gost/x/registry"
)

func TestD4201LoaderLoadChainWithNilHop(t *testing.T) {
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
		registry.ChainRegistry().Unregister("d42-01-chain")
	}()
	logFile := filepath.Join(t.TempDir(), "gost.log")
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Chains: []*config.ChainConfig{{
			Name: "d42-01-chain",
			Hops: []*config.HopConfig{
				{
					Name: "hop-a",
					Nodes: []*config.NodeConfig{{
						Name:      "node",
						Addr:      "127.0.0.1:1",
						Connector: &config.ConnectorConfig{Type: "relay"},
						Dialer:    &config.DialerConfig{Type: "tcp"},
					}},
				},
				nil,
				{
					Name: "hop-b",
					Nodes: []*config.NodeConfig{{
						Name:      "node",
						Addr:      "127.0.0.1:1",
						Connector: &config.ConnectorConfig{Type: "relay"},
						Dialer:    &config.DialerConfig{Type: "tcp"},
					}},
				},
			},
		}},
		Services: []*config.ServiceConfig{
			{Name: "d42-01-good", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with a nil hop in a chain must succeed, got: %v", err)
	}
	// The chain loads with its good hops (the nil hop is skipped,
	// not the chain), and the good service loads alongside it.
	if !registry.ChainRegistry().IsRegistered("d42-01-chain") {
		t.Fatal("chain with a nil hop was not registered after Load; want it loaded with the nil hop skipped")
	}
	if registry.ServiceRegistry().Get("d42-01-good") == nil {
		t.Fatal("good service was not loaded")
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{"skipping nil hop", "index 1", "d42-01-chain"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}
