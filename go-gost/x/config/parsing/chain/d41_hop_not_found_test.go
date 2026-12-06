package chain

import (
	"errors"
	"io"
	"strings"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	hop_parser "github.com/go-gost/x/config/parsing/hop"
	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// D41-05: a chain that references a hop which is not registered must
// fail to parse (naming it) instead of keeping a chain whose Select
// returns nil on every dial.

func TestD41ParseChainMissingHopErrors(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())

	cfg := &config.ChainConfig{
		Name: "d41-chain",
		Hops: []*config.HopConfig{{Name: "d41-missing-hop"}},
	}
	if _, err := ParseChain(cfg, corelogger.Default()); err == nil {
		t.Fatalf("expected ParseChain with missing hop to fail")
	} else {
		var notFound *HopNotFoundError
		if !errors.As(err, &notFound) || notFound.Hop != "d41-missing-hop" {
			t.Fatalf("expected *HopNotFoundError naming d41-missing-hop, got %T %v", err, err)
		}
		// B-R2-01: the chain path must say "chain", never "forwarder".
		if !strings.Contains(err.Error(), "chain") || strings.Contains(err.Error(), "forwarder") {
			t.Fatalf("chain-path error must say chain, not forwarder, got %q", err.Error())
		}
	}
}

func TestD41ParseChainHopReferenceForms(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())

	// Inline hop (nodes present) is a definition, not a reference:
	// it parses without any registry entry.
	inline := &config.ChainConfig{
		Name: "d41-inline-chain",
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
	c, err := ParseChain(inline, corelogger.Default())
	if err != nil {
		t.Fatalf("ParseChain with inline hop must succeed: %v", err)
	}
	if closer, ok := c.(io.Closer); ok {
		_ = closer.Close()
	}

	// A reference to a registered hop parses fine.
	const liveHop = "d41-live-hop"
	registry.HopRegistry().Unregister(liveHop)
	defer registry.HopRegistry().Unregister(liveHop)
	hop, err := hop_parser.ParseHop(&config.HopConfig{
		Name: liveHop,
		Nodes: []*config.NodeConfig{{
			Name:      "node",
			Addr:      "127.0.0.1:1",
			Connector: &config.ConnectorConfig{Type: "relay"},
			Dialer:    &config.DialerConfig{Type: "tcp"},
		}},
	}, corelogger.Default())
	if err != nil {
		t.Fatalf("ParseHop: %v", err)
	}
	if err := registry.HopRegistry().Register(liveHop, hop); err != nil {
		t.Fatalf("Register hop: %v", err)
	}
	ref := &config.ChainConfig{
		Name: "d41-ref-chain",
		Hops: []*config.HopConfig{{Name: liveHop}},
	}
	c, err = ParseChain(ref, corelogger.Default())
	if err != nil {
		t.Fatalf("ParseChain with registered hop must succeed: %v", err)
	}
	if closer, ok := c.(io.Closer); ok {
		_ = closer.Close()
	}

	// The error message names the missing hop.
	cfg := &config.ChainConfig{
		Name: "d41-chain",
		Hops: []*config.HopConfig{{Name: "d41-missing-hop"}},
	}
	if _, err := ParseChain(cfg, corelogger.Default()); err == nil || !strings.Contains(err.Error(), "d41-missing-hop") {
		t.Fatalf("expected error to name the missing hop, got %v", err)
	}
}
