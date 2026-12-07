package service

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	corechain "github.com/go-gost/core/chain"
	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/chain"
	"github.com/go-gost/x/config"
	chainparser "github.com/go-gost/x/config/parsing/chain"
	selector_parser "github.com/go-gost/x/config/parsing/selector"
	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// D-NEW-07: a service that names a chain which is not registered must
// fail to parse instead of starting up with a router that can only
// fail every dial (or, before the lazy-wrapper era, fall back to a
// direct dial). The audit's fail-open premise turned out to be
// already closed at the router by the lazy chainWrapper (see the
// TestDNew07* router tests below, which nail that behaviour), so the
// parse-time error is the loud, command-time half of the fix: the
// missing chain is named in the error instead of surfacing as a bare
// "empty route" on every connection.

func TestDNew07ChainGroupMissingChainErrors(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())

	if _, err := chainGroup("dnew07-missing-chain", nil, nil); err == nil {
		t.Fatalf("expected chainGroup(missing) to fail, got nil error")
	} else if !strings.Contains(err.Error(), "dnew07-missing-chain") {
		t.Fatalf("expected error to name the missing chain, got %v", err)
	}

	// No chain configured at all is the legitimate direct-dial case.
	if cg, err := chainGroup("", nil, nil); err != nil || cg != nil {
		t.Fatalf("expected chainGroup(\"\") = (nil, nil), got (%v, %v)", cg, err)
	}

	// A group naming a missing member fails too, not silently drops it.
	if _, err := chainGroup("", &config.ChainGroupConfig{Chains: []string{"dnew07-missing-chain"}}, nil); err == nil {
		t.Fatalf("expected chainGroup with missing member to fail")
	}
}

func TestDNew07ParseServiceMissingChainFails(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())
	registerFloorFakes()

	base := func() *config.ServiceConfig {
		return &config.ServiceConfig{
			Name:     "dnew07-parse",
			Addr:     "127.0.0.1:0",
			Listener: &config.ListenerConfig{Type: "r217floor"},
			Handler:  &config.HandlerConfig{Type: "r217floor"},
		}
	}

	// Control: no chain configured parses fine.
	if svc, err := ParseService(base()); err != nil {
		t.Fatalf("ParseService without chain must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}

	// Handler chain naming a missing chain fails and names it.
	cfg := base()
	cfg.Handler.Chain = "dnew07-missing-chain"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing handler chain to fail")
	} else if !strings.Contains(err.Error(), "dnew07-missing-chain") {
		t.Fatalf("expected error to name the missing chain, got %v", err)
	}

	// Listener chain naming a missing chain fails the same way.
	cfg = base()
	cfg.Listener.Chain = "dnew07-missing-chain"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing listener chain to fail")
	} else if !strings.Contains(err.Error(), "dnew07-missing-chain") {
		t.Fatalf("expected error to name the missing chain, got %v", err)
	}

	// Chain-group member naming a missing chain fails as well.
	cfg = base()
	cfg.Handler.ChainGroup = &config.ChainGroupConfig{Chains: []string{"dnew07-missing-chain"}}
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing chain-group member to fail")
	}

	// Positive control: a registered chain parses fine.
	name := "dnew07-parse-live-chain"
	registry.ChainRegistry().Unregister(name)
	defer registry.ChainRegistry().Unregister(name)
	cc := config.ChainConfig{
		Name: name,
		Hops: []*config.HopConfig{{
			Name: "hop",
			Nodes: []*config.NodeConfig{{
				Name:      "node",
				Addr:      "127.0.0.1:1",
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
			}},
		}},
	}
	v, err := chainparser.ParseChain(&cc, corelogger.Default())
	if err != nil {
		t.Fatalf("ParseChain: %v", err)
	}
	if err := registry.ChainRegistry().Register(name, v); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cfg = base()
	cfg.Handler.Chain = name
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService with registered chain must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}
}

// TestDNew07RouterDialMissingChainFailsClosed nails the traffic-plane
// half: even if a wrapper for an unregistered chain ever reaches a
// router (the registry's Get never returns nil for a non-empty name),
// Dial must fail without ever attempting a direct connection.
func TestDNew07RouterDialMissingChainFailsClosed(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			c.Close()
		}
	}()

	// Bypass chainGroup (which now errors) to exercise the router
	// directly with a lazy wrapper for a missing chain. The default
	// selector mirrors what chainGroup attaches (a group without one
	// panics on Route — only chainGroup builds groups in production).
	missing := chain.NewChainGroup(registry.ChainRegistry().Get("dnew07-missing-chain")).
		WithSelector(selector_parser.DefaultChainSelector())
	r := chain.NewRouter(corechain.ChainRouterOption(missing))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := r.Dial(ctx, "tcp", ln.Addr().String())
	if err == nil {
		conn.Close()
		t.Fatalf("expected dial via missing chain to fail, got conn")
	}
	select {
	case <-accepted:
		t.Fatalf("FAIL-OPEN: direct dial reached the listener despite configured-but-missing chain")
	default:
	}
}

// TestDNew07UnregisterStopsRunningRouter nails the wrapper's lazy
// lookup: a router built while a chain was registered stops routing
// the moment the chain is unregistered — it does not keep forwarding
// on a stale object. (Delete-time refusal is the user-visible fix;
// this is the mechanism underneath it.)
func TestDNew07UnregisterStopsRunningRouter(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())
	name := "dnew07-live-chain"
	registry.ChainRegistry().Unregister(name)
	defer registry.ChainRegistry().Unregister(name)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 16)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			c.Close()
		}
	}()

	cc := config.ChainConfig{
		Name: name,
		Hops: []*config.HopConfig{{
			Name: "hop",
			Nodes: []*config.NodeConfig{{
				Name:      "node",
				Addr:      ln.Addr().String(),
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
			}},
		}},
	}
	v, err := chainparser.ParseChain(&cc, corelogger.Default())
	if err != nil {
		t.Fatalf("ParseChain: %v", err)
	}
	if err := registry.ChainRegistry().Register(name, v); err != nil {
		t.Fatalf("Register: %v", err)
	}
	cg, err := chainGroup(name, nil, nil)
	if err != nil {
		t.Fatalf("chainGroup(registered): %v", err)
	}
	r := chain.NewRouter(corechain.ChainRouterOption(cg))
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := r.Dial(ctx, "tcp", "example.com:443")
	if err != nil {
		t.Fatalf("dial via live chain: %v", err)
	}
	conn.Close()
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatalf("live chain dial did not reach listener")
	}

	// Simulate deleteChain's Unregister.
	registry.ChainRegistry().Unregister(name)
	drain := func() int {
		n := 0
		for {
			select {
			case <-accepted:
				n++
			default:
				return n
			}
		}
	}
	_ = drain()
	conn2, err := r.Dial(ctx, "tcp", "example.com:443")
	if err == nil {
		conn2.Close()
		t.Fatalf("expected dial after Unregister to fail")
	}
	time.Sleep(200 * time.Millisecond)
	if n := drain(); n > 0 {
		t.Fatalf("FAIL: %d dial(s) reached listener after chain Unregister (keeps forwarding)", n)
	}
}
