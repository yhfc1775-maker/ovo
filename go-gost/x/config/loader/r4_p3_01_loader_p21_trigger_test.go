// R4-P3-01: loader-level test pinning the complete P2-1 trigger
// config end to end. The chain is:
//
//	r4-bad-chain fails to parse (references a missing hop)
//	  -> C-R2-01 re-check unregisters r4-res, whose nameserver
//	     dials through r4-bad-chain, and logs it loudly
//	  -> r4-hop survives: it parsed while r4-res was still
//	     registered, so its node holds the name-keyed wrapper
//	     for r4-res, which is now dead
//	  -> r4-svc loads through r4-chain -> r4-hop (load must NOT
//	     fail: the fail-closed happens at dial time, not load time)
//	  -> dialing through r4-hop must fail closed: xnet.Resolve
//	     returns an error wrapping resolver.ErrInvalid and an
//	     empty address, never the unresolved hostname (which
//	     would let the dialer fall back to system DNS).
//
// The good leg (r4-good-res / r4-good-hop / r4-good-chain /
// r4-good-svc) proves the same Load leaves a healthy chain's
// resolver resolving normally. Each link is asserted separately so
// a failure names which link broke, not just that the chain broke.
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
	xnet "github.com/go-gost/x/internal/net"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"

	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	_ "github.com/go-gost/x/handler/auto"
	_ "github.com/go-gost/x/handler/forward/local"
	_ "github.com/go-gost/x/listener/tcp"
)

// r4StubDNSServer starts a TCP stub DNS server answering every A
// query with ip (same shape as the P3-3 stub: this sandbox rejects
// sendto on an unconnected UDP socket, so the stub serves TCP).
func r4StubDNSServer(t *testing.T, ip string) (nsAddr string, shutdown func()) {
	t.Helper()
	mux := dns.NewServeMux()
	mux.HandleFunc(".", func(w dns.ResponseWriter, r *dns.Msg) {
		m := new(dns.Msg)
		m.SetReply(r)
		for _, q := range r.Question {
			if q.Qtype == dns.TypeA {
				m.Answer = append(m.Answer, &dns.A{
					Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 60},
					A:   net.ParseIP(ip),
				})
			}
		}
		_ = w.WriteMsg(m)
	})
	started := make(chan string, 1)
	srv := &dns.Server{Addr: "127.0.0.1:0", Net: "tcp", Handler: mux}
	srv.NotifyStartedFunc = func() { started <- srv.Listener.Addr().String() }
	go func() { _ = srv.ListenAndServe() }()
	select {
	case nsAddr = <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stub DNS server did not start")
	}
	return nsAddr, func() { _ = srv.Shutdown() }
}

