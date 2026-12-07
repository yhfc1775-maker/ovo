package service

import (
	"fmt"
	"io"
	"runtime"
	"strings"
	"time"

	"github.com/go-gost/core/auth"
	"github.com/go-gost/core/chain"
	"github.com/go-gost/core/handler"
	"github.com/go-gost/core/hop"
	"github.com/go-gost/core/limiter/traffic"
	"github.com/go-gost/core/listener"
	"github.com/go-gost/core/logger"
	"github.com/go-gost/core/observer"
	"github.com/go-gost/core/observer/stats"
	"github.com/go-gost/core/recorder"
	"github.com/go-gost/core/selector"
	"github.com/go-gost/core/service"
	xadmission "github.com/go-gost/x/admission"
	xauth "github.com/go-gost/x/auth"
	xbypass "github.com/go-gost/x/bypass"
	xchain "github.com/go-gost/x/chain"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/parsing"
	admission_parser "github.com/go-gost/x/config/parsing/admission"
	auth_parser "github.com/go-gost/x/config/parsing/auth"
	bypass_parser "github.com/go-gost/x/config/parsing/bypass"
	chain_parser "github.com/go-gost/x/config/parsing/chain"
	hop_parser "github.com/go-gost/x/config/parsing/hop"
	logger_parser "github.com/go-gost/x/config/parsing/logger"
	selector_parser "github.com/go-gost/x/config/parsing/selector"
	"github.com/go-gost/x/internal/connlog"
	tls_util "github.com/go-gost/x/internal/util/tls"
	cache_limiter "github.com/go-gost/x/limiter/traffic/cache"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/metadata"
	mdutil "github.com/go-gost/x/metadata/util"
	xstats "github.com/go-gost/x/observer/stats"
	"github.com/go-gost/x/registry"
	xservice "github.com/go-gost/x/service"
	"github.com/vishvananda/netns"
)

// defaultMinHandlerRetries is the parse-time floor for the handler
// router's retries (F-215-C): a single-candidate service gets at least
// this many retries so a transient first-dial failure (refused/reset/
// resolve failure) is absorbed inside Router.Dial instead of failing
// the user's first connection. It only raises the panel-written value,
// never lowers it, is derived only at parse time, and is not written
// back to the config or service metadata. The listener router has no
// such floor.
const defaultMinHandlerRetries = 2

