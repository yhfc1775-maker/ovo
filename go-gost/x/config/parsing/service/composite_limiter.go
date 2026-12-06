package service

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/alecthomas/units"
	corelimiter "github.com/go-gost/core/limiter"
	connlimiter "github.com/go-gost/core/limiter/conn"
	trafficlimiter "github.com/go-gost/core/limiter/traffic"
	"github.com/go-gost/core/logger"
	xtraffic "github.com/go-gost/x/limiter/traffic"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// D41-02: a service that names a limiter which is not registered must
// fail to parse instead of starting up unlimited. The registry's Get
// returns a lazy wrapper that is never nil for a non-empty name, so
// the old code could never tell a deleted limiter from a live one —
// and the wrapper's In/Out/Limiter returned nil for a missing name,
// i.e. no limiting at all, silently. The typed error only makes the
// failure machine-readable so the loader can tell a missing-limiter
// parse failure apart from every other parse failure: at load time a
// service that references a deleted limiter is skipped (loudly
// logged) instead of running unlimited, while any other parse error
// still fails the load. Same shape as ChainNotFoundError (D-NEW-07).
type LimiterNotFoundError struct {
	// Kind names the reference slot: "traffic limiter",
	// "conn limiter" or "handler limiter".
	Kind string
	Name string
}

func (e *LimiterNotFoundError) Error() string {
	return fmt.Sprintf("%s %q not found (deleted or never created); refusing to run the service without its limiter", e.Kind, e.Name)
}

// isInlineTrafficLimit reports whether name is a legitimate inline
// traffic-limit spec rather than a registry name: a positive byte
// quantity ("1024", "10MB", "2GB" — units.ParseBase2Bytes). Such specs
// were always resolved inline and stay legal; anything else that is
// not registered is a deleted limiter, not an inline spec.
func isInlineTrafficLimit(name string) bool {
	if v, err := units.ParseBase2Bytes(name); err == nil && v > 0 {
		return true
	}
	return false
}

// inlineLimiterLogger supplies the logger an inline traffic limiter
// needs: NewTrafficLimiter dereferences options.logger unconditionally
// in load/reload, so building one without LoggerOption panics. The
// inline branches were dead code until D41-02 (Get always returned a
// wrapper for a non-empty name), which is why this never fired
// before; now that a numeric/byte-quantity spec really builds an
// inline limiter, the logger must travel with it.
func inlineLimiterLogger() logger.Logger {
	if log := logger.Default(); log != nil {
		return log
	}
	return xlogger.Nop()
}

func resolveTrafficLimiter(names, kind string) (trafficlimiter.TrafficLimiter, error) {
	parts := splitLimiterNames(names)
	if len(parts) == 0 {
		return nil, nil
	}
	if len(parts) == 1 {
		return resolveSingleTrafficLimiter(parts[0], kind)
	}
	limiters := make([]trafficlimiter.TrafficLimiter, 0, len(parts))
	for _, part := range parts {
		lim, err := resolveSingleTrafficLimiter(part, kind)
		if err != nil {
			return nil, err
		}
		limiters = append(limiters, lim)
	}
	if len(limiters) == 0 {
		return nil, nil
	}
	if len(limiters) == 1 {
		return limiters[0], nil
	}
	return &compositeTrafficLimiter{limiters: limiters}, nil
}

func resolveSingleTrafficLimiter(name, kind string) (trafficlimiter.TrafficLimiter, error) {
	if registry.TrafficLimiterRegistry().IsRegistered(name) {
		return registry.TrafficLimiterRegistry().Get(name), nil
	}
	if val, err := strconv.Atoi(name); err == nil && val > 0 {
		return xtraffic.NewTrafficLimiter(
			xtraffic.LimitsOption(fmt.Sprintf("%s %dB %dB", xtraffic.ServiceLimitKey, val, val)),
			xtraffic.LoggerOption(inlineLimiterLogger()),
		), nil
	}
	if isInlineTrafficLimit(name) {
		return xtraffic.NewTrafficLimiter(
			xtraffic.LimitsOption(fmt.Sprintf("%s %s %s", xtraffic.ServiceLimitKey, name, name)),
			xtraffic.LoggerOption(inlineLimiterLogger()),
		), nil
	}
	return nil, &LimiterNotFoundError{Kind: kind, Name: name}
}

