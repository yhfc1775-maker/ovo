package resolver

import (
	"crypto/tls"
	"fmt"
	"net"
	"strings"

	"github.com/go-gost/core/logger"
	"github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/internal/plugin"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
	xresolver "github.com/go-gost/x/resolver"
	resolver_plugin "github.com/go-gost/x/resolver/plugin"
)

// ChainNotFoundError is returned by ParseResolver when a nameserver
// names a chain that is not registered.
//
// R1-C (C-R1-04): same shape as ChainNotFoundError (D-NEW-07) in
// parsing/service. The registry's Get returns a lazy wrapper that is
// never nil for a non-empty name, so without this check a missing
// chain only surfaced later as a failed dial on every lookup, with
// the resolver left in place but unable to resolve anything through
// that nameserver. Failing here makes the resolver fail to parse
// (and the loader skip it loudly) instead of silently degrading. No
// chain configured at all is still the legitimate direct-dial case.
// (The type lives here rather than reusing the service package's:
// resolver cannot import service — service-adjacent parsers import
// resolver, not the other way round.)
type ChainNotFoundError struct {
	Chain string
}

func (e *ChainNotFoundError) Error() string {
	return fmt.Sprintf("chain %q not found (deleted or never created); refusing to build the resolver without its nameserver chain", e.Chain)
}

// NoUsableNameserverError is returned by ParseResolver when a
// resolver configured nameservers, but every entry was nil and was
// skipped (P2-2), leaving zero usable nameservers.
//
// R4-P3-03: same fail-closed shape as ChainNotFoundError (C-R1-04).
// Building the resolver anyway would register an empty resolver
// whose Resolve returns (nil, nil) and looks healthy in the panel
// while every lookup silently fails. A resolver with no nameservers
// configured at all (empty list) is still the legitimate case and
// is NOT this error — only "entries were configured but none
// survived the nil skip" fails here.
type NoUsableNameserverError struct {
	Resolver string
	Entries  int
}

func (e *NoUsableNameserverError) Error() string {
	return fmt.Sprintf("resolver %q has %d nameserver(s) configured but none usable (all entries are nil); refusing to build an empty resolver", e.Resolver, e.Entries)
}

func ParseResolver(cfg *config.ResolverConfig) (resolver.Resolver, error) {
	if cfg == nil {
		return nil, nil
	}

	if cfg.Plugin != nil {
		var tlsCfg *tls.Config
		if cfg.Plugin.TLS != nil {
			tlsCfg = &tls.Config{
				ServerName:         cfg.Plugin.TLS.ServerName,
				InsecureSkipVerify: !cfg.Plugin.TLS.Secure,
			}
		}
		switch strings.ToLower(cfg.Plugin.Type) {
		case "http":
			return resolver_plugin.NewHTTPPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TLSConfigOption(tlsCfg),
				plugin.TimeoutOption(cfg.Plugin.Timeout),
			), nil
		default:
			return resolver_plugin.NewGRPCPlugin(
				cfg.Name, cfg.Plugin.Addr,
				plugin.TokenOption(cfg.Plugin.Token),
				plugin.TLSConfigOption(tlsCfg),
			)
		}
	}

	// logger.Default() is nil until the host process registers one
	// (gost's main does so at startup). A caller that never called
	// SetDefault must not panic here (R9-B-01): fall back to a
	// no-op logger. Acquired before the nameserver loop: the nil
	// skip below logs through it (P2-2).
	log := logger.Default()
	if log == nil {
		log = xlogger.Nop()
	}

	var nameservers []xresolver.NameServer
	for i, server := range cfg.Nameservers {
		// P2-2: a null nameserver entry (on-disk JSON null read
		// back as a nil *NameserverConfig) is skipped loudly,
		// never dereferenced. The old code only nil-checked the
		// entry inside the chain branch and dereferenced
		// server.Addr below, so one null entry panicked the agent
		// on every startup: JSON null is valid so the whole-file
		// corrupt-config isolation never fired. StripNilConfigItems
		// now strips nested nils too and heals the persisted file,
		// so a null nameserver no longer reaches here from disk;
		// this guard is defence in depth for a config built in
		// memory, bypassing the heal, so it can never crash-loop.
		if server == nil {
			log.Warnf("skipping nil nameserver entry at index %d in resolver %q (persisted null entry); resolver keeps the remaining nameservers", i, cfg.Name)
			continue
		}
		// R1-C (C-R1-04): a configured nameserver chain that is not
		// registered is an error, not a lazy wrapper that fails
		// every dial (same fail-closed shape as chainGroup,
		// D-NEW-07).
		if strings.TrimSpace(server.Chain) != "" && !registry.ChainRegistry().IsRegistered(server.Chain) {
			return nil, &ChainNotFoundError{Chain: server.Chain}
		}
		nameservers = append(nameservers, xresolver.NameServer{
			Addr:     server.Addr,
			Chain:    registry.ChainRegistry().Get(server.Chain),
			TTL:      server.TTL,
			Timeout:  server.Timeout,
			ClientIP: net.ParseIP(server.ClientIP),
			Prefer:   server.Prefer,
			Hostname: server.Hostname,
			Async:    server.Async,
			Only:     server.Only,
		})
	}

	// R4-P3-03: entries were configured but every one was nil and
	// skipped above, so zero usable nameservers remain. Do not
	// build an empty resolver: its Resolve returns (nil, nil) and
	// it registers as healthy while every lookup silently fails.
	// An empty list (nothing configured at all) is untouched — it
	// keeps the existing behaviour; only "configured but none
	// survived" fails. The loader skips this resolver loudly, in
	// the same shape as ChainNotFoundError.
	if len(cfg.Nameservers) > 0 && len(nameservers) == 0 {
		return nil, &NoUsableNameserverError{Resolver: cfg.Name, Entries: len(cfg.Nameservers)}
	}

	return xresolver.NewResolver(
		nameservers,
		xresolver.LoggerOption(
			log.WithFields(map[string]any{
				"kind":     "resolver",
				"resolver": cfg.Name,
			}),
		),
	)
}
