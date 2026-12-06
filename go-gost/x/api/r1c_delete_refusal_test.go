package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/go-gost/x/config"
	parser "github.com/go-gost/x/config/parsing/limiter"
	"github.com/go-gost/x/registry"
)

// R1-C: the management API must refuse to delete a rate limiter
// still referenced by a service's RLimiter (C-R1-01), a hop still
// referenced by a service's forwarder (C-R1-02), and a resolver
// still referenced by a hop or by a hop's node (C-R1-03) — and still
// allow deleting an unreferenced one. The refusal names the deleted
// object and the referrer. Driven through the HTTP handlers on a gin
// test engine (same harness as TestD41DeleteRefusesReferencedHopResolverHosts).
func TestR1CDeleteRefusesReferencedRateLimiterForwarderHopNodeResolver(t *testing.T) {
	r := r19ApiRouter()
	cfg := &config.Config{
		RLimiters: []*config.LimiterConfig{
			{Name: "r1c-rl"},
			{Name: "r1c-free-rl"},
		},
		Hops: []*config.HopConfig{
			{Name: "r1c-hop"},
			{Name: "r1c-free-hop"},
			{Name: "r1c-hop-res", Resolver: "r1c-res"},
			{Name: "r1c-hop-node-res", Nodes: []*config.NodeConfig{{Name: "n", Addr: "127.0.0.1:1", Resolver: "r1c-res2"}}},
		},
		Resolvers: []*config.ResolverConfig{
			{Name: "r1c-res"},
			{Name: "r1c-res2"},
			{Name: "r1c-free-res"},
		},
		Services: []*config.ServiceConfig{
			{Name: "r1c-svc-rl", RLimiter: "r1c-rl"},
			{Name: "r1c-svc-fwd", Forwarder: &config.ForwarderConfig{Hop: "r1c-hop"}},
		},
	}
	r19SeedApiConfig(t, cfg)

	for _, name := range []string{"r1c-rl", "r1c-free-rl"} {
		registry.RateLimiterRegistry().Unregister(name)
		if err := registry.RateLimiterRegistry().Register(name, parser.ParseRateLimiter(&config.LimiterConfig{Name: name})); err != nil {
			t.Fatalf("register rate limiter %s: %v", name, err)
		}
		t.Cleanup(func() { registry.RateLimiterRegistry().Unregister(name) })
	}
	for _, name := range []string{"r1c-hop", "r1c-free-hop", "r1c-hop-res", "r1c-hop-node-res"} {
		registry.HopRegistry().Unregister(name)
		if err := registry.HopRegistry().Register(name, d41FakeHop{}); err != nil {
			t.Fatalf("register hop %s: %v", name, err)
		}
		t.Cleanup(func() { registry.HopRegistry().Unregister(name) })
	}
	for _, name := range []string{"r1c-res", "r1c-res2", "r1c-free-res"} {
		registry.ResolverRegistry().Unregister(name)
		if err := registry.ResolverRegistry().Register(name, d41FakeResolver{}); err != nil {
			t.Fatalf("register resolver %s: %v", name, err)
		}
		t.Cleanup(func() { registry.ResolverRegistry().Unregister(name) })
	}

	// Referenced rate limiter: refused, names the service; it survives.
	w := r19ApiDo(t, r, http.MethodDelete, "/config/rlimiters/r1c-rl", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE referenced rate limiter: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "r1c-rl") || !strings.Contains(w.Body.String(), "r1c-svc-rl") {
		t.Fatalf("rate limiter refusal must name the limiter and the service, got %s", w.Body.String())
	}
	if !registry.RateLimiterRegistry().IsRegistered("r1c-rl") {
		t.Fatal("refused rate limiter delete must leave the limiter registered")
	}

	// Referenced hop (forwarder): refused, names the service.
	w = r19ApiDo(t, r, http.MethodDelete, "/config/hops/r1c-hop", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE forwarder-referenced hop: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "r1c-hop") || !strings.Contains(w.Body.String(), "r1c-svc-fwd") {
		t.Fatalf("hop refusal must name the hop and the forwarder service, got %s", w.Body.String())
	}
	if !registry.HopRegistry().IsRegistered("r1c-hop") {
		t.Fatal("refused hop delete must leave the hop registered")
	}

	// Resolver referenced by a hop's own Resolver: refused, names the hop.
	w = r19ApiDo(t, r, http.MethodDelete, "/config/resolvers/r1c-res", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE hop-referenced resolver: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "r1c-res") || !strings.Contains(w.Body.String(), "r1c-hop-res") {
		t.Fatalf("resolver refusal must name the resolver and the hop, got %s", w.Body.String())
	}
	if !registry.ResolverRegistry().IsRegistered("r1c-res") {
		t.Fatal("refused resolver delete must leave the resolver registered")
	}

	// Resolver referenced by a hop node's Resolver: refused, names the hop.
	w = r19ApiDo(t, r, http.MethodDelete, "/config/resolvers/r1c-res2", "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DELETE node-referenced resolver: want 400, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "r1c-res2") || !strings.Contains(w.Body.String(), "r1c-hop-node-res") {
		t.Fatalf("resolver refusal must name the resolver and the hop, got %s", w.Body.String())
	}
	if !registry.ResolverRegistry().IsRegistered("r1c-res2") {
		t.Fatal("refused resolver delete must leave the resolver registered")
	}

	// Unreferenced entries: still deletable.
	for _, path := range []string{
		"/config/rlimiters/r1c-free-rl",
		"/config/hops/r1c-free-hop",
		"/config/resolvers/r1c-free-res",
	} {
		w = r19ApiDo(t, r, http.MethodDelete, path, "")
		if w.Code != http.StatusOK {
			t.Fatalf("DELETE %s: want 200, got %d (%s)", path, w.Code, w.Body.String())
		}
	}
	if registry.RateLimiterRegistry().IsRegistered("r1c-free-rl") {
		t.Fatal("unreferenced rate limiter must have been deleted")
	}
	if registry.HopRegistry().IsRegistered("r1c-free-hop") {
		t.Fatal("unreferenced hop must have been deleted")
	}
	if registry.ResolverRegistry().IsRegistered("r1c-free-res") {
		t.Fatal("unreferenced resolver must have been deleted")
	}
	if global, ok := r19ApiSafeGlobal(t); ok {
		for _, l := range global.RLimiters {
			if l != nil && l.Name == "r1c-free-rl" {
				t.Fatal("deleted rate limiter must be gone from the config")
			}
		}
		for _, l := range global.RLimiters {
			if l != nil && l.Name == "r1c-rl" {
				return
			}
		}
		t.Fatal("refused rate limiter must still be in the config")
	}
}
