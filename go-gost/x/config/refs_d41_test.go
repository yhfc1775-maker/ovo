package config

import (
	"strings"
	"testing"
)

// D41-06: reference scans behind the hop/resolver/hosts delete-time
// refusal.
func TestD41RefsHopResolverHosts(t *testing.T) {
	cfg := &Config{
		Chains: []*ChainConfig{
			{Name: "chain-ref", Hops: []*HopConfig{{Name: "hop-1"}}},
			{Name: "chain-inline", Hops: []*HopConfig{{Name: "hop-1", Nodes: []*NodeConfig{{Name: "n", Addr: "127.0.0.1:1"}}}}},
			{Name: "chain-other", Hops: []*HopConfig{{Name: "hop-2"}}},
			nil,
		},
		Services: []*ServiceConfig{
			{Name: "svc-res", Resolver: "res-1"},
			{Name: "svc-hosts", Hosts: "hosts-1"},
			{Name: "svc-both", Resolver: "res-1", Hosts: "hosts-2"},
			nil,
			{Name: "svc-none"},
		},
	}

	// Only the reference-form hop entry counts: the inline hop in
	// chain-inline defines its own hop under the same name and does
	// not reference the registry hop.
	if got := cfg.ChainsReferencingHop("hop-1"); strings.Join(got, ",") != "chain-ref" {
		t.Fatalf("ChainsReferencingHop(hop-1) = %v, want [chain-ref]", got)
	}
	if got := cfg.ChainsReferencingHop("hop-2"); len(got) != 1 || got[0] != "chain-other" {
		t.Fatalf("ChainsReferencingHop(hop-2) = %v, want [chain-other]", got)
	}
	if got := cfg.ChainsReferencingHop("hop-99"); len(got) != 0 {
		t.Fatalf("ChainsReferencingHop(hop-99) = %v, want []", got)
	}

	if got := cfg.ServicesReferencingResolver("res-1"); strings.Join(got, ",") != "svc-both,svc-res" {
		t.Fatalf("ServicesReferencingResolver(res-1) = %v, want [svc-both svc-res]", got)
	}
	if got := cfg.ServicesReferencingHosts("hosts-1"); len(got) != 1 || got[0] != "svc-hosts" {
		t.Fatalf("ServicesReferencingHosts(hosts-1) = %v, want [svc-hosts]", got)
	}
	if got := cfg.ServicesReferencingHosts("hosts-2"); len(got) != 1 || got[0] != "svc-both" {
		t.Fatalf("ServicesReferencingHosts(hosts-2) = %v, want [svc-both]", got)
	}

	if err := cfg.HopDeleteRefusal("hop-1"); err == nil || !strings.Contains(err.Error(), "chain-ref") {
		t.Fatalf("expected hop refusal naming chain-ref, got %v", err)
	}
	if err := cfg.HopDeleteRefusal("hop-99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced hop, got %v", err)
	}
	if err := cfg.ResolverDeleteRefusal("res-1"); err == nil || !strings.Contains(err.Error(), "svc-res") || !strings.Contains(err.Error(), "svc-both") {
		t.Fatalf("expected resolver refusal naming svc-res and svc-both, got %v", err)
	}
	if err := cfg.ResolverDeleteRefusal("res-99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced resolver, got %v", err)
	}
	if err := cfg.HostsDeleteRefusal("hosts-1"); err == nil || !strings.Contains(err.Error(), "svc-hosts") {
		t.Fatalf("expected hosts refusal naming svc-hosts, got %v", err)
	}
	if err := cfg.HostsDeleteRefusal("hosts-99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced hosts, got %v", err)
	}

	var nilCfg *Config
	if err := nilCfg.HopDeleteRefusal("hop-1"); err != nil {
		t.Fatalf("expected nil config to be safe (hop), got %v", err)
	}
	if err := nilCfg.ResolverDeleteRefusal("res-1"); err != nil {
		t.Fatalf("expected nil config to be safe (resolver), got %v", err)
	}
	if err := nilCfg.HostsDeleteRefusal("hosts-1"); err != nil {
		t.Fatalf("expected nil config to be safe (hosts), got %v", err)
	}
}
