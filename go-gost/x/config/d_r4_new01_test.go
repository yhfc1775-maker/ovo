// D-R4-NEW-01: the heal log named the service for the two
// service-loop strips (D-NEW-16) but the other 7 nested strips
// still logged bare lines — two resolvers each losing a
// nameserver produced two identical "1 nil resolver
// nameserver(s)" lines with no resolver named, and the two hop
// node passes (chains[].hops[].nodes and top-level cfg.Hops)
// shared one "hop node" text, so even chain vs top-level was
// indistinguishable. Every nested strip must name its parent,
// one entry per parent so count and name line up.
package config

import (
	"strings"
	"testing"
)

func TestDR4New01HealLogNamesNestedParent(t *testing.T) {
	cfg := &Config{
		Authers: []*AutherConfig{
			{Name: "d-r4-auther-a", Auths: []*AuthConfig{{Username: "u1"}, nil}},
			{Name: "d-r4-auther-b", Auths: []*AuthConfig{nil, {Username: "u2"}}},
		},
		Resolvers: []*ResolverConfig{
			{Name: "d-r4-resolver-a", Nameservers: []*NameserverConfig{{Addr: "8.8.8.8"}, nil}},
			{Name: "d-r4-resolver-b", Nameservers: []*NameserverConfig{nil, {Addr: "1.1.1.1"}}},
		},
		Hosts: []*HostsConfig{
			{Name: "d-r4-hosts-a", Mappings: []*HostMappingConfig{{Hostname: "a", IP: "127.0.0.1"}, nil}},
			{Name: "d-r4-hosts-b", Mappings: []*HostMappingConfig{nil}},
		},
		Ingresses: []*IngressConfig{
			{Name: "d-r4-ingress-a", Rules: []*IngressRuleConfig{{Hostname: "a", Endpoint: "127.0.0.1:80"}, nil}},
			{Name: "d-r4-ingress-b", Rules: []*IngressRuleConfig{nil}},
		},
		Chains: []*ChainConfig{
			{Name: "d-r4-chain-a", Hops: []*HopConfig{
				{Name: "d-r4-chain-hop", Nodes: []*NodeConfig{{Name: "n1"}, nil}},
				nil,
			}},
			{Name: "d-r4-chain-b", Hops: []*HopConfig{nil}},
		},
		Hops: []*HopConfig{
			{Name: "d-r4-top-hop", Nodes: []*NodeConfig{nil, {Name: "n2"}}},
		},
		Routers: []*RouterConfig{
			{Name: "d-r4-router-a", Routes: []*RouterRouteConfig{{Dst: "10.0.0.0/8", Gateway: "192.168.0.1"}, nil}},
			{Name: "d-r4-router-b", Routes: []*RouterRouteConfig{nil}},
		},
		Services: []*ServiceConfig{
			{Name: "d-r4-svc-a", Forwarder: &ForwarderConfig{Nodes: []*ForwardNodeConfig{{Name: "f1"}, nil}}},
			{Name: "d-r4-svc-b", Forwarder: &ForwarderConfig{Nodes: []*ForwardNodeConfig{nil, {Name: "f2"}}}},
		},
	}
	stripped := StripNilConfigItems(cfg)

	// Line-level assertions: a whole-report Contains would be
	// fooled by a parent name appearing on another entry's line.
	linesWith := func(kind string) []string {
		var lines []string
		for _, line := range stripped {
			if strings.Contains(line, kind) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	// Each nested kind must carry one entry per parent, and every
	// entry must name its parent.
	for kind, parents := range map[string][]string{
		"auther auth":         {`"d-r4-auther-a"`, `"d-r4-auther-b"`},
		"resolver nameserver": {`"d-r4-resolver-a"`, `"d-r4-resolver-b"`},
		"hosts mapping":       {`"d-r4-hosts-a"`, `"d-r4-hosts-b"`},
		"ingress rule":        {`"d-r4-ingress-a"`, `"d-r4-ingress-b"`},
		"chain hop":           {`"d-r4-chain-a"`, `"d-r4-chain-b"`},
		"router route":        {`"d-r4-router-a"`, `"d-r4-router-b"`},
		"forwarder node":      {`"d-r4-svc-a"`, `"d-r4-svc-b"`},
	} {
		lines := linesWith(kind)
		if len(lines) != len(parents) {
			t.Fatalf("expected %d %q entries (one per parent), got %v", len(parents), kind, stripped)
		}
		for _, parent := range parents {
			found := false
			for _, line := range lines {
				if strings.Contains(line, parent) {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("no %q heal log line names parent %s, got %v", kind, parent, stripped)
			}
		}
	}
	// Hop nodes: the two passes must be distinguishable — the
	// chain pass names chain and hop, the top-level pass names
	// the hop and must not carry a chain name.
	hopLines := linesWith("hop node")
	if len(hopLines) != 2 {
		t.Fatalf("expected 2 hop node entries (chain + top-level), got %v", stripped)
	}
	chainLine, topLine := "", ""
	for _, line := range hopLines {
		if strings.Contains(line, `"d-r4-chain-hop"`) {
			chainLine = line
		}
		if strings.Contains(line, `"d-r4-top-hop"`) {
			topLine = line
		}
	}
	if chainLine == "" || !strings.Contains(chainLine, `"d-r4-chain-a"`) {
		t.Fatalf("chain hop node heal log line must name chain and hop, got %v", stripped)
	}
	if topLine == "" || strings.Contains(topLine, "chain") {
		t.Fatalf("top-level hop node heal log line must name only the hop, got %v", stripped)
	}
	if chainLine == topLine {
		t.Fatalf("chain and top-level hop node heal log lines must differ, got %v", stripped)
	}
}