func TestR4P301LoaderP21TriggerConfigFailsClosed(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		for _, name := range []string{"r4-svc", "r4-good-svc"} {
			if svc := registry.ServiceRegistry().Get(name); svc != nil {
				svc.Close()
			}
			registry.ServiceRegistry().Unregister(name)
		}
		for _, name := range []string{"r4-bad-chain", "r4-chain", "r4-good-chain"} {
			registry.ChainRegistry().Unregister(name)
		}
		for _, name := range []string{"r4-hop", "r4-good-hop"} {
			registry.HopRegistry().Unregister(name)
		}
		for _, name := range []string{"r4-res", "r4-good-res"} {
			registry.ResolverRegistry().Unregister(name)
		}
	}()

	nsAddr, shutdownDNS := r4StubDNSServer(t, "203.0.113.9")
	defer shutdownDNS()

	logFile := filepath.Join(t.TempDir(), "gost.log")
	badNode := p32RelayNode("node")
	badNode.Resolver = "r4-res"
	goodNode := p32RelayNode("node")
	goodNode.Resolver = "r4-good-res"
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Resolvers: []*config.ResolverConfig{
			// Doomed: its nameserver dials through r4-bad-chain,
			// which fails to parse below. The loader pre-seeds
			// chain names, so this parses fine here — the kill
			// happens in the C-R2-01 re-check after the chain
			// section, which is exactly the P2-1 trigger.
			{Name: "r4-res", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "r4-bad-chain"}}},
			{Name: "r4-good-res", Nameservers: []*config.NameserverConfig{{Addr: "tcp://" + nsAddr}}},
		},
		Hops: []*config.HopConfig{
			{Name: "r4-hop", Nodes: []*config.NodeConfig{badNode}},
			{Name: "r4-good-hop", Nodes: []*config.NodeConfig{goodNode}},
		},
		Chains: []*config.ChainConfig{
			{Name: "r4-bad-chain", Hops: []*config.HopConfig{{Name: "r4-missing-hop"}}},
			{Name: "r4-chain", Hops: []*config.HopConfig{{Name: "r4-hop"}}},
			{Name: "r4-good-chain", Hops: []*config.HopConfig{{Name: "r4-good-hop"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "r4-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "r4-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "r4-good-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "r4-good-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}

	// Link 1: Load itself succeeds — the bad chain and the doomed
	// resolver are skipped loudly, piece by piece, not fatal.
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with the full P2-1 trigger config must succeed (skip loudly), got: %v", err)
	}

	// Link 2: the chain failed to parse and was not loaded.
	if registry.ChainRegistry().IsRegistered("r4-bad-chain") {
		t.Fatal("r4-bad-chain referencing a missing hop must have been skipped")
	}

	// Link 3: the C-R2-01 re-check unregistered the resolver whose
	// nameserver chain was skipped, and named it in the log.
	if registry.ResolverRegistry().IsRegistered("r4-res") {
		t.Fatal("r4-res whose nameserver chain r4-bad-chain failed to parse must have been unregistered by the loader re-check")
	}

	// Link 4: the hop that references the killed resolver survives
	// (it parsed while the resolver was alive) — this is the
	// surviving-hop half of the trigger.
	if !registry.HopRegistry().IsRegistered("r4-hop") {
		t.Fatal("r4-hop must still be registered: it parsed while r4-res was alive")
	}
	if !registry.ChainRegistry().IsRegistered("r4-chain") {
		t.Fatal("r4-chain through the surviving hop must still be registered")
	}

	// Link 5: the service through the surviving hop loads — the
	// fail-closed must happen at dial time, not at load time.
	if registry.ServiceRegistry().Get("r4-svc") == nil {
		t.Fatal("r4-svc through the surviving hop must still be loaded (fail-closed is a dial-time property)")
	}

	// Link 6: the good leg is untouched by the same Load.
	if !registry.ResolverRegistry().IsRegistered("r4-good-res") {
		t.Fatal("r4-good-res must still be registered")
	}
	if !registry.HopRegistry().IsRegistered("r4-good-hop") {
		t.Fatal("r4-good-hop must still be registered")
	}
	if !registry.ChainRegistry().IsRegistered("r4-good-chain") {
		t.Fatal("r4-good-chain must still be registered")
	}
	if registry.ServiceRegistry().Get("r4-good-svc") == nil {
		t.Fatal("r4-good-svc was not loaded")
	}

	// Link 7 (dial, dead leg): resolving through the surviving
	// hop's wrapper — the exact path a dial through r4-svc takes —
	// must fail closed: an error wrapping resolver.ErrInvalid and
	// an empty address, never the unresolved hostname (which would
	// let the dialer fall back to system DNS).
	h := registry.HopRegistry().Get("r4-hop")
	nl, ok := h.(corehop.NodeList)
	if !ok || len(nl.Nodes()) == 0 {
		t.Fatal("r4-hop must expose its nodes after Load")
	}
	wrapper := nl.Nodes()[0].Options().Resolver
	if wrapper == nil {
		t.Fatal("r4-hop node must hold a resolver wrapper after Load")
	}
	ctx := context.Background()
	addr, err := xnet.Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, xlogger.Nop())
	if err == nil {
		t.Fatalf("dial through the surviving hop with a dead resolver must fail, got addr %q with nil error (fail-open: dialer would use system DNS)", addr)
	}
	if !errors.Is(err, resolver.ErrInvalid) {
		t.Fatalf("dead-resolver dial error must wrap resolver.ErrInvalid, got: %v", err)
	}
	if addr != "" {
		t.Fatalf("dead-resolver dial must not return the unresolved hostname, got %q", addr)
	}

	// Link 8 (dial, good leg): the good chain's resolver still
	// resolves normally through the same Load.
	goodHop := registry.HopRegistry().Get("r4-good-hop")
	goodNL, ok := goodHop.(corehop.NodeList)
	if !ok || len(goodNL.Nodes()) == 0 {
		t.Fatal("r4-good-hop must expose its nodes after Load")
	}
	goodWrapper := goodNL.Nodes()[0].Options().Resolver
	if goodWrapper == nil {
		t.Fatal("r4-good-hop node must hold a resolver wrapper after Load")
	}
	addr, err = xnet.Resolve(ctx, "tcp", "www.example.test:80", goodWrapper, nil, xlogger.Nop())
	if err != nil {
		t.Fatalf("good hop resolver must resolve after Load, got: %v", err)
	}
	if addr != "203.0.113.9:80" {
		t.Fatalf("good hop resolver must resolve to 203.0.113.9:80 after Load, got %q", addr)
	}

	// Link 9: the skips were loud, naming the chain and the resolver.
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"r4-bad-chain", "r4-missing-hop", "skipping chain",
		"r4-res", "skipping resolver",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}
