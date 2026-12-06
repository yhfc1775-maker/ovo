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
	_ "github.com/go-gost/x/handler/forward/local"
	_ "github.com/go-gost/x/listener/tcp"
	"github.com/go-gost/x/registry"
)

// R1-C: ghost references in every lane must not fail the whole load
// at startup. The loader skips just the poisoned unit, loudly at
// ERROR level naming the unit and the missing name, and loads the
// rest: a service naming a deleted rate limiter (C-R1-01) or a
// deleted forwarder hop (C-R1-02), a hop/chain whose node names a
// deleted resolver (C-R1-03), and a resolver whose nameserver names
// a deleted chain (C-R1-04).
func TestR1CLoaderSkipsGhostRateLimiterForwarderHopNodeResolverChain(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		for _, name := range []string{"r1c-good", "r1c-ghost-rl", "r1c-ghost-fwd", "r1c-ghost-chain-svc"} {
			if svc := registry.ServiceRegistry().Get(name); svc != nil {
				svc.Close()
			}
			registry.ServiceRegistry().Unregister(name)
		}
		for _, name := range []string{"r1c-live-chain", "r1c-ghost-node-resolver", "r1c-chain-ref-ghost-hop"} {
			registry.ChainRegistry().Unregister(name)
		}
		for _, name := range []string{"hop-ghost-resolver", "hop-good"} {
			registry.HopRegistry().Unregister(name)
		}
		for _, name := range []string{"res-ghost-chain", "res-live-chain", "res-good"} {
			registry.ResolverRegistry().Unregister(name)
		}
	}()
	logFile := filepath.Join(t.TempDir(), "gost.log")
	relayNode := func(name string) *config.NodeConfig {
		return &config.NodeConfig{
			Name:      name,
			Addr:      "127.0.0.1:1",
			Connector: &config.ConnectorConfig{Type: "relay"},
			Dialer:    &config.DialerConfig{Type: "tcp"},
		}
	}
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Resolvers: []*config.ResolverConfig{
			{Name: "res-ghost-chain", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "r1c-missing-chain"}}},
			{Name: "res-live-chain", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "r1c-live-chain"}}},
			{Name: "res-good", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53"}}},
		},
		Hops: []*config.HopConfig{
			{Name: "hop-ghost-resolver", Nodes: []*config.NodeConfig{{
				Name: "node", Addr: "127.0.0.1:1",
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
				Resolver:  "r1c-missing-resolver",
			}}},
			{Name: "hop-good", Nodes: []*config.NodeConfig{relayNode("node")}},
		},
		Chains: []*config.ChainConfig{
			{Name: "r1c-live-chain", Hops: []*config.HopConfig{{Name: "h", Nodes: []*config.NodeConfig{relayNode("node")}}}},
			{Name: "r1c-ghost-node-resolver", Hops: []*config.HopConfig{{Name: "h", Nodes: []*config.NodeConfig{{
				Name: "node", Addr: "127.0.0.1:1",
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
				Resolver:  "r1c-missing-resolver",
			}}}}},
			{Name: "r1c-chain-ref-ghost-hop", Hops: []*config.HopConfig{{Name: "hop-ghost-resolver"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "r1c-good", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}, Resolver: "res-good"},
			{Name: "r1c-ghost-rl", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}, RLimiter: "r1c-missing-rlimiter"},
			{Name: "r1c-ghost-fwd", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "forward"}, Listener: &config.ListenerConfig{Type: "tcp"}, Forwarder: &config.ForwarderConfig{Hop: "r1c-missing-hop"}},
			{Name: "r1c-ghost-chain-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "r1c-ghost-node-resolver"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with ghost rate limiter / forwarder hop / node resolver / nameserver chain must succeed, got: %v", err)
	}
	if registry.ServiceRegistry().Get("r1c-good") == nil {
		t.Fatal("good service was not loaded")
	}
	for _, ghost := range []string{"r1c-ghost-rl", "r1c-ghost-fwd", "r1c-ghost-chain-svc"} {
		if registry.ServiceRegistry().Get(ghost) != nil {
			t.Fatalf("service %q referencing a deleted rate limiter / hop / chain must have been skipped", ghost)
		}
	}
	if registry.ChainRegistry().IsRegistered("r1c-ghost-node-resolver") {
		t.Fatal("chain whose node references a deleted resolver must have been skipped")
	}
	if registry.ChainRegistry().IsRegistered("r1c-chain-ref-ghost-hop") {
		t.Fatal("chain referencing a skipped hop must have been skipped")
	}
	if !registry.ChainRegistry().IsRegistered("r1c-live-chain") {
		t.Fatal("live chain was not loaded")
	}
	if registry.HopRegistry().IsRegistered("hop-ghost-resolver") {
		t.Fatal("hop whose node references a deleted resolver must have been skipped")
	}
	if !registry.HopRegistry().IsRegistered("hop-good") {
		t.Fatal("good hop was not loaded")
	}
	if registry.ResolverRegistry().IsRegistered("res-ghost-chain") {
		t.Fatal("resolver whose nameserver references a deleted chain must have been skipped")
	}
	if !registry.ResolverRegistry().IsRegistered("res-live-chain") {
		t.Fatal("resolver whose nameserver chain exists in the config was not loaded")
	}
	if !registry.ResolverRegistry().IsRegistered("res-good") {
		t.Fatal("good resolver was not loaded")
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"r1c-ghost-rl", "r1c-missing-rlimiter",
		"r1c-ghost-fwd", "r1c-missing-hop",
		"r1c-ghost-node-resolver", "r1c-missing-resolver",
		"hop-ghost-resolver",
		"res-ghost-chain", "r1c-missing-chain",
		"r1c-ghost-chain-svc",
		"skipping service", "skipping chain", "skipping hop", "skipping resolver",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}

