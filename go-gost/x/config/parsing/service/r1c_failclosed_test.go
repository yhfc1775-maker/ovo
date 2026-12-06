package service

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	"github.com/go-gost/core/handler"
	corehop "github.com/go-gost/core/hop"
	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/core/metadata"
	"github.com/go-gost/x/config"
	chain_parser "github.com/go-gost/x/config/parsing/chain"
	hop_parser "github.com/go-gost/x/config/parsing/hop"
	_ "github.com/go-gost/x/connector/http"
	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	xrate "github.com/go-gost/x/limiter/rate"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// R1-C (C-R1-01/C-R1-02): a service that names a rate limiter or a
// forwarder hop which is not registered must fail to parse (naming
// it) instead of starting up with a nil limiter that lets every
// connection through / a hop wrapper whose Select returns nil.

// r1cFakeForwarder is a minimal handler implementing
// handler.Forwarder so ParseService exercises parseForwarder.
type r1cFakeForwarder struct{}

func (r1cFakeForwarder) Init(metadata.Metadata) error { return nil }
func (r1cFakeForwarder) Handle(context.Context, net.Conn, ...handler.HandleOption) error {
	return nil
}
func (r1cFakeForwarder) Forward(corehop.Hop) {}

var r1cRegisterFwdOnce sync.Once

func r1cRegisterFwdFake() {
	r1cRegisterFwdOnce.Do(func() {
		_ = registry.HandlerRegistry().Register("r1c-fwd", func(opts ...handler.Option) handler.Handler {
			return r1cFakeForwarder{}
		})
	})
}

func TestR1CParseServiceMissingRateLimiterFails(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())
	registerFloorFakes()

	base := func() *config.ServiceConfig {
		return &config.ServiceConfig{
			Name:     "r1c-parse",
			Addr:     "127.0.0.1:0",
			Listener: &config.ListenerConfig{Type: "r217floor"},
			Handler:  &config.HandlerConfig{Type: "r217floor"},
		}
	}

	// Missing rate limiter: typed error, Kind "rate limiter", named.
	cfg := base()
	cfg.RLimiter = "r1c-missing-rlimiter"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing rate limiter to fail")
	} else {
		var notFound *LimiterNotFoundError
		if !errors.As(err, &notFound) || notFound.Name != "r1c-missing-rlimiter" || notFound.Kind != "rate limiter" {
			t.Fatalf("expected *LimiterNotFoundError (rate limiter) naming r1c-missing-rlimiter, got %T %v", err, err)
		}
	}

	// Empty rate limiter is still "no limiter".
	cfg = base()
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService without rate limiter must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}

	// Positive control: a registered rate limiter parses fine.
	const live = "r1c-live-rlimiter"
	registry.RateLimiterRegistry().Unregister(live)
	defer registry.RateLimiterRegistry().Unregister(live)
	if err := registry.RateLimiterRegistry().Register(live, xrate.NewRateLimiter(xrate.LoggerOption(xlogger.NewLogger(xlogger.OutputOption(io.Discard), xlogger.LevelOption(corelogger.ErrorLevel))))); err != nil {
		t.Fatalf("register live rate limiter: %v", err)
	}
	cfg = base()
	cfg.RLimiter = live
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService with registered rate limiter must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}
}

func TestR1CParseServiceMissingForwarderHopFails(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())
	registerFloorFakes()
	r1cRegisterFwdFake()

	base := func() *config.ServiceConfig {
		return &config.ServiceConfig{
			Name:      "r1c-parse-fwd",
			Addr:      "127.0.0.1:0",
			Listener:  &config.ListenerConfig{Type: "r217floor"},
			Handler:   &config.HandlerConfig{Type: "r1c-fwd"},
			Forwarder: &config.ForwarderConfig{Hop: "r1c-missing-hop"},
		}
	}

	// Missing forwarder hop (Hop form): typed error, named.
	if _, err := ParseService(base()); err == nil {
		t.Fatalf("expected ParseService with missing forwarder hop to fail")
	} else {
		var notFound *chain_parser.HopNotFoundError
		if !errors.As(err, &notFound) || notFound.Hop != "r1c-missing-hop" {
			t.Fatalf("expected *chain.HopNotFoundError naming r1c-missing-hop, got %T %v", err, err)
		}
		// B-R2-01: the forwarder path must say "forwarder", never
		// "chain" — the old wording made the log read as if a chain
		// were broken when it was this service's forwarder.
		if !strings.Contains(err.Error(), "forwarder") || strings.Contains(err.Error(), "chain") {
			t.Fatalf("forwarder-path error must say forwarder, not chain, got %q", err.Error())
		}
	}

	// Missing forwarder hop (deprecated Name form): same shape.
	cfg := base()
	cfg.Forwarder = &config.ForwarderConfig{Name: "r1c-missing-hop-name"}
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing forwarder hop (Name form) to fail")
	} else {
		var notFound *chain_parser.HopNotFoundError
		if !errors.As(err, &notFound) || notFound.Hop != "r1c-missing-hop-name" {
			t.Fatalf("expected *chain.HopNotFoundError naming r1c-missing-hop-name, got %T %v", err, err)
		}
		if !strings.Contains(err.Error(), "forwarder") || strings.Contains(err.Error(), "chain") {
			t.Fatalf("forwarder-path error (Name form) must say forwarder, not chain, got %q", err.Error())
		}
	}

	// Positive control: a registered hop parses fine.
	const liveHop = "r1c-live-hop"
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
	cfg = base()
	cfg.Forwarder = &config.ForwarderConfig{Hop: liveHop}
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService with registered forwarder hop must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}

	// Inline forwarder (no Hop/Name, nodes only) is a definition,
	// not a reference: it parses without any registry entry.
	cfg = base()
	cfg.Forwarder = &config.ForwarderConfig{Nodes: []*config.ForwardNodeConfig{{
		Name: "node",
		Addr: "127.0.0.1:1",
	}}}
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService with inline forwarder must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}

	// The error message names the missing hop.
	if _, err := ParseService(base()); err == nil || !strings.Contains(err.Error(), "r1c-missing-hop") {
		t.Fatalf("expected error to name the missing hop, got %v", err)
	}
}
