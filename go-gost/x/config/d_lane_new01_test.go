// D-LANE-NEW-01: StripNilConfigItems only stripped top-level nils, so
// a null nested inside authers[].auths[], hosts[].mappings[],
// ingresses[].rules[], chains[].hops[], hops[].nodes[],
// routers[].routes[] or services[].forwarder.nodes[] reached the
// parsers alive and panicked cold-start LoadLenient. The nested nils
// are now stripped the same way, and reported per kind.
package config

import (
	"strings"
	"testing"
)

func TestDLaneNew01StripNestedNilConfigItems(t *testing.T) {
	cfg := &Config{
		Authers: []*AutherConfig{
			{Name: "d-lane-auth", Auths: []*AuthConfig{{Username: "u1"}, nil, {Username: "u2"}}},
		},
		Hosts: []*HostsConfig{
			{Name: "d-lane-hosts", Mappings: []*HostMappingConfig{{Hostname: "a", IP: "127.0.0.1"}, nil}},
		},
		Ingresses: []*IngressConfig{
			{Name: "d-lane-ingress", Rules: []*IngressRuleConfig{{Hostname: "a", Endpoint: "127.0.0.1:80"}, nil}},
		},
		Chains: []*ChainConfig{
			{Name: "d-lane-chain", Hops: []*HopConfig{
				{Name: "h1", Nodes: []*NodeConfig{{Name: "n1"}, nil}},
				nil,
			}},
		},
		Hops: []*HopConfig{
			{Name: "d-lane-hop", Nodes: []*NodeConfig{nil, {Name: "n2"}}},
		},
		Routers: []*RouterConfig{
			{Name: "d-lane-router", Routes: []*RouterRouteConfig{{Dst: "10.0.0.0/8", Gateway: "192.168.0.1"}, nil}},
		},
		Services: []*ServiceConfig{
			{Name: "d-lane-svc", Forwarder: &ForwarderConfig{Nodes: []*ForwardNodeConfig{{Name: "f1"}, nil}}},
		},
	}
	stripped := StripNilConfigItems(cfg)
	joined := strings.Join(stripped, ";")
	for _, want := range []string{
		"1 nil auther auth(s)",
		"1 nil hosts mapping(s)",
		"1 nil ingress rule(s)",
		"1 nil chain hop(s)",
		"1 nil router route(s)",
		"1 nil forwarder node(s)",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected stripped report to mention %q, got %v", want, stripped)
		}
	}
	// Hop nodes are stripped in two passes (chain hops, then top-level
	// hops), so the report carries one "1 nil hop node(s)" per pass.
	if strings.Count(joined, "1 nil hop node(s)") != 2 {
		t.Fatalf("expected stripped report to mention hop nodes twice (chain + top-level), got %v", stripped)
	}
	if len(cfg.Authers[0].Auths) != 2 || cfg.Authers[0].Auths[1].Username != "u2" {
		t.Fatalf("auther auths not stripped as expected: %+v", cfg.Authers[0].Auths)
	}
	if len(cfg.Hosts[0].Mappings) != 1 {
		t.Fatalf("hosts mappings not stripped as expected: %+v", cfg.Hosts[0].Mappings)
	}
	if len(cfg.Ingresses[0].Rules) != 1 {
		t.Fatalf("ingress rules not stripped as expected: %+v", cfg.Ingresses[0].Rules)
	}
	if len(cfg.Chains[0].Hops) != 1 || len(cfg.Chains[0].Hops[0].Nodes) != 1 {
		t.Fatalf("chain hops / hop nodes not stripped as expected: %+v", cfg.Chains[0].Hops)
	}
	if len(cfg.Hops[0].Nodes) != 1 || cfg.Hops[0].Nodes[0].Name != "n2" {
		t.Fatalf("hop nodes not stripped as expected: %+v", cfg.Hops[0].Nodes)
	}
	if len(cfg.Routers[0].Routes) != 1 {
		t.Fatalf("router routes not stripped as expected: %+v", cfg.Routers[0].Routes)
	}
	if len(cfg.Services[0].Forwarder.Nodes) != 1 {
		t.Fatalf("forwarder nodes not stripped as expected: %+v", cfg.Services[0].Forwarder.Nodes)
	}
}