func ParseService(cfg *config.ServiceConfig) (service.Service, error) {
	if cfg.Listener == nil {
		cfg.Listener = &config.ListenerConfig{}
	}
	if strings.TrimSpace(cfg.Listener.Type) == "" {
		cfg.Listener.Type = "tcp"
	}

	if cfg.Handler == nil {
		cfg.Handler = &config.HandlerConfig{}
	}
	if strings.TrimSpace(cfg.Handler.Type) == "" {
		cfg.Handler.Type = "auto"
	}

	log := logger.Default()
	if log == nil {
		// logger.Default() is nil until the host process registers
		// one (gost's main does so at startup). A caller that never
		// called SetDefault must not panic on the WithFields below
		// (R9-B-01): fall back to a no-op logger.
		log = xlogger.Nop()
	}
	if loggers := logger_parser.List(cfg.Logger, cfg.Loggers...); len(loggers) > 0 {
		log = logger.LoggerGroup(loggers...)
	}

	serviceLogger := log.WithFields(map[string]any{
		"kind":     "service",
		"service":  cfg.Name,
		"listener": cfg.Listener.Type,
		"handler":  cfg.Handler.Type,
	})

	tlsCfg := cfg.Listener.TLS
	if tlsCfg == nil {
		tlsCfg = &config.TLSConfig{}
	}
	tlsConfig, err := tls_util.LoadServerConfig(tlsCfg)
	if err != nil {
		serviceLogger.Error(err)
		return nil, err
	}
	if tlsConfig == nil {
		tlsConfig = parsing.DefaultTLSConfig().Clone()
		tls_util.SetTLSOptions(tlsConfig, tlsCfg.Options)
	}

	authers := auth_parser.List(cfg.Listener.Auther, cfg.Listener.Authers...)
	if len(authers) == 0 {
		if auther := auth_parser.ParseAutherFromAuth(cfg.Listener.Auth); auther != nil {
			authers = append(authers, auther)
		}
	}
	var auther auth.Authenticator
	if len(authers) > 0 {
		auther = xauth.AuthenticatorGroup(authers...)
	}

	admissions := admission_parser.List(cfg.Admission, cfg.Admissions...)

	var sockOpts *chain.SockOpts
	if cfg.SockOpts != nil {
		sockOpts = &chain.SockOpts{
			Mark: cfg.SockOpts.Mark,
		}
	}

	var ppv int
	ifce := cfg.Interface
	var preUp, preDown, postUp, postDown []string
	var ignoreChain bool
	var pStats stats.Stats
	var observerPeriod time.Duration
	var netnsIn, netnsOut string
	var dialTimeout time.Duration

	var limiterRefreshInterval time.Duration
	var limiterCleanupInterval time.Duration
	var limiterScope string

	enableStats := true
	observerPeriod = 5 * time.Second

	if cfg.Metadata != nil {
		md := metadata.NewMetadata(cfg.Metadata)
		ppv = mdutil.GetInt(md, parsing.MDKeyProxyProtocol)
		if v := mdutil.GetString(md, parsing.MDKeyInterface); v != "" {
			ifce = v
		}
		if v := mdutil.GetInt(md, parsing.MDKeySoMark); v > 0 {
			sockOpts = &chain.SockOpts{
				Mark: v,
			}
		}
		preUp = mdutil.GetStrings(md, parsing.MDKeyPreUp)
		preDown = mdutil.GetStrings(md, parsing.MDKeyPreDown)
		postUp = mdutil.GetStrings(md, parsing.MDKeyPostUp)
		postDown = mdutil.GetStrings(md, parsing.MDKeyPostDown)
		// S-01/S-03: 面板纳管的 agent 禁止 service shell hook。
		// preUp/postUp/preDown/postDown 经 /bin/sh -c 以 root 执行，
		// 经面板命令或联邦 peer 下发即为远程 root RCE。面板自身从不设置
		// 这些键，此处 fail-closed 直接拒绝构造。
		if len(preUp) > 0 || len(preDown) > 0 || len(postUp) > 0 || len(postDown) > 0 {
			return nil, fmt.Errorf("service %q: shell hooks (preUp/postUp/preDown/postDown) are disabled on managed agents", cfg.Name)
		}
		ignoreChain = mdutil.GetBool(md, parsing.MDKeyIgnoreChain)

		if md != nil && md.IsExists(parsing.MDKeyEnableStats) {
			enableStats = mdutil.GetBool(md, parsing.MDKeyEnableStats)
		}

		if period := mdutil.GetDuration(md, parsing.MDKeyObserverPeriod, "observePeriod"); period > 0 {
			observerPeriod = period
		}

		netnsIn = mdutil.GetString(md, parsing.MDKeyNetns)
		netnsOut = mdutil.GetString(md, parsing.MDKeyNetnsOut)

		dialTimeout = mdutil.GetDuration(md, parsing.MDKeyDialTimeout)

		limiterRefreshInterval = mdutil.GetDuration(md, parsing.MDKeyLimiterRefreshInterval)
		limiterCleanupInterval = mdutil.GetDuration(md, parsing.MDKeyLimiterCleanupInterval)
		limiterScope = mdutil.GetString(md, parsing.MDKeyLimiterScope)
	}

	if enableStats {
		resetTraffic := true
		if cfg.Metadata != nil {
			md := metadata.NewMetadata(cfg.Metadata)
			if md != nil && md.IsExists(parsing.MDKeyObserverResetTraffic) {
				resetTraffic = mdutil.GetBool(md, parsing.MDKeyObserverResetTraffic)
			}
		}
		pStats = xstats.NewStats(resetTraffic)
	}

	listenerLogger := serviceLogger.WithFields(map[string]any{
		"kind": "listener",
	})

	// D41-05: a configured resolver that is not registered is an
	// error, not a lazy wrapper that fails every lookup with
	// ErrInvalid. Same fail-closed shape as D-NEW-07 chains: the
	// service fails to parse (and the loader skips it loudly) instead
	// of starting up with a router that can never resolve. No
	// resolver configured at all still yields a nil resolver: the
	// legitimate system-default case. Hosts stay unchecked: a missing
	// hosts mapping is harmless (no match = no rewrite).
	if strings.TrimSpace(cfg.Resolver) != "" && !registry.ResolverRegistry().IsRegistered(cfg.Resolver) {
		return nil, fmt.Errorf("service %q: %w", cfg.Name, &ResolverNotFoundError{Resolver: cfg.Resolver})
	}

	routerOpts := []chain.RouterOption{
		chain.TimeoutRouterOption(dialTimeout),
		chain.InterfaceRouterOption(ifce),
		chain.NetnsRouterOption(netnsOut),
		chain.SockOptsRouterOption(sockOpts),
		chain.ResolverRouterOption(registry.ResolverRegistry().Get(cfg.Resolver)),
		chain.HostMapperRouterOption(registry.HostsRegistry().Get(cfg.Hosts)),
		chain.LoggerRouterOption(listenerLogger),
	}
	if !ignoreChain {
		listenerChain, err := chainGroup(cfg.Listener.Chain, cfg.Listener.ChainGroup, serviceLogger)
		if err != nil {
			return nil, fmt.Errorf("service %q: listener chain: %w", cfg.Name, err)
		}
		routerOpts = append(routerOpts,
			chain.ChainRouterOption(listenerChain),
		)
	}

	// A02-001: a service guarded by ovo-no-private gets the dial-point
	// target guard on both of its routers. The handler's pre-dial
	// Bypass.Contains and the router's dial used to resolve the target
	// independently (check via the system resolver, dial via the
	// service resolver / hosts mapper / net dialer), so a rebinding
	// DNS could pass the check with a public answer and land on a
	// private address at dial time. The guard re-validates the final
	// resolved target inside Router.Dial and pins hostnames to the
	// validated IP literal.
	noPrivateGuard := serviceHasNoPrivateBypass(cfg)

	listenerRouter := xchain.NewRouter(routerOpts...)
	if noPrivateGuard {
		listenerRouter.SetDialTargetGuard(xbypass.PinNoPrivateDialTarget)
	}

	var trafficLimiter listener.Option
	if cfg.Limiter != "" {
		lim, err := resolveTrafficLimiter(cfg.Limiter, "traffic limiter")
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", cfg.Name, err)
		}
		trafficLimiter = listener.TrafficLimiterOption(
			cache_limiter.NewCachedTrafficLimiter(
				lim,
				cache_limiter.RefreshIntervalOption(limiterRefreshInterval),
				cache_limiter.CleanupIntervalOption(limiterCleanupInterval),
				cache_limiter.ScopeOption(limiterScope),
			),
		)
	}

	// D41-02: a conn limiter that is not registered is an error, not
	// a lazy wrapper whose Limiter returns nil (i.e. no connection
	// limiting at all). Same fail-closed shape as the traffic limiter
	// above.
	connLim, err := resolveConnLimiter(cfg.CLimiter)
	if err != nil {
		return nil, fmt.Errorf("service %q: %w", cfg.Name, err)
	}

	listenOpts := []listener.Option{
		listener.AddrOption(cfg.Addr),
		listener.RouterOption(listenerRouter),
		listener.AutherOption(auther),
		listener.AuthOption(auth_parser.Info(cfg.Listener.Auth)),
		listener.TLSConfigOption(tlsConfig),
		listener.AdmissionOption(xadmission.AdmissionGroup(admissions...)),
		listener.ConnLimiterOption(connLim),
		listener.ServiceOption(cfg.Name),
		listener.ProxyProtocolOption(ppv),
		listener.StatsOption(pStats),
		listener.NetnsOption(netnsIn),
		listener.LoggerOption(listenerLogger),
	}
	if trafficLimiter != nil {
		listenOpts = append(listenOpts, trafficLimiter)
	}

	if netnsIn != "" {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()

		originNs, err := netns.Get()
		if err != nil {
			return nil, fmt.Errorf("netns.Get(): %v", err)
		}
		defer netns.Set(originNs)

		var ns netns.NsHandle

		if strings.HasPrefix(netnsIn, "/") {
			ns, err = netns.GetFromPath(netnsIn)
		} else {
			ns, err = netns.GetFromName(netnsIn)
		}
		if err != nil {
			return nil, fmt.Errorf("netns.Get(%s): %v", netnsIn, err)
		}
		defer ns.Close()

		if err := netns.Set(ns); err != nil {
			return nil, fmt.Errorf("netns.Set(%s): %v", netnsIn, err)
		}
	}

	var ln listener.Listener
	if rf := registry.ListenerRegistry().Get(cfg.Listener.Type); rf != nil {
		ln = rf(listenOpts...)
	} else {
		return nil, fmt.Errorf("unknown listener: %s", cfg.Listener.Type)
	}

	configured := false
	var ownedClosers []io.Closer
	if cfg.Listener.Metadata == nil {
		cfg.Listener.Metadata = make(map[string]any)
	}
	listenerLogger.Debugf("metadata: %v", cfg.Listener.Metadata)
	if err := ln.Init(metadata.NewMetadata(cfg.Listener.Metadata)); err != nil {
		listenerLogger.Error("init: ", err)
		return nil, err
	}
	defer func() {
		if !configured {
			_ = ln.Close()
			for _, closer := range ownedClosers {
				_ = closer.Close()
			}
		}
	}()

	// Listener initialization binds the port. If handler/TLS/forwarder parsing
	// fails, release it so a reload rollback can restore the previous listener.
	handlerLogger := serviceLogger.WithFields(map[string]any{
		"kind": "handler",
	})

	tlsCfg = cfg.Handler.TLS
	if tlsCfg == nil {
		tlsCfg = &config.TLSConfig{}
	}
	tlsConfig, err = tls_util.LoadServerConfig(tlsCfg)
	if err != nil {
		handlerLogger.Error(err)
		return nil, err
	}
	if tlsConfig == nil {
		tlsConfig = parsing.DefaultTLSConfig().Clone()
		tls_util.SetTLSOptions(tlsConfig, tlsCfg.Options)
	}

	authers = auth_parser.List(cfg.Handler.Auther, cfg.Handler.Authers...)
	if len(authers) == 0 {
		if auther := auth_parser.ParseAutherFromAuth(cfg.Handler.Auth); auther != nil {
			authers = append(authers, auther)
		}
	}

	auther = nil
	if len(authers) > 0 {
		auther = xauth.AuthenticatorGroup(authers...)
	}

	var recorders []recorder.RecorderObject
	for i, r := range cfg.Recorders {
		if r == nil {
			// D-NEW-13: a null recorder entry (on-disk JSON null
			// read back as a nil *RecorderObject) dereferenced
			// r.Metadata below and panicked cold-start
			// LoadLenient — the same shape as D-LANE-NEW-01,
			// which stripped the other nested nils but missed
			// services[].recorders[]. Skip loudly, naming the
			// index and the service, like the D42-01 nil hop.
			serviceLogger.Warnf("skipping nil recorder entry at index %d in service %q (persisted null entry); service keeps the remaining recorders", i, cfg.Name)
			continue
		}
		md := metadata.NewMetadata(r.Metadata)
		recorders = append(recorders, recorder.RecorderObject{
			Recorder: registry.RecorderRegistry().Get(r.Name),
			Record:   r.Record,
			Options: &recorder.Options{
				Direction:       mdutil.GetBool(md, parsing.MDKeyRecorderDirection),
				TimestampFormat: mdutil.GetString(md, parsing.MDKeyRecorderTimestampFormat),
				Hexdump:         mdutil.GetBool(md, parsing.MDKeyRecorderHexdump),
				HTTPBody:        mdutil.GetBool(md, parsing.MDKeyRecorderHTTPBody),
				MaxBodySize:     mdutil.GetInt(md, parsing.MDKeyRecorderHTTPMaxBodySize),
			},
		})
	}

	routerOpts = []chain.RouterOption{
		chain.RetriesRouterOption(max(cfg.Handler.Retries, defaultMinHandlerRetries)),
		chain.TimeoutRouterOption(dialTimeout),
		chain.InterfaceRouterOption(ifce),
		chain.NetnsRouterOption(netnsOut),
		chain.SockOptsRouterOption(sockOpts),
		chain.ResolverRouterOption(registry.ResolverRegistry().Get(cfg.Resolver)),
		chain.HostMapperRouterOption(registry.HostsRegistry().Get(cfg.Hosts)),
		chain.RecordersRouterOption(recorders...),
		chain.LoggerRouterOption(handlerLogger),
	}
	if !ignoreChain {
		handlerChain, err := chainGroup(cfg.Handler.Chain, cfg.Handler.ChainGroup, serviceLogger)
		if err != nil {
			return nil, fmt.Errorf("service %q: handler chain: %w", cfg.Name, err)
		}
		routerOpts = append(routerOpts,
			chain.ChainRouterOption(handlerChain),
		)
	}

	handlerRouter := xchain.NewRouter(routerOpts...)
	if noPrivateGuard {
		handlerRouter.SetDialTargetGuard(xbypass.PinNoPrivateDialTarget)
	}

	// D41-02: the handler-side traffic limiter gets the same
	// fail-closed treatment as the listener-side one (resolveSingle
	// keeps the inline-spec exception: a bare byte quantity such as
	// "1024" is a legal inline limit, not a registry name).
	var handlerLim traffic.TrafficLimiter
	if strings.TrimSpace(cfg.Handler.Limiter) != "" {
		handlerLim, err = resolveSingleTrafficLimiter(cfg.Handler.Limiter, "handler limiter")
		if err != nil {
			return nil, fmt.Errorf("service %q: %w", cfg.Name, err)
		}
	}

	// R1-C (C-R1-01): a rate limiter has no inline spec form, so
	// every name must be registered. Without this check the
	// registry's Get returns a wrapper whose Limiter() is nil and
	// every handler's checkRateLimit lets the connection through,
	// so a service naming a deleted rate limiter silently runs
	// unlimited. Fail here so the loader can skip the service
	// loudly instead (same shape as the traffic/conn limiters
	// above, D41-02).
	if strings.TrimSpace(cfg.RLimiter) != "" && !registry.RateLimiterRegistry().IsRegistered(cfg.RLimiter) {
		return nil, fmt.Errorf("service %q: %w", cfg.Name, &LimiterNotFoundError{Kind: "rate limiter", Name: cfg.RLimiter})
	}

	var h handler.Handler
	if rf := registry.HandlerRegistry().Get(cfg.Handler.Type); rf != nil {
		h = rf(
			handler.RouterOption(handlerRouter),
			handler.AutherOption(auther),
			handler.AuthOption(auth_parser.Info(cfg.Handler.Auth)),
			handler.BypassOption(xbypass.BypassGroup(bypass_parser.List(cfg.Bypass, cfg.Bypasses...)...)),
			handler.TLSConfigOption(tlsConfig),
			handler.RateLimiterOption(registry.RateLimiterRegistry().Get(cfg.RLimiter)),
			handler.TrafficLimiterOption(handlerLim),
			handler.ObserverOption(registry.ObserverRegistry().Get(cfg.Handler.Observer)),
			handler.RecordersOption(recorders...),
			handler.LoggerOption(handlerLogger),
			handler.ServiceOption(cfg.Name),
			handler.NetnsOption(netnsIn),
		)
	} else {
		return nil, fmt.Errorf("unknown handler: %s", cfg.Handler.Type)
	}
	defer func() {
		if !configured {
			if closer, ok := h.(io.Closer); ok {
				_ = closer.Close()
			}
		}
	}()

	if forwarder, ok := h.(handler.Forwarder); ok {
		hop, err := parseForwarder(cfg.Forwarder, serviceLogger)
		if err != nil {
			return nil, err
		}
		if cfg.Forwarder != nil && cfg.Forwarder.Hop == "" && cfg.Forwarder.Name == "" {
			if closer, ok := hop.(io.Closer); ok {
				ownedClosers = append(ownedClosers, closer)
			}
		}
		forwarder.Forward(hop)
	}

	if cfg.Handler.Metadata == nil {
		cfg.Handler.Metadata = make(map[string]any)
	}
	handlerLogger.Debugf("metadata: %v", cfg.Handler.Metadata)
	if err := h.Init(metadata.NewMetadata(cfg.Handler.Metadata)); err != nil {
		handlerLogger.Error("init: ", err)
		return nil, err
	}
	var observer observer.Observer
	// 如果服务名以_tls结尾，则不启用观察器
	if strings.HasSuffix(cfg.Name, "_tls") {
		observer = nil
		fmt.Println("服务名以_tls结尾，跳过观察器启用")
	} else if cfg.Observer != "" {
		observer = registry.ObserverRegistry().Get(cfg.Observer)
	} else if pStats != nil {
		observer = registry.ObserverRegistry().Get("console")
	}

	s := xservice.NewService(cfg.Name, ln, h,
		xservice.OwnedClosersOption(ownedClosers...),
		xservice.AdmissionOption(xadmission.AdmissionGroup(admissions...)),
		xservice.PreUpOption(preUp),
		xservice.PreDownOption(preDown),
		xservice.PostUpOption(postUp),
		xservice.PostDownOption(postDown),
		xservice.RecordersOption(recorders...),
		xservice.StatsOption(pStats),
		xservice.ObserverOption(observer),
		xservice.ObserverPeriodOption(observerPeriod),
		xservice.LoggerOption(serviceLogger),
		// Connlog: the panel marks the forward services it
		// generates for managed relays as node entry points via
		// service metadata "connlogEntryKind"/"connlogEntryID"
		// (internal/connlog is the single mark parser); only those
		// services record inbound connection events. Internal
		// services built elsewhere (tunnel entrypoints, relay
		// binds) never pass this option and stay unrecorded.
		xservice.ConnLogEntryOption(connlogEntryMark(cfg)),
	)

	serviceLogger.Infof("listening on %s/%s", s.Addr().String(), s.Addr().Network())
	configured = true
	return s, nil
}

