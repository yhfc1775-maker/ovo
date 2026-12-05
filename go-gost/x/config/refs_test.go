package config

import (
	"strings"
	"testing"
)

// D-NEW-07: reference scans behind the delete-time refusal.
func TestRefsServicesReferencingChain(t *testing.T) {
	cfg := &Config{
		Services: []*ServiceConfig{
			{Name: "svc-handler", Handler: &HandlerConfig{Chain: "chains_5"}},
			{Name: "svc-listener", Listener: &ListenerConfig{Chain: "chains_5"}},
			{Name: "svc-group", Handler: &HandlerConfig{ChainGroup: &ChainGroupConfig{Chains: []string{"other", "chains_5"}}}},
			{Name: "svc-other", Handler: &HandlerConfig{Chain: "chains_6"}},
			nil,
			{Name: "svc-nochain", Handler: &HandlerConfig{}},
		},
		Resolvers: []*ResolverConfig{
			{Name: "res-1", Nameservers: []*NameserverConfig{{Addr: "127.0.0.1:53", Chain: "chains_5"}}},
			{Name: "res-2", Nameservers: []*NameserverConfig{{Addr: "127.0.0.1:53"}}},
		},
	}
	got := cfg.ServicesReferencingChain("chains_5")
	want := []string{"svc-group", "svc-handler", "svc-listener"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ServicesReferencingChain = %v, want %v", got, want)
	}
	if got := cfg.ResolversReferencingChain("chains_5"); len(got) != 1 || got[0] != "res-1" {
		t.Fatalf("ResolversReferencingChain = %v, want [res-1]", got)
	}
	if err := cfg.ChainDeleteRefusal("chains_5"); err == nil {
		t.Fatalf("expected refusal for referenced chain")
	} else if !strings.Contains(err.Error(), "svc-handler") || !strings.Contains(err.Error(), "res-1") {
		t.Fatalf("refusal must name service and resolver, got %v", err)
	}
	if err := cfg.ChainDeleteRefusal("chains_6"); err == nil || !strings.Contains(err.Error(), "svc-other") {
		t.Fatalf("expected refusal naming svc-other, got %v", err)
	}
	if err := cfg.ChainDeleteRefusal("chains_99"); err != nil {
		t.Fatalf("expected no refusal for unreferenced chain, got %v", err)
	}
	if err := (*Config)(nil).ChainDeleteRefusal("chains_5"); err != nil {
		t.Fatalf("expected nil config to be safe, got %v", err)
	}
}

func TestRefsServicesReferencingLimiters(t *testing.T) {
	cfg := &Config{
		Services: []*ServiceConfig{
			{Name: "svc-a", Limiter: "lim-total, lim-rule", CLimiter: "clim-1"},
			{Name: "svc-b", Handler: &HandlerConfig{Limiter: "lim-total"}},
			{Name: "svc-c", Limiter: "lim-other"},
		},
	}
	if got := cfg.ServicesReferencingTrafficLimiter("lim-total"); strings.Join(got, ",") != "svc-a,svc-b" {
		t.Fatalf("traffic refs = %v, want [svc-a svc-b]", got)
	}
	if got := cfg.ServicesReferencingTrafficLimiter("lim-rule"); len(got) != 1 || got[0] != "svc-a" {
		t.Fatalf("traffic refs = %v, want [svc-a]", got)
	}
	if got := cfg.ServicesReferencingConnLimiter("clim-1"); len(got) != 1 || got[0] != "svc-a" {
		t.Fatalf("conn refs = %v, want [svc-a]", got)
	}
	if err := cfg.TrafficLimiterDeleteRefusal("lim-total"); err == nil {
		t.Fatalf("expected refusal for referenced traffic limiter")
	}
	if err := cfg.ConnLimiterDeleteRefusal("clim-9"); err != nil {
		t.Fatalf("expected no refusal for unreferenced conn limiter, got %v", err)
	}
}
