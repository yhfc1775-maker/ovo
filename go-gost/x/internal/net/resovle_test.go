package net

import (
	"context"
	"errors"
	"net"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/core/resolver"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

func init() {
	// Resolve falls back to logger.Default(); the test binary sets
	// none, so install the no-op default other x tests use.
	corelogger.SetDefault(xlogger.Nop())
}

// stubResolver answers every lookup with a fixed IP. It stands in for a
// real nameserver resolver in tests that must not touch the network.
type stubResolver struct {
	ip net.IP
}

func (s *stubResolver) Resolve(ctx context.Context, network, host string, opts ...resolver.Option) ([]net.IP, error) {
	return []net.IP{s.ip}, nil
}

// P2-1: a hop whose resolver was unregistered after the hop was built
// holds a dead wrapper: resolverWrapper.Resolve returns
// resolver.ErrInvalid. xnet.Resolve must fail closed on that error —
// returning the unresolved hostname lets the TCP dialer fall back to
// system DNS, silently bypassing the configured resolver.
func TestResolveDeadResolverFailsClosed(t *testing.T) {
	ctx := context.Background()
	const name = "p21-dead-resolver"

	if err := registry.ResolverRegistry().Register(name, &stubResolver{ip: net.ParseIP("203.0.113.7")}); err != nil {
		t.Fatalf("register stub resolver: %v", err)
	}
	defer registry.ResolverRegistry().Unregister(name)

	// The wrapper the hop holds: a name-keyed lazy lookup, the same
	// object ParseHop stores in the node options.
	wrapper := registry.ResolverRegistry().Get(name)

	// Control 1: while the resolver is alive the wrapper resolves.
	addr, err := Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, nil)
	if err != nil {
		t.Fatalf("live wrapper must resolve, got error: %v", err)
	}
	if addr != "203.0.113.7:80" {
		t.Fatalf("live wrapper must resolve to 203.0.113.7:80, got %q", addr)
	}

	// The resolver is deleted at runtime; the hop keeps the wrapper.
	registry.ResolverRegistry().Unregister(name)

	addr, err = Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, nil)
	if err == nil {
		t.Fatalf("dead wrapper must fail, got addr %q with nil error (fail-open: dialer would use system DNS)", addr)
	}
	if !errors.Is(err, resolver.ErrInvalid) {
		t.Fatalf("dead wrapper error must wrap resolver.ErrInvalid, got: %v", err)
	}
	if addr != "" {
		t.Fatalf("dead wrapper must not return the unresolved hostname, got %q", addr)
	}
	if addr == "www.example.test:80" {
		t.Fatal("fail-open: unresolved hostname returned as if no resolver was configured")
	}
}

// countingResolver records whether it was consulted. It proves an IP
// literal never reaches the resolver: it returns a fixed IP for any
// lookup, or err when set.
type countingResolver struct {
	calls int
	err   error
}

func (c *countingResolver) Resolve(ctx context.Context, network, host string, opts ...resolver.Option) ([]net.IP, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	return []net.IP{net.ParseIP("198.51.100.9")}, nil
}

// R4-P3-02: a dead resolver must not block dialing a node addressed by
// an IP literal — literals need no DNS resolution, so they bypass the
// resolver entirely. A domain on the same dead hop still fails closed.
func TestResolveDeadResolverIPLiteralBypasses(t *testing.T) {
	ctx := context.Background()
	const name = "r4p3-dead-resolver"

	if err := registry.ResolverRegistry().Register(name, &stubResolver{ip: net.ParseIP("203.0.113.7")}); err != nil {
		t.Fatalf("register stub resolver: %v", err)
	}
	defer registry.ResolverRegistry().Unregister(name)

	wrapper := registry.ResolverRegistry().Get(name)

	// The resolver is deleted at runtime; the hop keeps the wrapper.
	registry.ResolverRegistry().Unregister(name)

	for _, addr := range []string{"203.0.113.5:443", "[2001:db8::1]:443"} {
		got, err := Resolve(ctx, "tcp", addr, wrapper, nil, nil)
		if err != nil {
			t.Fatalf("dead resolver must not block IP literal %q, got error: %v", addr, err)
		}
		if got != addr {
			t.Fatalf("IP literal %q must be returned untouched, got %q", addr, got)
		}
	}

	// Same dead hop, domain name: still fails closed (P2-1).
	got, err := Resolve(ctx, "tcp", "www.example.test:80", wrapper, nil, nil)
	if err == nil {
		t.Fatalf("dead resolver must fail closed for a domain, got addr %q with nil error", got)
	}
	if !errors.Is(err, resolver.ErrInvalid) {
		t.Fatalf("dead resolver error must wrap resolver.ErrInvalid, got: %v", err)
	}
	if got != "" {
		t.Fatalf("dead resolver must not return the unresolved hostname, got %q", got)
	}
}

// R4-P3-02: a live resolver is never consulted for an IP literal — the
// literal is returned untouched even if the resolver would fail. A
// domain still goes through the resolver as before.
func TestResolveLiveResolverIPLiteralBypasses(t *testing.T) {
	ctx := context.Background()
	r := &countingResolver{err: errors.New("resolver must not be called for IP literals")}

	addr, err := Resolve(ctx, "tcp", "203.0.113.5:443", r, nil, nil)
	if err != nil {
		t.Fatalf("IP literal must not error even with a failing resolver, got: %v", err)
	}
	if addr != "203.0.113.5:443" {
		t.Fatalf("IP literal must be returned untouched, got %q", addr)
	}
	if r.calls != 0 {
		t.Fatalf("resolver must not be called for an IP literal, got %d calls", r.calls)
	}

	// A domain still goes through the (live) resolver.
	r.err = nil
	addr, err = Resolve(ctx, "tcp", "www.example.test:80", r, nil, nil)
	if err != nil {
		t.Fatalf("live resolver must resolve a domain, got error: %v", err)
	}
	if addr != "198.51.100.9:80" {
		t.Fatalf("domain must resolve via the resolver, got %q", addr)
	}
	if r.calls != 1 {
		t.Fatalf("resolver must be called exactly once for a domain, got %d calls", r.calls)
	}
}

// P2-1 (guard): a nil resolver is the legitimate "no resolver
// configured" direct case and must keep returning the address
// untouched — only a configured-but-dead resolver fails closed.
func TestResolveNilResolverStillDirect(t *testing.T) {
	addr, err := Resolve(context.Background(), "tcp", "www.example.test:80", nil, nil, nil)
	if err != nil {
		t.Fatalf("nil resolver must not error, got: %v", err)
	}
	if addr != "www.example.test:80" {
		t.Fatalf("nil resolver must return the address untouched, got %q", addr)
	}
}