// connlogEntryMark resolves the panel's connection-log entry
// mark of a service config into the service option pair: whether
// the service is an entry point, and the entry_id its connection
// events carry.
func connlogEntryMark(cfg *config.ServiceConfig) (bool, string) {
	if cfg == nil {
		return false, ""
	}
	mark, ok := connlog.ParseServiceMark(cfg.Name, cfg.Metadata)
	if !ok {
		return false, ""
	}
	return true, mark.ID
}

// serviceHasNoPrivateBypass reports whether the service references
// the built-in ovo-no-private bypass. Name-based detection is exact
// here: bypass_parser.List resolves this name to the built-in
// implementation at parse time (never to a registry wrapper), and a
// handler's Bypass can only come from cfg.Bypass/cfg.Bypasses — no
// handler metadata overrides it.
func serviceHasNoPrivateBypass(cfg *config.ServiceConfig) bool {
	if cfg == nil {
		return false
	}
	if cfg.Bypass == xbypass.NoPrivateBypassName {
		return true
	}
	for _, name := range cfg.Bypasses {
		if name == xbypass.NoPrivateBypassName {
			return true
		}
	}
	return false
}

func parseForwarder(cfg *config.ForwarderConfig, log logger.Logger) (hop.Hop, error) {
	if cfg == nil {
		return nil, nil
	}

	hopName := cfg.Hop
	if hopName == "" {
		hopName = cfg.Name
	}
	if hopName != "" {
		// R1-C (C-R1-02): same fail-closed shape as ParseChain
		// (D41-05): a missing hop is an error, not a lazy wrapper
		// whose Select returns nil on every forward.
		if !registry.HopRegistry().IsRegistered(hopName) {
			return nil, &chain_parser.HopNotFoundError{Hop: hopName, Kind: "forwarder"}
		}
		return registry.HopRegistry().Get(hopName), nil
	}

	hc := config.HopConfig{
		Name:     cfg.Name,
		Selector: cfg.Selector,
	}
	for i, node := range cfg.Nodes {
		if node == nil {
			// D-LANE-NEW-02: a null forwarder node entry was
			// silently dropped; name it (index) so an admin can
			// see the entry was dropped instead of assuming the
			// node table is intact. (Forwarder configs carry no
			// name — the CLI builds them with Nodes only — so
			// the index is the identifier.)
			log.Warnf("skipping nil node entry at index %d in service forwarder (persisted null entry); forwarder keeps the remaining nodes", i)
			continue
		}

		filter := node.Filter
		if filter == nil {
			if node.Protocol != "" || node.Host != "" || node.Path != "" {
				filter = &config.NodeFilterConfig{
					Protocol: node.Protocol,
					Host:     node.Host,
					Path:     node.Path,
				}
			}
		}

		httpCfg := node.HTTP
		if node.Auth != nil {
			if httpCfg == nil {
				httpCfg = &config.HTTPNodeConfig{}
			}
			if httpCfg.Auth == nil {
				httpCfg.Auth = node.Auth
			}
		}
		hc.Nodes = append(hc.Nodes, &config.NodeConfig{
			Name:     node.Name,
			Addr:     node.Addr,
			Network:  node.Network,
			Bypass:   node.Bypass,
			Bypasses: node.Bypasses,
			Filter:   filter,
			Matcher:  node.Matcher,
			HTTP:     httpCfg,
			TLS:      node.TLS,
			Metadata: node.Metadata,
		})
	}
	return hop_parser.ParseHop(&hc, log)
}

