package node

import (
	"context"
	"errors"
	"net"
	"testing"

	coreresolver "github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// R1-C (C-R1-03): a node that names a resolver which is not
// registered must fail to parse (naming it) instead of keeping a
// node whose lookups fail with ErrInvalid on every dial. This covers
// nodes of chain inline hops and of top-level hops (a hop-level
// Resolver is inherited by its nodes in ParseHop). No resolver
// configured at all is still the legitimate system-default case.

type r1cFakeResolver struct{}

func (r1cFakeResolver) Resolve(ctx context.Context, network, host string, opts ...coreresolver.Option) ([]net.IP, error) {
	return []net.IP{net.ParseIP("127.0.0.1")}, nil
}

func TestR1CParseNodeMissingResolverFails(t *testing.T) {
	cfg := &config.NodeConfig{
		Name:     "r1c-node",
		Addr:     "192.0.2.1:8080",
		Resolver: "r1c-missing-resolver",
	}
	node, err := ParseNode("hop1", cfg, xlogger.Nop())
	if err == nil {
		t.Fatalf("ParseNode with missing resolver returned node=%v, err=nil; want fail-closed error", node)
	}
	if node != nil {
		t.Fatalf("ParseNode returned a node alongside the error: %v", node)
	}
	var notFound *ResolverNotFoundError
	if !errors.As(err, &notFound) || notFound.Resolver != "r1c-missing-resolver" {
		t.Fatalf("expected *ResolverNotFoundError naming r1c-missing-resolver, got %T %v", err, err)
	}
}

func TestR1CParseNodeResolverPositiveControls(t *testing.T) {
	// No resolver configured: parses fine (system default).
	cfg := &config.NodeConfig{
		Name: "r1c-node-nores",
		Addr: "192.0.2.1:8080",
	}
	if node, err := ParseNode("hop1", cfg, xlogger.Nop()); err != nil {
		t.Fatalf("ParseNode without resolver must succeed: %v", err)
	} else if node == nil {
		t.Fatal("ParseNode without resolver returned nil node")
	}

	// A registered resolver parses fine.
	const live = "r1c-live-resolver"
	registry.ResolverRegistry().Unregister(live)
	defer registry.ResolverRegistry().Unregister(live)
	if err := registry.ResolverRegistry().Register(live, r1cFakeResolver{}); err != nil {
		t.Fatalf("register live resolver: %v", err)
	}
	cfg = &config.NodeConfig{
		Name:     "r1c-node-live",
		Addr:     "192.0.2.1:8080",
		Resolver: live,
	}
	if node, err := ParseNode("hop1", cfg, xlogger.Nop()); err != nil {
		t.Fatalf("ParseNode with registered resolver must succeed: %v", err)
	} else if node == nil {
		t.Fatal("ParseNode with registered resolver returned nil node")
	}
}
