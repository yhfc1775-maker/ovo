package service

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"testing"

	corelimiter "github.com/go-gost/core/limiter"
	corelogger "github.com/go-gost/core/logger"
	coreresolver "github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
	xconn "github.com/go-gost/x/limiter/conn"
	xtraffic "github.com/go-gost/x/limiter/traffic"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// D41-02/D41-05: a service that names a limiter or resolver which is
// not registered must fail to parse (naming it) instead of starting
// up unlimited / unable to resolve. The inline traffic-limit spec
// (a bare byte quantity) stays legal.

func TestD41ResolveTrafficLimiterMissingErrors(t *testing.T) {
	if _, err := resolveTrafficLimiter("d41-missing-limiter", "traffic limiter"); err == nil {
		t.Fatalf("expected missing traffic limiter to fail")
	} else {
		var notFound *LimiterNotFoundError
		if !errors.As(err, &notFound) || notFound.Name != "d41-missing-limiter" || notFound.Kind != "traffic limiter" {
			t.Fatalf("expected *LimiterNotFoundError naming d41-missing-limiter, got %T %v", err, err)
		}
	}

	// One missing member poisons the whole comma-separated list: the
	// surviving member must not silently carry the service alone
	// ("1024" is a legal inline member, so the failure must name the
	// missing one).
	if _, err := resolveTrafficLimiter("1024,d41-missing-limiter", "traffic limiter"); err == nil {
		t.Fatalf("expected composite with a missing member to fail")
	} else if !strings.Contains(err.Error(), "d41-missing-limiter") {
		t.Fatalf("expected error to name the missing member, got %v", err)
	}

	// Empty reference list is still "no limiter".
	if lim, err := resolveTrafficLimiter("", "traffic limiter"); err != nil || lim != nil {
		t.Fatalf("expected resolveTrafficLimiter(\"\") = (nil, nil), got (%v, %v)", lim, err)
	}
}

func TestD41ResolveTrafficLimiterInlineSpecStillLegal(t *testing.T) {
	// The inline branches build a real traffic limiter, and
	// NewTrafficLimiter dereferences its logger unconditionally: with
	// no default logger registered this must still not panic (the
	// inline branches were dead code until D41-02, so the missing
	// LoggerOption never fired before). No earlier test in this
	// package sets a default logger, so logger.Default() is nil here
	// — the pre-fix code panicked in exactly this test.
	// Pure-numeric inline spec.
	lim, err := resolveTrafficLimiter("1024", "traffic limiter")
	if err != nil {
		t.Fatalf("numeric inline spec must stay legal: %v", err)
	}
	if got := lim.In(context.Background(), "192.0.2.1:1000", corelimiter.ScopeOption(corelimiter.ScopeService)); got == nil || got.Limit() != 1024 {
		t.Fatalf("expected inline service limit 1024, got %#v", got)
	}

	// Byte-quantity inline spec ("10MB") is the same legitimate form.
	lim, err = resolveTrafficLimiter("10MB", "traffic limiter")
	if err != nil {
		t.Fatalf("byte-quantity inline spec must stay legal: %v", err)
	}
	if got := lim.In(context.Background(), "192.0.2.1:1000", corelimiter.ScopeOption(corelimiter.ScopeService)); got == nil || got.Limit() != 10*1024*1024 {
		t.Fatalf("expected inline service limit 10MiB, got %#v", got)
	}
}

func TestD41ResolveConnLimiterMissingErrors(t *testing.T) {
	if _, err := resolveConnLimiter("d41-missing-conn-limiter"); err == nil {
		t.Fatalf("expected missing conn limiter to fail")
	} else {
		var notFound *LimiterNotFoundError
		if !errors.As(err, &notFound) || notFound.Name != "d41-missing-conn-limiter" || notFound.Kind != "conn limiter" {
			t.Fatalf("expected *LimiterNotFoundError naming d41-missing-conn-limiter, got %T %v", err, err)
		}
	}

	if lim, err := resolveConnLimiter(""); err != nil || lim != nil {
		t.Fatalf("expected resolveConnLimiter(\"\") = (nil, nil), got (%v, %v)", lim, err)
	}
}

// d41FakeResolver is a minimal registered resolver for the positive
// control: ParseService must accept a service naming it.
type d41FakeResolver struct{}

func (d41FakeResolver) Resolve(ctx context.Context, network, host string, opts ...coreresolver.Option) ([]net.IP, error) {
	return []net.IP{net.ParseIP("127.0.0.1")}, nil
}