// ChainNotFoundError is returned by chainGroup when a service names a
// chain that is not registered.
//
// D-NEW-07: the fail-closed behaviour is unchanged — ParseService still
// fails for a missing chain (see dnew07_failclosed_test.go), and the
// message text is identical. The typed error only makes the failure
// machine-readable so the loader can tell a missing-chain parse
// failure apart from every other parse failure: at load time a service
// that references a deleted chain is skipped (loudly logged) instead
// of failing the whole config load and taking the agent down with it,
// while any other parse error still fails the load.
type ChainNotFoundError struct {
	Chain string
}

func (e *ChainNotFoundError) Error() string {
	return fmt.Sprintf("chain %q not found (deleted or never created); refusing to fall back to direct dial", e.Chain)
}

// ResolverNotFoundError is returned by ParseService when a service
// names a resolver that is not registered.
//
// D41-05: same shape as ChainNotFoundError (D-NEW-07). The registry's
// Get returns a lazy wrapper that is never nil for a non-empty name,
// so without this check a missing resolver only surfaced later as an
// ErrInvalid on every lookup, with the service left listening but
// unable to resolve anything. Failing here makes the service fail to
// parse (and the loader skip it loudly) instead of silently
// degrading. No resolver configured at all is still the legitimate
// system-default case.
type ResolverNotFoundError struct {
	Resolver string
}

