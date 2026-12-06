package loader_test

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"

	corehop "github.com/go-gost/core/hop"
	"github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/loader"
	hop_parser "github.com/go-gost/x/config/parsing/hop"
	xnet "github.com/go-gost/x/internal/net"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"

	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	_ "github.com/go-gost/x/handler/auto"
	_ "github.com/go-gost/x/handler/forward/local"
	_ "github.com/go-gost/x/listener/tcp"
)

// p32StubResolver answers every lookup with a fixed IP. It stands in
// for a real nameserver resolver in tests that must not touch the
// network.
type p32StubResolver struct {
	ip net.IP
}

func (s *p32StubResolver) Resolve(ctx context.Context, network, host string, opts ...resolver.Option) ([]net.IP, error) {
	return []net.IP{s.ip}, nil
}

func p32RelayNode(name string) *config.NodeConfig {
	return &config.NodeConfig{
		Name:      name,
		Addr:      "127.0.0.1:1",
		Connector: &config.ConnectorConfig{Type: "relay"},
		Dialer:    &config.DialerConfig{Type: "tcp"},
	}
}

// P3-2 (hop leg): a hop parsed while its resolver is alive holds the
// name-keyed wrapper; once the resolver is unregistered at runtime
// the wrapper is dead, and resolving a domain through the hop must
// fail — not fall back to system DNS.
func TestP32HopDeadResolverFailsResolve(t *testing.T) {
	const resName = "p32-res"
	if err := registry.ResolverRegistry().Register(resName, &p32StubResolver{ip: net.ParseIP("203.0.113.7")}); err != nil {
		t.Fatalf("register stub resolver: %v", err)
	}
	defer registry.ResolverRegistry().Unregister(resName)

	node := p32RelayNode("node")
	node.Resolver = resName
	h, err := hop_parser.ParseHop(&config.HopConfig{Name: "p32-hop", Nodes: []*config.NodeConfig{node}}, xlogger.Nop())
	if err != nil {
		t.Fatalf("ParseHop with live resolver must succeed, got: %v", err)
	}
	nl, ok := h.(corehop.NodeList)
	if !ok || len(nl.Nodes()) == 0 {
		t.Fatal("parsed hop must expose its nodes")
	}
	// The wrapper the hop itself holds.
	wrapper := nl.Nodes()[0].Options().Resolver
	if wrapper == nil {
		t.Fatal("hop node must hold a resolver wrapper")
	}

	ctx := context.Background()
	addr, err := xnet.Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, xlogger.Nop())
	if err != nil {
		t.Fatalf("live hop resolver must resolve, got: %v", err)
	}
	if addr != "203.0.113.7:80" {
		t.Fatalf("live hop resolver must resolve to 203.0.113.7:80, got %q", addr)
	}

	// The resolver is deleted at runtime; the hop keeps the wrapper.
	registry.ResolverRegistry().Unregister(resName)

	addr, err = xnet.Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, xlogger.Nop())
	if err == nil {
		t.Fatalf("hop with dead resolver must fail, got addr %q with nil error (fail-open: dialer would use system DNS)", addr)
	}
	if !errors.Is(err, resolver.ErrInvalid) {
		t.Fatalf("hop dead-resolver error must wrap resolver.ErrInvalid, got: %v", err)
	}
	if addr != "" {
		t.Fatalf("hop with dead resolver must not return the unresolved hostname, got %q", addr)
	}
}

