// D42-01: a chain whose hops array holds a JSON null must not fail
// the whole config load. Before the fix ParseChain returned a bare
// error for a nil hop, the loader could not recognise it, Load
// failed, main Fatal'd, and systemd restarted the agent into the
// same failure — panel unreachable, all forwarding stopped.
// StripNilConfigItems only strips top-level nils, so a null inside
// chains[].hops[] reached ParseChain alive.
//
// Fixed behaviour: the nil hop is skipped loudly (Warnf naming the
// hop index and the chain name) and the chain loads with the
// remaining hops.
package chain

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	xlogger "github.com/go-gost/x/logger"
)

func d4201GoodHop(name string) *config.HopConfig {
	return &config.HopConfig{
		Name: name,
		Nodes: []*config.NodeConfig{{
			Name:      "node",
			Addr:      "127.0.0.1:1",
			Connector: &config.ConnectorConfig{Type: "relay"},
			Dialer:    &config.DialerConfig{Type: "tcp"},
		}},
	}
}

func TestD4201ParseChainSkipsNilHop(t *testing.T) {
	var buf bytes.Buffer
	log := xlogger.NewLogger(
		xlogger.OutputOption(&buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)

	cfg := &config.ChainConfig{
		Name: "d42-01-chain",
		Hops: []*config.HopConfig{
			d4201GoodHop("hop-a"),
			nil,
			d4201GoodHop("hop-b"),
		},
	}
	c, err := ParseChain(cfg, log)
	if err != nil {
		t.Fatalf("ParseChain with a nil hop must succeed, got: %v", err)
	}
	defer func() {
		if closer, ok := c.(io.Closer); ok {
			_ = closer.Close()
		}
	}()

	// The good hops are retained: the chain routes (a nil hop left
	// in the list would panic on Select, an empty chain returns a
	// nil route).
	if rt := c.Route(context.Background(), "tcp", "127.0.0.1:1"); rt == nil {
		t.Fatal("chain with good hops around a nil hop must route; want the good hops retained")
	}

	// The skip is named: hop index and chain name in the log.
	for _, want := range []string{"skipping nil hop", "index 1", "d42-01-chain"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
}

func TestD4201ParseChainAllNilHops(t *testing.T) {
	var buf bytes.Buffer
	log := xlogger.NewLogger(
		xlogger.OutputOption(&buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)

	cfg := &config.ChainConfig{
		Name: "d42-01-empty-chain",
		Hops: []*config.HopConfig{nil, nil},
	}
	c, err := ParseChain(cfg, log)
	if err != nil {
		t.Fatalf("ParseChain with all-nil hops must succeed (empty chain), got: %v", err)
	}
	defer func() {
		if closer, ok := c.(io.Closer); ok {
			_ = closer.Close()
		}
	}()
	// No hops left: the chain routes nothing (fail closed at dial),
	// but parsing itself must not fail the load.
	if rt := c.Route(context.Background(), "tcp", "127.0.0.1:1"); rt != nil {
		t.Fatal("all-nil-hop chain must have no route")
	}
	for _, want := range []string{"skipping nil hop", "index 0", "index 1", "d42-01-empty-chain"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
}