func resolveConnLimiter(names string) (connlimiter.ConnLimiter, error) {
	parts := splitLimiterNames(names)
	if len(parts) == 0 {
		return nil, nil
	}
	// A conn limiter has no inline spec form (unlike traffic
	// limiters, where a bare byte quantity is a legal inline limit),
	// so every part must name a registered limiter.
	limiters := make([]connlimiter.ConnLimiter, 0, len(parts))
	for _, part := range parts {
		if !registry.ConnLimiterRegistry().IsRegistered(part) {
			return nil, &LimiterNotFoundError{Kind: "conn limiter", Name: part}
		}
		limiters = append(limiters, registry.ConnLimiterRegistry().Get(part))
	}
	if len(limiters) == 0 {
		return nil, nil
	}
	if len(limiters) == 1 {
		return limiters[0], nil
	}
	return &compositeConnLimiter{limiters: limiters}, nil
}

func splitLimiterNames(names string) []string {
	parts := strings.Split(names, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

type compositeTrafficLimiter struct {
	limiters []trafficlimiter.TrafficLimiter
}

func (l *compositeTrafficLimiter) In(ctx context.Context, key string, opts ...corelimiter.Option) trafficlimiter.Limiter {
	limiters := make([]trafficlimiter.Limiter, 0, len(l.limiters))
	for _, child := range l.limiters {
		if lim := child.In(ctx, key, opts...); lim != nil {
			limiters = append(limiters, lim)
		}
	}
	return newCompositeTrafficChildLimiter(limiters)
}

func (l *compositeTrafficLimiter) Out(ctx context.Context, key string, opts ...corelimiter.Option) trafficlimiter.Limiter {
	limiters := make([]trafficlimiter.Limiter, 0, len(l.limiters))
	for _, child := range l.limiters {
		if lim := child.Out(ctx, key, opts...); lim != nil {
			limiters = append(limiters, lim)
		}
	}
	return newCompositeTrafficChildLimiter(limiters)
}

type compositeTrafficChildLimiter struct {
	limiters []trafficlimiter.Limiter
}

func newCompositeTrafficChildLimiter(limiters []trafficlimiter.Limiter) trafficlimiter.Limiter {
	if len(limiters) == 0 {
		return nil
	}
	if len(limiters) == 1 {
		return limiters[0]
	}
	sort.Slice(limiters, func(i, j int) bool {
		return limiters[i].Limit() < limiters[j].Limit()
	})
	return &compositeTrafficChildLimiter{limiters: limiters}
}

func (l *compositeTrafficChildLimiter) Wait(ctx context.Context, n int) int {
	for _, lim := range l.limiters {
		if v := lim.Wait(ctx, n); v < n {
			n = v
		}
	}
	return n
}

func (l *compositeTrafficChildLimiter) Limit() int {
	if len(l.limiters) == 0 {
		return 0
	}
	return l.limiters[0].Limit()
}

func (l *compositeTrafficChildLimiter) Set(n int) {}

type compositeConnLimiter struct {
	limiters []connlimiter.ConnLimiter
}

func (l *compositeConnLimiter) Limiter(key string) connlimiter.Limiter {
	limiters := make([]connlimiter.Limiter, 0, len(l.limiters))
	for _, child := range l.limiters {
		if lim := child.Limiter(key); lim != nil {
			limiters = append(limiters, lim)
		}
	}
	return newCompositeConnChildLimiter(limiters)
}

type compositeConnChildLimiter struct {
	limiters []connlimiter.Limiter
}

func newCompositeConnChildLimiter(limiters []connlimiter.Limiter) connlimiter.Limiter {
	if len(limiters) == 0 {
		return nil
	}
	if len(limiters) == 1 {
		return limiters[0]
	}
	sort.Slice(limiters, func(i, j int) bool {
		return limiters[i].Limit() < limiters[j].Limit()
	})
	return &compositeConnChildLimiter{limiters: limiters}
}

func (l *compositeConnChildLimiter) Allow(n int) (allowed bool) {
	var i int
	for i = range l.limiters {
		if allowed = l.limiters[i].Allow(n); !allowed {
			break
		}
	}
	if !allowed && i > 0 && n > 0 {
		for _, lim := range l.limiters[:i] {
			lim.Allow(-n)
		}
	}
	return allowed
}

func (l *compositeConnChildLimiter) Limit() int {
	if len(l.limiters) == 0 {
		return 0
	}
	return l.limiters[0].Limit()
}