func TestD41ParseServiceMissingLimiterResolverFails(t *testing.T) {
	corelogger.SetDefault(xlogger.Nop())
	registerFloorFakes()

	base := func() *config.ServiceConfig {
		return &config.ServiceConfig{
			Name:     "d41-parse",
			Addr:     "127.0.0.1:0",
			Listener: &config.ListenerConfig{Type: "r217floor"},
			Handler:  &config.HandlerConfig{Type: "r217floor"},
		}
	}

	// Listener traffic limiter naming a deleted limiter fails and
	// names it (typed, so the loader can skip the service).
	cfg := base()
	cfg.Limiter = "d41-missing-limiter"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing traffic limiter to fail")
	} else {
		var notFound *LimiterNotFoundError
		if !errors.As(err, &notFound) || notFound.Name != "d41-missing-limiter" || notFound.Kind != "traffic limiter" {
			t.Fatalf("expected *LimiterNotFoundError (traffic limiter), got %T %v", err, err)
		}
	}

	// Conn limiter: same shape.
	cfg = base()
	cfg.CLimiter = "d41-missing-conn-limiter"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing conn limiter to fail")
	} else {
		var notFound *LimiterNotFoundError
		if !errors.As(err, &notFound) || notFound.Name != "d41-missing-conn-limiter" || notFound.Kind != "conn limiter" {
			t.Fatalf("expected *LimiterNotFoundError (conn limiter), got %T %v", err, err)
		}
	}

	// Handler-side traffic limiter: same shape.
	cfg = base()
	cfg.Handler.Limiter = "d41-missing-handler-limiter"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing handler limiter to fail")
	} else {
		var notFound *LimiterNotFoundError
		if !errors.As(err, &notFound) || notFound.Name != "d41-missing-handler-limiter" || notFound.Kind != "handler limiter" {
			t.Fatalf("expected *LimiterNotFoundError (handler limiter), got %T %v", err, err)
		}
	}

	// Resolver: same shape.
	cfg = base()
	cfg.Resolver = "d41-missing-resolver"
	if _, err := ParseService(cfg); err == nil {
		t.Fatalf("expected ParseService with missing resolver to fail")
	} else {
		var notFound *ResolverNotFoundError
		if !errors.As(err, &notFound) || notFound.Resolver != "d41-missing-resolver" {
			t.Fatalf("expected *ResolverNotFoundError, got %T %v", err, err)
		}
	}

	// Positive controls: a registered limiter / conn limiter /
	// resolver, and a numeric inline traffic limit, all parse fine.
	logger := xlogger.NewLogger(xlogger.OutputOption(io.Discard), xlogger.LevelOption(corelogger.ErrorLevel))
	registry.TrafficLimiterRegistry().Unregister("d41-live-limiter")
	defer registry.TrafficLimiterRegistry().Unregister("d41-live-limiter")
	if err := registry.TrafficLimiterRegistry().Register("d41-live-limiter", xtraffic.NewTrafficLimiter(xtraffic.LimitsOption("$ 10B 10B"), xtraffic.LoggerOption(logger))); err != nil {
		t.Fatalf("register live traffic limiter: %v", err)
	}
	registry.ConnLimiterRegistry().Unregister("d41-live-conn-limiter")
	defer registry.ConnLimiterRegistry().Unregister("d41-live-conn-limiter")
	if err := registry.ConnLimiterRegistry().Register("d41-live-conn-limiter", xconn.NewConnLimiter(xconn.LimitsOption("$ 2"), xconn.LoggerOption(logger))); err != nil {
		t.Fatalf("register live conn limiter: %v", err)
	}
	registry.ResolverRegistry().Unregister("d41-live-resolver")
	defer registry.ResolverRegistry().Unregister("d41-live-resolver")
	if err := registry.ResolverRegistry().Register("d41-live-resolver", d41FakeResolver{}); err != nil {
		t.Fatalf("register live resolver: %v", err)
	}

	cfg = base()
	cfg.Limiter = "d41-live-limiter"
	cfg.CLimiter = "d41-live-conn-limiter"
	cfg.Handler.Limiter = "d41-live-limiter"
	cfg.Resolver = "d41-live-resolver"
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService with registered limiter/resolver must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}

	cfg = base()
	cfg.Limiter = "1024"
	if svc, err := ParseService(cfg); err != nil {
		t.Fatalf("ParseService with numeric inline traffic limit must succeed: %v", err)
	} else if svc != nil {
		_ = svc.Close()
	}
}
