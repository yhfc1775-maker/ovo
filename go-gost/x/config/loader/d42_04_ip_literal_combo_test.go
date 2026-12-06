// D42-04: loader-level test pinning the complete
// "loader trigger + IP-literal dial" combo chain for R4-P3-02(a).
// The chain is:
//
//	d42-bad-chain fails to parse (references a missing hop)
//	  -> C-R2-01 re-check unregisters d42-res, whose nameserver
//	     dials through d42-bad-chain, and logs it loudly
//	  -> d42-hop survives: it parsed while d42-res was still
//	     registered, so both its nodes hold the name-keyed
//	     wrapper for d42-res, which is now dead
//	  -> d42-svc loads through d42-chain -> d42-hop (load must
//	     NOT fail: the fail-closed happens at dial time)
//	  -> dialing the IP-literal node through the dead hop must
//	     still succeed: xnet.Resolve returns the literal
//	     untouched without consulting the resolver
//	     (resovle.go:36-43), and the resolved address is
//	     actually dialable
//	  -> dialing the domain node on the SAME dead hop must fail
//	     closed: xnet.Resolve returns an error wrapping
//	     resolver.ErrInvalid and an empty address, never the
//	     unresolved hostname (which would let the dialer fall
//	     back to system DNS).
//
// The three dial legs share one hop and one dead wrapper, so the
// test proves the bypass is per-address (IP literal, v4 and v6),
// not a live resolver, and the fail-closed is per-address (domain),
// not a broken hop.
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

