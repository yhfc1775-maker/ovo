// B2-NEW-06: an empty hop entry ({} or {"name": ""} in
// chains[].hops[]) was silently skipped in ParseChain — no log at
// all — while the nil hop next to it (D42-01) is skipped loudly
// with a Warn naming the hop index and the chain name. Same
// skip semantics, half the observability: an admin reading the
// log could not tell the entry had been dropped and would assume
// the hop table was intact.
//
// Fixed behaviour: the empty hop is skipped with the same Warn
// shape as the nil hop. Skipping changes no forwarding behaviour
// — an empty hop carries no nodes, no plugin and no name, so
// there is nothing routable to lose — and a chain of only
// empty/nil hops still parses to an empty chain whose dial fails
// closed with ErrEmptyRoute.
package chain

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	corechain "github.com/go-gost/core/chain"
	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/chain"
	"github.com/go-gost/x/config"
	xlogger "github.com/go-gost/x/logger"
)

func b2new06Logger(buf *bytes.Buffer) corelogger.Logger {
	return xlogger.NewLogger(
		xlogger.OutputOption(buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)
}

func TestB2NEW06ParseChainSkipsEmptyHop(t *testing.T) {
	var buf bytes.Buffer
	log := b2new06Logger(&buf)

	cfg := &config.ChainConfig{
		Name: "b2-new-06-chain",
		Hops: []*config.HopConfig{
			d4201GoodHop("hop-a"),
			{},            // {} — empty hop entry
			{Name: "   "}, // whitespace-only name
			d4201GoodHop("hop-b"),
		},
	}
	c, err := ParseChain(cfg, log)
	if err != nil {
		t.Fatalf("ParseChain with empty hop entries must succeed, got: %v", err)
	}
	defer func() {
		if closer, ok := c.(io.Closer); ok {
			_ = closer.Close()
		}
	}()

	// The good hops are retained: the chain routes (an empty hop
	// left in the list would add nothing, an empty chain returns a
	// nil route).
	if rt := c.Route(context.Background(), "tcp", "127.0.0.1:1"); rt == nil {
		t.Fatal("chain with good hops around empty hops must route; want the good hops retained")
	}

	// The skip is named, same shape as the nil-hop Warn: hop
	// index and chain name in the log, once per empty entry.
	for _, want := range []string{"skipping empty hop", "index 1", "index 2", "b2-new-06-chain"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
	if got := strings.Count(buf.String(), "skipping empty hop"); got != 2 {
		t.Fatalf("expected exactly 2 empty-hop skip logs, got %d:\n%s", got, buf.String())
	}
}

func TestB2NEW06ParseChainAllEmptyHops(t *testing.T) {
	var buf bytes.Buffer
	log := b2new06Logger(&buf)

	cfg := &config.ChainConfig{
		Name: "b2-new-06-empty-chain",
		Hops: []*config.HopConfig{
			{},
			{Name: ""},
			nil,
		},
	}
	c, err := ParseChain(cfg, log)
	if err != nil {
		t.Fatalf("ParseChain with all-empty hops must succeed (empty chain), got: %v", err)
	}
	defer func() {
		if closer, ok := c.(io.Closer); ok {
			_ = closer.Close()
		}
	}()
	// No hops left: the chain routes nothing, but parsing itself
	// must not fail the load.
	if rt := c.Route(context.Background(), "tcp", "127.0.0.1:1"); rt != nil {
		t.Fatal("all-empty-hop chain must have no route")
	}
	for _, want := range []string{"skipping empty hop", "index 0", "index 1", "b2-new-06-empty-chain"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
	// And the nil entry in the same chain is still skipped loudly
	// in its own wording (D42-01, unchanged).
	if !strings.Contains(buf.String(), "skipping nil hop") {
		t.Fatalf("expected the nil hop in the same chain to still log its own skip, log was:\n%s", buf.String())
	}

	// Dial fails closed: no route, no direct connection.
	r := chain.NewRouter(corechain.ChainRouterOption(c))
	conn, err := r.Dial(context.Background(), "tcp", "127.0.0.1:9")
	if conn != nil {
		conn.Close()
		t.Fatal("expected no connection from an all-empty-hop chain")
	}
	if !errors.Is(err, chain.ErrEmptyRoute) {
		t.Fatalf("expected ErrEmptyRoute, got %v", err)
	}
}
