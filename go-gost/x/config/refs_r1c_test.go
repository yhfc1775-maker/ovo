package config

import (
	"strings"
	"testing"
)

// R1-C: reference scans behind the rate-limiter / forwarder-hop /
// hop-and-node-resolver delete-time refusals (C-R1-01/02/03).
func TestR1CRefsRateLimiterForwarderHopNodeResolver(t *testing.T) {
	cfg := &Config{
		Chains: []*ChainConfig{
			{Name: "chain-ref", Hops: []*HopConfig{{Name: "hop-1"}}},
			{Name: "chain-inline", Hops: []*HopConfig{{Name: "hop-1", Nodes: []*NodeConfig{{Name: "n", Addr: "127.0.0.1:1"}}}}},
			{Name: "chain-node-res", Hops: []*HopConfig{{Name: "h", Nodes: []*NodeConfig{{Name: "n", Addr: "127.0.0.1:1", Resolver: "res-3"}}}}},
			// A reference-form hop entry carrying a Resolver is
			// ignored by ParseChain (only Name is used), so it
			// does not count as a reference.
			{Name: "chain-ref-with-res", Hops: []*HopConfig{{Name: "hop-9", Resolver: "res-9"}}},
			nil,
		},
		Hops: []*HopConfig{
			{Name: "hop-res", Resolver: "res-1"},
			{Name: "hop-node-res", Nodes: []*NodeConfig{{Name: "n", Addr: "127.0.0.1:1", Resolver: "res-2"}}},
			{Name: "hop-clean"},
			nil,
		},
		Services: []*ServiceConfig{
			{Name: "svc-rl", RLimiter: "rl-1"},
			{Name: "svc-fwd-hop", Forwarder: &ForwarderConfig{Hop: "hop-1"}},
			{Name: "svc-fwd-name", Forwarder: &ForwarderConfig{Name: "hop-1"}},
			// Inline forwarder (no Hop/Name) defines its own hop
			// and does not reference the registry hop.
			{Name: "svc-fwd-inline", Forwarder: &ForwarderConfig{Nodes: []*ForwardNodeConfig{{Name: "n", Addr: "127.0.0.1:1"}}}},
			{Name: "svc-none"},
			nil,
		},
	}

	// Rate limiter: only the service naming it counts.
	if got := cfg.ServicesReferencingRateLimiter("rl-1"); strings.Join(got, ",") != "svc-rl" {
		t.Fatalf("ServicesReferencingRateLimiter(rl-1) = %v, want [svc-rl]", got)
	}
	if got := cfg.ServicesReferencingRateLimiter("rl-99"); len(got) != 0 {
		t.Fatalf("ServicesReferencingRateLimiter(rl-99) = %v, want []", got)
	}
	if err := cfg.RateLimiterDeleteRefusal("rl-1"); err == nil || !strings.Contains(err.Error(), "rl-1") || !strings.Contains(err.Error(), "svc-rl") {
		t.Fatalf("expected rate limiter refusal naming rl-1 and svc-rl, got %v", err)
	}
	if err := cfg.RateLimiterDeleteRefusal("rl-99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced rate limiter, got %v", err)
	}

	// Forwarder hop: Hop form and deprecated Name form both count;
	// the inline forwarder and the chain inline hop do not.
	if got := cfg.ServicesReferencingForwarderHop("hop-1"); strings.Join(got, ",") != "svc-fwd-hop,svc-fwd-name" {
		t.Fatalf("ServicesReferencingForwarderHop(hop-1) = %v, want [svc-fwd-hop svc-fwd-name]", got)
	}
	if got := cfg.ServicesReferencingForwarderHop("hop-99"); len(got) != 0 {
		t.Fatalf("ServicesReferencingForwarderHop(hop-99) = %v, want []", got)
	}
	// Hop refusal now names the chain referrer AND the forwarder
	// service referrers.
	if err := cfg.HopDeleteRefusal("hop-1"); err == nil ||
		!strings.Contains(err.Error(), "hop-1") ||
		!strings.Contains(err.Error(), "chain-ref") ||
		!strings.Contains(err.Error(), "svc-fwd-hop") ||
		!strings.Contains(err.Error(), "svc-fwd-name") {
		t.Fatalf("expected hop refusal naming hop-1, chain-ref, svc-fwd-hop and svc-fwd-name, got %v", err)
	}
	if err := cfg.HopDeleteRefusal("hop-99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced hop, got %v", err)
	}

	// Resolver: hop-level Resolver, node-level Resolver in a
	// top-level hop, and node-level Resolver in a chain inline hop
	// all count; a Resolver on a reference-form chain hop entry
	// does not (ParseChain ignores it).
	if got := cfg.HopsReferencingResolver("res-1"); strings.Join(got, ",") != "hop-res" {
		t.Fatalf("HopsReferencingResolver(res-1) = %v, want [hop-res]", got)
	}
	if got := cfg.HopsReferencingResolver("res-2"); strings.Join(got, ",") != "hop-node-res" {
		t.Fatalf("HopsReferencingResolver(res-2) = %v, want [hop-node-res]", got)
	}
	if got := cfg.ChainsReferencingResolver("res-3"); strings.Join(got, ",") != "chain-node-res" {
		t.Fatalf("ChainsReferencingResolver(res-3) = %v, want [chain-node-res]", got)
	}
	if got := cfg.ChainsReferencingResolver("res-9"); len(got) != 0 {
		t.Fatalf("ChainsReferencingResolver(res-9) = %v, want []", got)
	}
	if got := cfg.HopsReferencingResolver("res-99"); len(got) != 0 {
		t.Fatalf("HopsReferencingResolver(res-99) = %v, want []", got)
	}
	if err := cfg.ResolverDeleteRefusal("res-1"); err == nil || !strings.Contains(err.Error(), "res-1") || !strings.Contains(err.Error(), "hop-res") {
		t.Fatalf("expected resolver refusal naming res-1 and hop-res, got %v", err)
	}
	if err := cfg.ResolverDeleteRefusal("res-3"); err == nil || !strings.Contains(err.Error(), "res-3") || !strings.Contains(err.Error(), "chain-node-res") {
		t.Fatalf("expected resolver refusal naming res-3 and chain-node-res, got %v", err)
	}
	if err := cfg.ResolverDeleteRefusal("res-99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced resolver, got %v", err)
	}

	var nilCfg *Config
	if err := nilCfg.RateLimiterDeleteRefusal("rl-1"); err != nil {
		t.Fatalf("expected nil config to be safe (rate limiter), got %v", err)
	}
	if got := nilCfg.ServicesReferencingForwarderHop("hop-1"); len(got) != 0 {
		t.Fatalf("expected nil config to be safe (forwarder hop), got %v", got)
	}
	if got := nilCfg.HopsReferencingResolver("res-1"); len(got) != 0 {
		t.Fatalf("expected nil config to be safe (hop resolver), got %v", got)
	}
	if got := nilCfg.ChainsReferencingResolver("res-1"); len(got) != 0 {
		t.Fatalf("expected nil config to be safe (chain resolver), got %v", got)
	}
}