// R2-C (C-R2-01): C-R1-04's leftover — a chain that is in the
// config but fails to parse (here: its hop is missing, and its
// inline hop node names a missing resolver) is skipped by the chain
// section, but the resolver that references it was already loaded
// with the seeded lazy wrapper, whose Route then returns nil: the
// resolver looks alive while every lookup fails. The loader must
// re-check resolvers after the chain section and skip, loudly, any
// resolver naming a skipped chain — while a resolver whose chain
// parsed fine keeps loading.
func TestR2CLoaderSkipsResolverReferencingFailedChain(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		for _, name := range []string{"r2-bad-chain", "r2-bad-chain-resolver", "r2-good-chain"} {
			registry.ChainRegistry().Unregister(name)
		}
		for _, name := range []string{"res-bad", "res-bad-resolver", "res-good-chain", "res-plain"} {
			registry.ResolverRegistry().Unregister(name)
		}
	}()
	logFile := filepath.Join(t.TempDir(), "gost.log")
	relayNode := func(name string) *config.NodeConfig {
		return &config.NodeConfig{
			Name:      name,
			Addr:      "127.0.0.1:1",
			Connector: &config.ConnectorConfig{Type: "relay"},
			Dialer:    &config.DialerConfig{Type: "tcp"},
		}
	}
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Resolvers: []*config.ResolverConfig{
			{Name: "res-bad", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "r2-bad-chain"}}},
			{Name: "res-bad-resolver", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "r2-bad-chain-resolver"}}},
			{Name: "res-good-chain", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "r2-good-chain"}}},
			{Name: "res-plain", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53"}}},
		},
		Chains: []*config.ChainConfig{
			// Hop "r2-missing-hop" is never defined: ParseChain fails
			// with HopNotFoundError and the loader skips this chain.
			{Name: "r2-bad-chain", Hops: []*config.HopConfig{{Name: "r2-missing-hop"}}},
			// Inline hop node names a missing resolver: ParseChain
			// fails with ResolverNotFoundError and the loader skips
			// this chain.
			{Name: "r2-bad-chain-resolver", Hops: []*config.HopConfig{{Name: "h", Nodes: []*config.NodeConfig{{
				Name: "node", Addr: "127.0.0.1:1",
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
				Resolver:  "r2-missing-resolver",
			}}}}},
			{Name: "r2-good-chain", Hops: []*config.HopConfig{{Name: "h", Nodes: []*config.NodeConfig{relayNode("node")}}}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with failed chains must succeed, got: %v", err)
	}
	if registry.ChainRegistry().IsRegistered("r2-bad-chain") {
		t.Fatal("chain referencing a missing hop must have been skipped")
	}
	if registry.ChainRegistry().IsRegistered("r2-bad-chain-resolver") {
		t.Fatal("chain whose node references a missing resolver must have been skipped")
	}
	if !registry.ChainRegistry().IsRegistered("r2-good-chain") {
		t.Fatal("good chain was not loaded")
	}
	if registry.ResolverRegistry().IsRegistered("res-bad") {
		t.Fatal("resolver whose nameserver chain failed to parse (missing hop) must have been skipped")
	}
	if registry.ResolverRegistry().IsRegistered("res-bad-resolver") {
		t.Fatal("resolver whose nameserver chain failed to parse (missing resolver) must have been skipped")
	}
	if !registry.ResolverRegistry().IsRegistered("res-good-chain") {
		t.Fatal("resolver whose nameserver chain parsed fine was not loaded (legal reference must not be killed)")
	}
	if !registry.ResolverRegistry().IsRegistered("res-plain") {
		t.Fatal("plain resolver was not loaded")
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"r2-bad-chain", "r2-missing-hop",
		"r2-bad-chain-resolver", "r2-missing-resolver",
		"res-bad", "res-bad-resolver",
		"skipping chain", "skipping resolver",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}