func TestD4204LoaderTriggerIPLiteralCombo(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		if svc := registry.ServiceRegistry().Get("d42-svc"); svc != nil {
			svc.Close()
		}
		registry.ServiceRegistry().Unregister("d42-svc")
		registry.ChainRegistry().Unregister("d42-bad-chain")
		registry.ChainRegistry().Unregister("d42-chain")
		registry.HopRegistry().Unregister("d42-hop")
		registry.ResolverRegistry().Unregister("d42-res")
	}()

	// Real listener behind the IP-literal node address, so the
	// IP leg proves an actual dial, not just a resolution that
	// happens to return the literal.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for IP-literal node: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// D42B-03: a second real listener on the IPv6 loopback, so
	// the IPv6-literal leg proves an actual dial too — the
	// xnet.Resolve literal short-circuit (resovle.go:39-46) is
	// net.ParseIP-based and version-agnostic, and the loader
	// test previously covered only the IPv4 literal.
	ln6, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Fatalf("listen for IPv6-literal node: %v", err)
	}
	defer ln6.Close()
	go func() {
		for {
			c, err := ln6.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	logFile := filepath.Join(t.TempDir(), "gost.log")
	ipNode := p32RelayNode("ip-node")
	ipNode.Addr = ln.Addr().String() // IP literal: 127.0.0.1:<port>
	ipNode.Resolver = "d42-res"
	dnsNode := p32RelayNode("dns-node")
	dnsNode.Addr = "node.example.test:443" // domain: needs the resolver
	dnsNode.Resolver = "d42-res"
	ip6Node := p32RelayNode("ip6-node")
	ip6Node.Addr = ln6.Addr().String() // IPv6 literal: [::1]:<port>
	ip6Node.Resolver = "d42-res"
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Resolvers: []*config.ResolverConfig{
			// Doomed: its nameserver dials through d42-bad-chain,
			// which fails to parse below. The loader pre-seeds
			// chain names, so this parses fine here — the kill
			// happens in the C-R2-01 re-check after the chain
			// section, which is exactly the P2-1 trigger.
			{Name: "d42-res", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "d42-bad-chain"}}},
		},
		Hops: []*config.HopConfig{
			{Name: "d42-hop", Nodes: []*config.NodeConfig{ipNode, dnsNode, ip6Node}},
		},
		Chains: []*config.ChainConfig{
			{Name: "d42-bad-chain", Hops: []*config.HopConfig{{Name: "d42-missing-hop"}}},
			{Name: "d42-chain", Hops: []*config.HopConfig{{Name: "d42-hop"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "d42-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "d42-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}

	// Assertion (1): the trigger chain fails to parse, the doomed
	// resolver is unregistered by the re-check, and the hop /
	// chain / service through the surviving hop still load.
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with the full trigger config must succeed (skip loudly), got: %v", err)
	}
	if registry.ChainRegistry().IsRegistered("d42-bad-chain") {
		t.Fatal("d42-bad-chain referencing a missing hop must have been skipped")
	}
	if registry.ResolverRegistry().IsRegistered("d42-res") {
		t.Fatal("d42-res whose nameserver chain d42-bad-chain failed to parse must have been unregistered by the loader re-check")
	}
	if !registry.HopRegistry().IsRegistered("d42-hop") {
		t.Fatal("d42-hop must still be registered: it parsed while d42-res was alive")
	}
	if !registry.ChainRegistry().IsRegistered("d42-chain") {
		t.Fatal("d42-chain through the surviving hop must still be registered")
	}
	if registry.ServiceRegistry().Get("d42-svc") == nil {
		t.Fatal("d42-svc through the surviving hop must still be loaded (fail-closed is a dial-time property)")
	}

	h := registry.HopRegistry().Get("d42-hop")
	nl, ok := h.(corehop.NodeList)
	if !ok || len(nl.Nodes()) != 3 {
		t.Fatalf("d42-hop must expose exactly its three nodes after Load, got ok=%v n=%d", ok, len(nl.Nodes()))
	}
	nodes := nl.Nodes()
	ipWrapper := nodes[0].Options().Resolver
	dnsWrapper := nodes[1].Options().Resolver
	ip6Wrapper := nodes[2].Options().Resolver
	if ipWrapper == nil {
		t.Fatal("d42-hop IP-literal node must hold a resolver wrapper after Load")
	}
	if dnsWrapper == nil {
		t.Fatal("d42-hop domain node must hold a resolver wrapper after Load")
	}
	if ip6Wrapper == nil {
		t.Fatal("d42-hop IPv6-literal node must hold a resolver wrapper after Load")
	}
	if nodes[0].Addr != ln.Addr().String() {
		t.Fatalf("IP-literal node must keep its configured address, got %q want %q", nodes[0].Addr, ln.Addr().String())
	}
	if nodes[1].Addr != "node.example.test:443" {
		t.Fatalf("domain node must keep its configured address, got %q", nodes[1].Addr)
	}
	if nodes[2].Addr != ln6.Addr().String() {
		t.Fatalf("IPv6-literal node must keep its configured address, got %q want %q", nodes[2].Addr, ln6.Addr().String())
	}

	ctx := context.Background()

	// Assertion (2): the hop's resolver really is dead — dialing
	// the domain node through it must fail closed. This leg runs
	// first so the IP leg below cannot be explained away by a
	// resolver that secretly survived.
	addr, err := xnet.Resolve(ctx, "tcp", nodes[1].Addr, dnsWrapper, nil, xlogger.Nop())
	if err == nil {
		t.Fatalf("dial of the domain node through the dead hop must fail, got addr %q with nil error (fail-open: dialer would use system DNS)", addr)
	}
	if !errors.Is(err, resolver.ErrInvalid) {
		t.Fatalf("dead-resolver dial error must wrap resolver.ErrInvalid, got: %v", err)
	}
	if addr != "" {
		t.Fatalf("dead-resolver dial must not return the unresolved hostname, got %q", addr)
	}

	// Assertion (3): the IP-literal node on the SAME dead hop
	// dials fine — the literal bypasses the dead resolver
	// entirely (resovle.go:36-43), and the resolved address is
	// a real, dialable endpoint.
	addr, err = xnet.Resolve(ctx, "tcp", nodes[0].Addr, ipWrapper, nil, xlogger.Nop())
	if err != nil {
		t.Fatalf("dial of the IP-literal node through the dead hop must succeed, got: %v", err)
	}
	if addr != ln.Addr().String() {
		t.Fatalf("IP-literal dial must return the literal untouched, got %q want %q", addr, ln.Addr().String())
	}
	dialCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(dialCtx, "tcp", addr)
	if err != nil {
		t.Fatalf("dial of the resolved IP-literal address %q must connect, got: %v", addr, err)
	}
	_ = conn.Close()

	// Assertion (3b) — D42B-03: the IPv6-literal node on the SAME
	// dead hop dials fine too. net.ParseIP accepts the ::1
	// literal, so the same short-circuit returns it untouched
	// without consulting the dead resolver, and the resolved
	// address is a real, dialable endpoint.
	addr, err = xnet.Resolve(ctx, "tcp", nodes[2].Addr, ip6Wrapper, nil, xlogger.Nop())
	if err != nil {
		t.Fatalf("dial of the IPv6-literal node through the dead hop must succeed, got: %v", err)
	}
	if addr != ln6.Addr().String() {
		t.Fatalf("IPv6-literal dial must return the literal untouched, got %q want %q", addr, ln6.Addr().String())
	}
	dialCtx6, cancel6 := context.WithTimeout(ctx, 2*time.Second)
	defer cancel6()
	conn6, err := (&net.Dialer{}).DialContext(dialCtx6, "tcp", addr)
	if err != nil {
		t.Fatalf("dial of the resolved IPv6-literal address %q must connect, got: %v", addr, err)
	}
	_ = conn6.Close()

	// Assertion (4): the skips were loud, naming the chain and
	// the resolver.
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"d42-bad-chain", "d42-missing-hop", "skipping chain",
		"d42-res", "skipping resolver",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}