// P3-2 (service leg): the skip follows the reference chain — a
// service naming a chain that names a hop whose node names a dead
// resolver is skipped at load, while an unrelated good service
// still loads. (The named-hop leg was the gap in the R1-C loader
// test: its ghost service went through an inline-hop chain, not
// through a named hop.)
func TestP32ServiceSkippedWhenNamedHopResolverDead(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		for _, name := range []string{"p32-svc", "p32-good"} {
			if svc := registry.ServiceRegistry().Get(name); svc != nil {
				svc.Close()
			}
			registry.ServiceRegistry().Unregister(name)
		}
		registry.ChainRegistry().Unregister("p32-chain")
		registry.HopRegistry().Unregister("p32-hop")
	}()
	logFile := filepath.Join(t.TempDir(), "gost.log")
	node := p32RelayNode("node")
	node.Resolver = "p32-missing-resolver"
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Hops: []*config.HopConfig{
			{Name: "p32-hop", Nodes: []*config.NodeConfig{node}},
		},
		Chains: []*config.ChainConfig{
			{Name: "p32-chain", Hops: []*config.HopConfig{{Name: "p32-hop"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "p32-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "p32-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "p32-good", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with a dead-resolver hop must succeed (skip loudly), got: %v", err)
	}
	if registry.HopRegistry().IsRegistered("p32-hop") {
		t.Fatal("hop whose node references a dead resolver must have been skipped")
	}
	if registry.ChainRegistry().IsRegistered("p32-chain") {
		t.Fatal("chain referencing a skipped hop must have been skipped")
	}
	if registry.ServiceRegistry().Get("p32-svc") != nil {
		t.Fatal("service referencing a skipped chain must have been skipped")
	}
	if registry.ServiceRegistry().Get("p32-good") == nil {
		t.Fatal("good service was not loaded")
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"p32-hop", "p32-missing-resolver",
		"p32-chain", "p32-svc",
		"skipping hop", "skipping chain", "skipping service",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}

// P3-3: the reaudit-2 reload stale-chain suspicion, disproved there,
// pinned as a test — after loading the same config twice, the hop's
// resolver wrapper must still resolve through the live resolver
// (not a stale/dead wrapper left over from the first load). The
// nameserver is a stub DNS server in this test answering A queries
// with 203.0.113.9, so the assertion is a positive resolution, not
// just "not ErrInvalid".
func TestP33DoubleLoadKeepsResolverWrapperValid(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		if svc := registry.ServiceRegistry().Get("p33-svc"); svc != nil {
			svc.Close()
		}
		registry.ServiceRegistry().Unregister("p33-svc")
		registry.ChainRegistry().Unregister("p33-chain")
		registry.HopRegistry().Unregister("p33-hop")
		registry.ResolverRegistry().Unregister("p33-res")
	}()

	// Stub DNS server answering A queries with 203.0.113.9. TCP,
	// not UDP: this sandbox rejects sendto on an unconnected UDP
	// socket (EPERM), so a UDP stub can receive but never reply;
	// the resolver supports tcp:// nameservers, and TCP loopback
	// works here.
	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		for _, q := range r.Question {
			if q.Qtype == dns.TypeA {
				m.Answer = append(m.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.ParseIP("203.0.113.9"),
				})
			}
		}
		_ = w.WriteMsg(m)
	})
	started := make(chan string, 1)
	srv := &dns.Server{Addr: "127.0.0.1:0", Net: "tcp", Handler: mux}
	srv.NotifyStartedFunc = func() { started <- srv.Listener.Addr().String() }
	go func() { _ = srv.ListenAndServe() }()
	var nsAddr string
	select {
	case nsAddr = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stub DNS server did not start")
	}
	defer func() { _ = srv.Shutdown() }()

	node := p32RelayNode("node")
	node.Resolver = "p33-res"
	cfg := &config.Config{
		Log: &config.LogConfig{Output: filepath.Join(t.TempDir(), "gost.log"), Format: "text"},
		Resolvers: []*config.ResolverConfig{
			{Name: "p33-res", Nameservers: []*config.NameserverConfig{{Addr: "tcp://" + nsAddr}}},
		},
		Hops: []*config.HopConfig{
			{Name: "p33-hop", Nodes: []*config.NodeConfig{node}},
		},
		Chains: []*config.ChainConfig{
			{Name: "p33-chain", Hops: []*config.HopConfig{{Name: "p33-hop"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "p33-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "p33-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}, Resolver: "p33-res"},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("first Load must succeed, got: %v", err)
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("second Load must succeed, got: %v", err)
	}
	if !registry.ResolverRegistry().IsRegistered("p33-res") {
		t.Fatal("resolver must still be registered after double Load")
	}
	if !registry.HopRegistry().IsRegistered("p33-hop") {
		t.Fatal("hop must still be registered after double Load")
	}
	if !registry.ChainRegistry().IsRegistered("p33-chain") {
		t.Fatal("chain must still be registered after double Load")
	}
	if registry.ServiceRegistry().Get("p33-svc") == nil {
		t.Fatal("service must still be registered after double Load")
	}

	h := registry.HopRegistry().Get("p33-hop")
	nl, ok := h.(corehop.NodeList)
	if !ok || len(nl.Nodes()) == 0 {
		t.Fatal("hop must expose its nodes after double Load")
	}
	wrapper := nl.Nodes()[0].Options().Resolver
	if wrapper == nil {
		t.Fatal("hop node must hold a resolver wrapper after double Load")
	}
	ctx := context.Background()
	ips, err := wrapper.Resolve(ctx, "ip", "www.example.test")
	if err != nil {
		t.Fatalf("hop wrapper must resolve after double Load, got: %v", err)
	}
	if len(ips) == 0 || ips[0].String() != "203.0.113.9" {
		t.Fatalf("hop wrapper must resolve www.example.test to 203.0.113.9 after double Load, got %v", ips)
	}
	addr, err := xnet.Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, xlogger.Nop())
	if err != nil {
		t.Fatalf("xnet.Resolve through hop wrapper must succeed after double Load, got: %v", err)
	}
	if addr != "203.0.113.9:80" {
		t.Fatalf("xnet.Resolve through hop wrapper must return 203.0.113.9:80 after double Load, got %q", addr)
	}
}
