package resolver

import (
	"errors"
	"testing"

	xchain "github.com/go-gost/x/chain"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/registry"
)

// R1-C (C-R1-04): a resolver whose nameserver dials through a chain
// which is not registered must fail to parse (naming it) instead of
// keeping a resolver whose nameserver dials fail on every lookup.
// A nameserver without a chain still dials direct, as before.

func TestR1CParseResolverMissingChainFails(t *testing.T) {
	cfg := &config.ResolverConfig{
		Name: "r1c-resolver",
		Nameservers: []*config.NameserverConfig{{
			Addr:  "127.0.0.1:53",
			Chain: "r1c-missing-chain",
		}},
	}
	r, err := ParseResolver(cfg)
	if err == nil {
		t.Fatalf("ParseResolver with missing nameserver chain returned r=%v, err=nil; want fail-closed error", r)
	}
	if r != nil {
		t.Fatalf("ParseResolver returned a resolver alongside the error: %v", r)
	}
	var notFound *ChainNotFoundError
	if !errors.As(err, &notFound) || notFound.Chain != "r1c-missing-chain" {
		t.Fatalf("expected *ChainNotFoundError naming r1c-missing-chain, got %T %v", err, err)
	}
}

func TestR1CParseResolverChainPositiveControls(t *testing.T) {
	// No chain configured: parses fine (direct dial).
	cfg := &config.ResolverConfig{
		Name: "r1c-resolver-nochain",
		Nameservers: []*config.NameserverConfig{{
			Addr: "127.0.0.1:53",
		}},
	}
	if r, err := ParseResolver(cfg); err != nil {
		t.Fatalf("ParseResolver without nameserver chain must succeed: %v", err)
	} else if r == nil {
		t.Fatal("ParseResolver without nameserver chain returned nil resolver")
	}

	// A registered chain parses fine.
	const live = "r1c-live-chain"
	registry.ChainRegistry().Unregister(live)
	defer registry.ChainRegistry().Unregister(live)
	if err := registry.ChainRegistry().Register(live, xchain.NewChain(live)); err != nil {
		t.Fatalf("register live chain: %v", err)
	}
	cfg = &config.ResolverConfig{
		Name: "r1c-resolver-live",
		Nameservers: []*config.NameserverConfig{{
			Addr:  "127.0.0.1:53",
			Chain: live,
		}},
	}
	if r, err := ParseResolver(cfg); err != nil {
		t.Fatalf("ParseResolver with registered nameserver chain must succeed: %v", err)
	} else if r == nil {
		t.Fatal("ParseResolver with registered nameserver chain returned nil resolver")
	}
}
