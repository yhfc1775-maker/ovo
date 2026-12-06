// P2-2 (loader backstop): parseResolverSafe must convert a panic
// inside a resolver parse into a skip decision — never let it
// propagate out of loader.Load and Fatal-loop the agent.
//
// The nil-nameserver panic itself is fixed at the source in
// ParseResolver (see config/parsing/resolver/p2_2_nil_nameserver_test.go
// and p2_2_load_nil_nameserver_test.go); this file pins the backstop
// for parse panics the parser did not anticipate, driven with a stub
// parse func that panics.
package loader

import (
	"errors"
	"strings"
	"testing"

	"github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
)

func TestP22ParseResolverSafeRecoversPanic(t *testing.T) {
	cfg := &config.ResolverConfig{Name: "p2-2-panicking-resolver"}
	panicking := func(*config.ResolverConfig) (resolver.Resolver, error) {
		panic("boom: unexpected nil deref")
	}
	r, err, panicked := parseResolverSafe(cfg, panicking)
	if !panicked {
		t.Fatal("parseResolverSafe did not report a panic from the parse func")
	}
	if r != nil {
		t.Fatalf("parseResolverSafe returned a resolver alongside the panic: %v", r)
	}
	if err == nil {
		t.Fatal("parseResolverSafe returned nil error for a panic")
	}
	if !strings.Contains(err.Error(), "p2-2-panicking-resolver") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("panic error must name the resolver and the panic value, got: %v", err)
	}
}

func TestP22ParseResolverSafePassThrough(t *testing.T) {
	cfg := &config.ResolverConfig{Name: "p2-2-passthrough"}

	// An ordinary error passes through unchanged, not panicked.
	wantErr := errors.New("boom: ordinary parse error")
	_, err, panicked := parseResolverSafe(cfg, func(*config.ResolverConfig) (resolver.Resolver, error) {
		return nil, wantErr
	})
	if panicked {
		t.Fatal("parseResolverSafe reported an ordinary error as a panic")
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("parseResolverSafe must pass the error through unchanged, got: %v", err)
	}

	// A successful parse passes through unchanged, not panicked.
	_, err, panicked = parseResolverSafe(cfg, func(*config.ResolverConfig) (resolver.Resolver, error) {
		return nil, nil
	})
	if panicked || err != nil {
		t.Fatalf("parseResolverSafe must pass a successful parse through, got panicked=%v err=%v", panicked, err)
	}
}
