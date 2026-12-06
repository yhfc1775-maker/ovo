package api

import (
	"context"
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/go-gost/core/chain"
	"github.com/go-gost/core/hop"
	coreresolver "github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
	hosts_parser "github.com/go-gost/x/config/parsing/hosts"
	"github.com/go-gost/x/registry"
)

// D41-06: the management API must refuse to delete a hop, resolver or
// hosts entry that is still referenced (same rule as deleteChain for
// chains, deleteLimiter for limiters) — and still allow deleting an
// unreferenced one. The refusal names the referrer. Driven through
// the HTTP handlers on a gin test engine (no live API server needed:
// the API only starts when cfg.API != nil, so this dormant path is
// verified by unit test).

type d41FakeHop struct{}

func (d41FakeHop) Select(ctx context.Context, opts ...hop.SelectOption) *chain.Node { return nil }
func (d41FakeHop) Nodes() []*chain.Node                                             { return nil }

type d41FakeResolver struct{}

func (d41FakeResolver) Resolve(ctx context.Context, network, host string, opts ...coreresolver.Option) ([]net.IP, error) {
	return []net.IP{net.ParseIP("127.0.0.1")}, nil
}

func TestD41DeleteRefusesReferencedHopResolverHosts(t *testing.T) {
	r := r19ApiRouter()
	cfg := &config.Config{
		Chains: []*config.ChainConfig{
			{Name: "d41-chain", Hops: []*config.HopConfig{{Name: "d41-hop"}}},
		},
		Hops: []*config.HopConfig{
			{Name: "d41-hop"},
			{Name: "d41-free-hop"},
		},
		Resolvers: []*config.ResolverConfig{
			{Name: "d41-resolver"},
			{Name: "d41-free-resolver"},
		},
		Hosts: []*config.HostsConfig{
			{Name: "d41-hosts"},
			{Name: "d41-free-hosts"},
		},
		Services: []*config.ServiceConfig{
			{Name: "d41-svc-res", Resolver: "d41-resolver"},
			{Name: "d41-svc-hosts", Hosts: "d41-hosts"},
		},
	}
	r19SeedApiConfig(t, cfg)

	register := func(name string) {
		t.Helper()
		registry.HopRegistry().Unregister(name)
		if err := registry.HopRegistry().Register(name, d41FakeHop{}); err != nil {
			t.Fatalf("register hop %s: %v", name, err)
		}
	}
	for _, name := range []string{"d41-hop", "d41-free-hop"} {
		register(name)
		t.Cleanup(func() { registry.HopRegistry().Unregister(name) })
	}
	for _, name := range []string{"d41-resolver", "d41-free-resolver"} {
		registry.ResolverRegistry().Unregister(name)
		if err := registry.ResolverRegistry().Register(name, d41FakeResolver{}); err != nil {
			t.Fatalf("register resolver %s: %v", name, err)
		}
		t.Cleanup(func() { registry.ResolverRegistry().Unregister(name) })
	}
	for _, name := range []string{"d41-hosts", "d41-free-hosts"} {
		registry.HostsRegistry().Unregister(name)
		if err := registry.HostsRegistry().Register(name, hosts_parser.ParseHostMapper(&config.HostsConfig{Name: name, Mappings: []*config.HostMappingConfig{{IP: "127.0.0.1", Hostname: "example.com"}}})); err != nil {
			t.Fatalf("register hosts %s: %v", name, err)
		}
		t.Cleanup(func() { registry.HostsRegistry().Unregister(name) })
	}

	// Referenced hop: refused, names the chain; the hop survives.
	w := r19ApiDo(t, r, http.MethodDelete, "/config/hops/d41-hop", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE referenced hop: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "d41-hop") || !strings.Contains(w.Body.String(), "d41-chain") {
		t.Fatalf("hop refusal must name the hop and the chain, got %s", w.Body.String())
	}
	if !registry.HopRegistry().IsRegistered("d41-hop") {
		t.Fatal("refused hop delete must leave the hop registered")
	}

	// Referenced resolver: refused, names the service.
	w = r19ApiDo(t, r, http.MethodDelete, "/config/resolvers/d41-resolver", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE referenced resolver: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "d41-resolver") || !strings.Contains(w.Body.String(), "d41-svc-res") {
		t.Fatalf("resolver refusal must name the resolver and the service, got %s", w.Body.String())
	}
	if !registry.ResolverRegistry().IsRegistered("d41-resolver") {
		t.Fatal("refused resolver delete must leave the resolver registered")
	}

	// Referenced hosts: refused, names the service.
	w = r19ApiDo(t, r, http.MethodDelete, "/config/hosts/d41-hosts", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE referenced hosts: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "d41-hosts") || !strings.Contains(w.Body.String(), "d41-svc-hosts") {
		t.Fatalf("hosts refusal must name the hosts entry and the service, got %s", w.Body.String())
	}
	if !registry.HostsRegistry().IsRegistered("d41-hosts") {
		t.Fatal("refused hosts delete must leave the hosts entry registered")
	}

	// Unreferenced entries: still deletable.
	for _, path := range []string{
		"/config/hops/d41-free-hop",
		"/config/resolvers/d41-free-resolver",
		"/config/hosts/d41-free-hosts",
	} {
		w = r19ApiDo(t, r, http.MethodDelete, path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("DELETE %s: want 200, got %d (%s)", path, w.Code, w.Body.String())
		}
	}
	if registry.HopRegistry().IsRegistered("d41-free-hop") {
		t.Fatal("unreferenced hop must have been deleted")
	}
	if registry.ResolverRegistry().IsRegistered("d41-free-resolver") {
		t.Fatal("unreferenced resolver must have been deleted")
	}
	if registry.HostsRegistry().IsRegistered("d41-free-hosts") {
		t.Fatal("unreferenced hosts entry must have been deleted")
	}
	if global, ok := r19ApiSafeGlobal(t); ok {
		for _, h := range global.Hops {
			if h != nil && h.Name == "d41-free-hop" {
				t.Fatal("deleted hop must be gone from the config")
			}
		}
		for _, h := range global.Hops {
			if h != nil && h.Name == "d41-hop" {
				return
			}
		}
		t.Fatal("refused hop must still be in the config")
	}
}