func (e *ResolverNotFoundError) Error() string {
	return fmt.Sprintf("resolver %q not found (deleted or never created); refusing to run the service without its resolver", e.Resolver)
}

// chainGroup resolves a service's configured chain(s) to a chainer.
//
// D-NEW-07: a configured chain name that is not registered is an
// error, not a nil chain. The registry's Get returns a lazy wrapper
// that is never nil for a non-empty name, so the old nil check could
// never fire — and a missing chain only surfaced later as an "empty
// route" on every dial, with the service left listening but broken.
// Failing here makes the service fail to parse (create/update/resume
// and startup load all report the missing chain by name) instead of
// silently degrading. No chain configured at all still yields
// (nil, nil): that is the legitimate direct-dial case.
func chainGroup(name string, group *config.ChainGroupConfig, log logger.Logger) (chain.Chainer, error) {
	var chains []chain.Chainer
	var sel selector.Selector[chain.Chainer]

	if strings.TrimSpace(name) != "" {
		if !registry.ChainRegistry().IsRegistered(name) {
			return nil, &ChainNotFoundError{Chain: name}
		}
		chains = append(chains, registry.ChainRegistry().Get(name))
	}
	if group != nil {
		for i, s := range group.Chains {
			if strings.TrimSpace(s) == "" {
				// D-LANE-NEW-02: an empty chain name in the
				// group was silently dropped; name it (index)
				// so an admin can see the entry was dropped
				// instead of assuming the chain group is intact.
				if log != nil {
					log.Warnf("skipping empty chain entry at index %d in chain group (empty name); service keeps the remaining chains", i)
				}
				continue
			}
			if !registry.ChainRegistry().IsRegistered(s) {
				return nil, &ChainNotFoundError{Chain: s}
			}
			chains = append(chains, registry.ChainRegistry().Get(s))
		}
		sel = selector_parser.ParseChainSelector(group.Selector)
	}
	if len(chains) == 0 {
		return nil, nil
	}

	if sel == nil {
		sel = selector_parser.DefaultChainSelector()
	}

	return xchain.NewChainGroup(chains...).
		WithSelector(sel), nil
}
