package loader

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/go-gost/core/logger"
	"github.com/go-gost/core/resolver"
	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/parsing"
	admission_parser "github.com/go-gost/x/config/parsing/admission"
	auth_parser "github.com/go-gost/x/config/parsing/auth"
	bypass_parser "github.com/go-gost/x/config/parsing/bypass"
	chain_parser "github.com/go-gost/x/config/parsing/chain"
	hop_parser "github.com/go-gost/x/config/parsing/hop"
	hosts_parser "github.com/go-gost/x/config/parsing/hosts"
	ingress_parser "github.com/go-gost/x/config/parsing/ingress"
	limiter_parser "github.com/go-gost/x/config/parsing/limiter"
	logger_parser "github.com/go-gost/x/config/parsing/logger"
	node_parser "github.com/go-gost/x/config/parsing/node"
	observer_parser "github.com/go-gost/x/config/parsing/observer"
	recorder_parser "github.com/go-gost/x/config/parsing/recorder"
	resolver_parser "github.com/go-gost/x/config/parsing/resolver"
	router_parser "github.com/go-gost/x/config/parsing/router"
	sd_parser "github.com/go-gost/x/config/parsing/sd"
	service_parser "github.com/go-gost/x/config/parsing/service"
	"github.com/go-gost/x/internal/idle"
	"github.com/go-gost/x/internal/reap"
	"github.com/go-gost/x/registry"
)

var (
	defaultLoader *loader = &loader{}
)

func Load(cfg *config.Config) error {
	return defaultLoader.Load(cfg)
}

// LoadLenient is the cold-start entry point: like Load, but a
// single-line parse error in the resolver, hop, chain or service
// section is skipped loudly instead of failing the load. Only
// program.Start uses it; Reload keeps strict Load so a bad line
// still fails the reload and the previous config is restored.
func LoadLenient(cfg *config.Config) error {
	return defaultLoader.LoadLenient(cfg)
}

// unloadService 注销服务前先把其 stats 里尚未被周期采样换出的尾
// 量交进全局流量管理器：换代/回滚卸载旧服务时旧 stats 对象随服务
// 一并丢弃，不先 FlushTraffic 则每被换代服务最后一截（不足一个
// 采样周期）的流量静默丢失（审计 A-T-03；停机路径的同款承接见
// program.stopRuntime）。接口断言与 stopRuntime 同款，不引依赖；
// 默认服务实现另在 Close 自身收口（x/service），此处为卸载点的
// 显式承接，覆盖一切实现 FlushTraffic 的服务类型，重复换出恒零。
func unloadService(name string) {
	if svc := registry.ServiceRegistry().Get(name); svc != nil {
		if flusher, ok := svc.(interface{ FlushTraffic() }); ok {
			flusher.FlushTraffic()
		}
	}
	registry.ServiceRegistry().Unregister(name)
}

// Reload replaces the runtime and commits the config only after it starts.
// The caller must hold config.LockMutation, including while parsing cfg, so the
// rollback snapshot includes every previously acknowledged runtime command.
// Failed loads can partially replace registries and bind listeners; always
// rebuild the last successful snapshot before returning an error.
func Reload(cfg *config.Config, run func(*config.Config) error) error {
	previous := config.Global()
	if err := apply(cfg, run); err != nil {
		// A failed partial load may have left both old and new listeners behind.
		for name := range registry.ServiceRegistry().GetAll() {
			unloadService(name)
		}
		// D42-02: the rollback restores the previous config LENIENTLY.
		// The new config must pass strict Load (that is what failed
		// the reload), but the previous config is the last-known-good
		// runtime state — it was already proven loadable at cold
		// start, leniently if it contains a skipped line. Restoring
		// it strictly would fail on exactly that line and leave the
		// agent with no services at all; restoring it leniently
		// reproduces the state that was running before the reload.
		if rollbackErr := applyLenient(previous, run); rollbackErr != nil {
			return fmt.Errorf("reload failed: %w; restore previous config failed: %v", err, rollbackErr)
		}
		return fmt.Errorf("reload failed (previous config restored): %w", err)
	}
	config.Set(cfg)
	return nil
}

func apply(cfg *config.Config, run func(*config.Config) error) error {
	if err := Load(cfg); err != nil {
		return err
	}
	return run(cfg)
}

// applyLenient is apply for the rollback path: same as apply, but the
// config loads leniently (see Reload above). Only the rollback uses
// it; new configs always go through strict apply.
func applyLenient(cfg *config.Config, run func(*config.Config) error) error {
	if err := LoadLenient(cfg); err != nil {
		return err
	}
	return run(cfg)
}

type loader struct{}

// applyIdleWindow publishes the panel's per-node no-progress
// teardown window (service metadata "idleTimeout") to the
// forwarding plane (internal/idle). The panel writes the same
// node-level value into every service it generates for a node; the
// scan takes the maximum, so a partially annotated config can only
// ever widen the window, never narrow it below the node's setting.
// No service carrying the key leaves the teardown disabled (the
// default). Load is the single funnel for initial load, reload and
// reload-rollback, so the published window always matches the
// config actually in force.
func applyIdleWindow(cfg *config.Config) {
	if cfg == nil {
		idle.Set(0)
		reap.Set(0, 0, 0)
		return
	}
	metadatas := make([]map[string]any, 0, len(cfg.Services))
	for _, svc := range cfg.Services {
		if svc == nil {
			continue
		}
		metadatas = append(metadatas, svc.Metadata)
	}
	idle.Publish(metadatas)
	// The reaper settings (internal/reap) publish through the
	// same funnel and scan; see config.publishIdleWindow.
	reap.Publish(metadatas)
}

func (l *loader) Load(cfg *config.Config) error {
	return l.load(cfg, false)
}

// LoadLenient loads cfg like Load, but a single-line parse error in
// the resolver, hop, chain or service section is skipped loudly
// (ERROR log naming the line and the cause) instead of failing the
// load. Only program.Start (cold start) uses it: there is no
// previous config to roll back to, so one poisoned line must not
// take the whole agent down (D42-02). Reload (SIGHUP / API) keeps
// using strict Load, so a bad line still fails the reload and the
// previous config is restored — a panel push with one bad service
// must come back as a failure, not a silent drop.
func (l *loader) LoadLenient(cfg *config.Config) error {
	return l.load(cfg, true)
}

func (l *loader) load(cfg *config.Config, lenient bool) error {
	applyIdleWindow(cfg)

	logCfg := cfg.Log
	if logCfg == nil {
		logCfg = &config.LogConfig{}
	}
	logger.SetDefault(logger_parser.ParseLogger(&config.LoggerConfig{Log: logCfg}))

	tlsCfg, err := parsing.BuildDefaultTLSConfig(cfg.TLS)
	if err != nil {
		// D42-02: deliberately NOT skipped — this is the global
		// default TLS config, not a single config line; a bad one
		// poisons every service, so it still fails the load.
		return err
	}
	parsing.SetDefaultTLSConfig(tlsCfg)

	if skippedServiceGeneric, err := register(cfg, lenient); err != nil {
		return err
	} else if lenient && skippedServiceGeneric > 0 {
		// D42-02 guard: leniency is per-line, not a blanket
		// swallow. If a generic (malformed, non-typed) skip
		// happened in the SERVICE section and no service could
		// be loaded while services were configured, the config
		// is unusable and the agent must not start and advertise
		// a ready node — TestAgentStartupAndFailedReloadPreservePanelRules
		// pins this ("startup errors must exit"). Typed-only
		// skips (e.g. every service referencing a deleted
		// chain) still start empty: the config is well-formed
		// but stale, and the panel must be able to reconnect
		// and push a fresh one (D-NEW-07).
		// D42B-02: ONLY service-section generic skips count
		// here. A generic skip in the resolver/hop/chain
		// section says nothing about why zero services loaded:
		// all services paused (skipped before ParseService) or
		// all services typed-skipped (ghost chain) plus one bad
		// hop line must still start empty — otherwise the
		// guard refuses a cold start the panel can no longer
		// fix (paused services cannot be unpaused while the
		// agent Fatal-loops and loses panel contact).
		// F1-D-NEW-01: count only services actually attempted to
		// parse, and refuse only when the empty state is entirely
		// attributable to malformed lines. A paused service is
		// skipped before ParseService (register, service section)
		// and an empty-name service is dropped by skipEmptyName,
		// so neither was ever attempted — counting them in want
		// let "1 paused + 1 malformed service, zero good
		// services" trip the guard and Fatal-loop the agent,
		// contradicting the D42B-02 intent above (the panel is
		// the only channel that can unpause / push a fresh
		// config, and it is unreachable while the agent
		// Fatal-loops). The same holds for a typed-skipped
		// service (ghost chain/limiter/resolver/hop): it was
		// attempted but skipped for a stale reference, not a
		// malformed line — with zero loaded, attempted =
		// typed + generic, so want == skippedServiceGeneric is
		// exactly "no service was typed-skipped", and a ghost
		// service beside a malformed one also starts empty
		// (findings F1-D-NEW-01, "等价" formulation). Only when
		// every attempted service failed on a malformed line,
		// with no paused / empty-name / typed remainder, is the
		// config unusable and the start refused. Note the
		// want-only change alone does NOT fix the paused+bad
		// combination — the bad service itself was attempted, so
		// want is still 1 — the pre-parse-skip condition is what
		// unblocks it (verified: new tests still FAILed on the
		// want-only edit, see work-d/fixd-wantonly.log).
		want := 0
		skippedBeforeParse := 0
		for _, svc := range cfg.Services {
			if svc == nil {
				continue
			}
			if strings.TrimSpace(svc.Name) == "" {
				skippedBeforeParse++
				continue
			}
			if paused, _ := svc.Metadata["paused"].(bool); paused {
				skippedBeforeParse++
				continue
			}
			want++
		}
		if want > 0 && want == skippedServiceGeneric && skippedBeforeParse == 0 && len(registry.ServiceRegistry().GetAll()) == 0 {
			return fmt.Errorf("D42-02: cold start skipped %d single-line parse error(s) in the service section but no service could be loaded; refusing to start with an unusable config", skippedServiceGeneric)
		}
	}

	return nil
}

// parseResolverSafe parses one resolver config, converting a panic
// inside the parse into a skip decision instead of crashing the
// agent (P2-2 backstop): a resolver whose parse panics — e.g. a
// poisoned on-disk entry the parser did not anticipate — must be
// isolated loudly like a ChainNotFoundError, never Fatal-loop the
// agent. The startup/SIGHUP/API-reload paths all funnel through
// Load, so this one recover covers every load path; the API's
// create/update resolver path is separately covered by gin.Recovery
// (x/api/api.go). The parse func is a parameter so tests can drive
// the panic path with a stub; production passes
// resolver_parser.ParseResolver.
func parseResolverSafe(cfg *config.ResolverConfig, parse func(*config.ResolverConfig) (resolver.Resolver, error)) (r resolver.Resolver, err error, panicked bool) {
	defer func() {
		if rec := recover(); rec != nil {
			name := ""
			if cfg != nil {
				name = cfg.Name
			}
			r = nil
			err = fmt.Errorf("resolver %q panicked during parse: %v", name, rec)
			panicked = true
		}
	}()
	r, err = parse(cfg)
	return r, err, false
}

// register parses every config section into its registry.
//
// D42-02: when lenient is true (cold start only, via LoadLenient),
// a single-line parse error in the resolver, hop, chain or service
// section is skipped loudly (ERROR log naming the line and the
// cause) and the rest of the config still loads — on cold start
// there is no previous config to roll back to, so one poisoned line
// must not take the whole agent down. When lenient is false
// (Reload: SIGHUP / API), those same errors fail the load so the
// caller rolls back to the previous config — a panel push with one
// bad service must come back as a failure, not a silent drop
// (TestAgentStartupAndFailedReloadPreservePanelRules pins this).
// This is the same skip-loudly family as D-NEW-07, D41-02, D41-05,
// C-R1-0x, C-R2-01 and P2-1/P2-2, extended from the NotFound typed
// errors to every Parse* error in those four sections — but only in
// lenient mode. The parsers themselves stay fail-closed.
//
// Deliberately NOT skipped in either mode (still fail the load):
//   - BuildDefaultTLSConfig failure (in Load above): the global
//     default TLS config, not a single line — a bad one poisons
//     every service.
//   - Registry Register duplicate errors: the self-heal pass
//     (HealPersistedConfig) already dedupes 17 kinds before the
//     loader runs, so a duplicate reaching here is structural.
//   - Nil config items ("X config is nil"): the self-heal pass
//     (StripNilConfigItems) already strips them first, so one
//     reaching here means the heal was bypassed and must fail
//     loudly instead of being silently dropped.
//
// D-NEW-14: an empty-name top-level entry was silently dropped —
// registry.Register("") returns nil without storing — and no log
// anywhere said so, so an admin hand-editing the config could not
// tell the entry had vanished (contrast chains[].hops[], whose empty
// name is logged by the chain parser). Name the entry (index +
// section) and skip it. Called after the R19-F02 nil check in every
// section loop of register(); load() sets the default logger before
// register() runs, so logger.Default() is non-nil here.
func skipEmptyName(kind string, index int, name string) bool {
	if strings.TrimSpace(name) != "" {
		return false
	}
	logger.Default().Warnf("skipping %s config at index %d with empty name (entry cannot be referenced and is dropped by the registry)", kind, index)
	return true
}

func register(cfg *config.Config, lenient bool) (serviceGenericSkips int, err error) {
	// D-LANE-NEW-01: whole-path backstop, same caliber as the
	// resolver's parseResolverSafe — a panic anywhere in register
	// (a poisoned entry a parser did not anticipate) must come back
	// as a named error instead of killing the agent process with a
	// SIGSEGV and no error return. The parsers' own nil guards are
	// the first line of defence; this covers inputs they did not
	// anticipate. Unlike the resolver path the load cannot safely
	// continue mid-register (registries are half-repopulated by the
	// time a panic fires), so the panic fails the load loudly
	// rather than skipping one line.
	defer func() {
		if rec := recover(); rec != nil {
			serviceGenericSkips = 0
			err = fmt.Errorf("register panicked during config load: %v", rec)
			if log := logger.Default(); log != nil {
				log.Errorf("register panicked during config load, aborting load: %v", rec)
			}
		}
	}()
	if cfg == nil {
		return 0, nil
	}

	for name := range registry.LoggerRegistry().GetAll() {
		registry.LoggerRegistry().Unregister(name)
	}
	for i, loggerCfg := range cfg.Loggers {
		// R19-F02: nil 项显式报错（与 services 的 "service config is nil"
		// 同口径），不得 panic；落盘毒化文件由启动自愈先剥离 nil。
		if loggerCfg == nil {
			return 0, fmt.Errorf("logger config is nil")
		}
		if skipEmptyName("logger", i, loggerCfg.Name) {
			continue
		}
		if err := registry.LoggerRegistry().Register(loggerCfg.Name, logger_parser.ParseLogger(loggerCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.AutherRegistry().GetAll() {
		registry.AutherRegistry().Unregister(name)
	}
	for i, autherCfg := range cfg.Authers {
		// R19-F02: nil 项显式报错，不得 panic。
		if autherCfg == nil {
			return 0, fmt.Errorf("auther config is nil")
		}
		if skipEmptyName("auther", i, autherCfg.Name) {
			continue
		}
		if err := registry.AutherRegistry().Register(autherCfg.Name, auth_parser.ParseAuther(autherCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.AdmissionRegistry().GetAll() {
		registry.AdmissionRegistry().Unregister(name)
	}
	for i, admissionCfg := range cfg.Admissions {
		// R19-F02: nil 项显式报错，不得 panic。
		if admissionCfg == nil {
			return 0, fmt.Errorf("admission config is nil")
		}
		if skipEmptyName("admission", i, admissionCfg.Name) {
			continue
		}
		if err := registry.AdmissionRegistry().Register(admissionCfg.Name, admission_parser.ParseAdmission(admissionCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.BypassRegistry().GetAll() {
		registry.BypassRegistry().Unregister(name)
	}
	for i, bypassCfg := range cfg.Bypasses {
		// R19-F02: nil 项显式报错，不得 panic。
		if bypassCfg == nil {
			return 0, fmt.Errorf("bypass config is nil")
		}
		if skipEmptyName("bypass", i, bypassCfg.Name) {
			continue
		}
		if err := registry.BypassRegistry().Register(bypassCfg.Name, bypass_parser.ParseBypass(bypassCfg)); err != nil {
			return 0, err
		}
	}
	// FIX2-C #8: built-in bypasses (ovo-no-private) must survive the
	// unregister-all above on every (re)load; a config-defined bypass
	// of the same name takes precedence (see RegisterBuiltinBypasses).
	bypass_parser.RegisterBuiltinBypasses()

	for name := range registry.ResolverRegistry().GetAll() {
		registry.ResolverRegistry().Unregister(name)
	}
	// R1-C (C-R1-04): resolvers are parsed before chains (hops and
	// chains both need resolvers registered first), so a nameserver
	// chain that only exists in the config being loaded is not in
	// the registry yet. Seed the registry with lazy wrappers for
	// every chain name in this config so ParseResolver's
	// IsRegistered check sees config-defined chains; the chain
	// section below unregisters all of these seeds and registers
	// the real parsed chains. A chain that fails to parse there
	// leaves its resolver with the same dead wrapper it had before
	// this check existed. On reload the old chains are still
	// registered here, so the seed is a no-op duplicate.
	for _, chainCfg := range cfg.Chains {
		// D-NEW-14: an empty-name chain is not seeded here; the
		// chain section below names it once (index + kind) when
		// it skips the entry, so this loop stays silent to avoid
		// logging the same dropped entry twice.
		if chainCfg == nil || strings.TrimSpace(chainCfg.Name) == "" {
			continue
		}
		_ = registry.ChainRegistry().Register(chainCfg.Name, registry.ChainRegistry().Get(chainCfg.Name))
	}
	for i, resolverCfg := range cfg.Resolvers {
		// R19-F02: nil 项显式报错，不得 panic。
		if resolverCfg == nil {
			return 0, fmt.Errorf("resolver config is nil")
		}
		if skipEmptyName("resolver", i, resolverCfg.Name) {
			continue
		}
		r, err, panicked := parseResolverSafe(resolverCfg, resolver_parser.ParseResolver)
		if panicked {
			// P2-2 backstop: a resolver whose parse panics is
			// isolated like a missing-chain resolver (skip loudly,
			// load the rest) instead of killing the agent on
			// every boot. The parse itself must not panic for any
			// known input after the ParseResolver nil skip; this
			// is the defence for inputs the parser did not
			// anticipate.
			logger.Default().Errorf("skipping resolver %q: %v; resolver will not be loaded", resolverCfg.Name, err)
			continue
		}
		if err != nil {
			// R1-C (C-R1-04): a resolver whose nameserver
			// references a deleted chain must not fail the whole
			// load at startup (same leftover shape as the ghost
			// chain/service: the on-disk config may predate the
			// delete-time refusal). Skip just that resolver,
			// loudly, and load the rest.
			var chainNotFound *resolver_parser.ChainNotFoundError
			var noUsableNameserver *resolver_parser.NoUsableNameserverError
			if errors.As(err, &chainNotFound) {
				logger.Default().Errorf("skipping resolver %q: references missing chain %q (deleted or never created); resolver will not be loaded", resolverCfg.Name, chainNotFound.Chain)
				continue
			}
			// R4-P3-03: a resolver whose nameservers are all nil
			// must be skipped loudly like a missing-chain resolver,
			// not fail the whole load — a poisoned on-disk entry
			// must never take the agent down at startup.
			if errors.As(err, &noUsableNameserver) {
				logger.Default().Errorf("skipping resolver %q: %d nameserver(s) configured but none usable (all entries are nil); resolver will not be loaded", resolverCfg.Name, noUsableNameserver.Entries)
				continue
			}
			// D42-02 (lenient/cold-start only): any other
			// single-line ParseResolver error is skipped loudly
			// in the same shape — on cold start there is no
			// previous config to roll back to, so one bad
			// resolver must not take the whole agent down.
			// The fail-closed parse itself is untouched:
			// ParseResolver still errors, the loader just
			// isolates the bad line instead of failing the
			// load. In strict mode (Reload) the error fails
			// the load so the caller rolls back.
			if lenient {
				// D42B-02: NOT counted — only service-section
				// generic skips feed the D42-02 cold-start
				// guard in load(); a bad resolver/hop/chain
				// line must not refuse a start whose services
				// were all paused or typed-skipped.
				logger.Default().Errorf("skipping resolver %q: %v; resolver will not be loaded", resolverCfg.Name, err)
				continue
			}
			return 0, err
		}
		if err := registry.ResolverRegistry().Register(resolverCfg.Name, r); err != nil {
			return 0, err
		}
	}

	for name := range registry.HostsRegistry().GetAll() {
		registry.HostsRegistry().Unregister(name)
	}
	for i, hostsCfg := range cfg.Hosts {
		// R19-F02: nil 项显式报错，不得 panic。
		if hostsCfg == nil {
			return 0, fmt.Errorf("hosts config is nil")
		}
		if skipEmptyName("hosts", i, hostsCfg.Name) {
			continue
		}
		if err := registry.HostsRegistry().Register(hostsCfg.Name, hosts_parser.ParseHostMapper(hostsCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.IngressRegistry().GetAll() {
		registry.IngressRegistry().Unregister(name)
	}
	for i, ingressCfg := range cfg.Ingresses {
		// R19-F02: nil 项显式报错，不得 panic。
		if ingressCfg == nil {
			return 0, fmt.Errorf("ingress config is nil")
		}
		if skipEmptyName("ingress", i, ingressCfg.Name) {
			continue
		}
		if err := registry.IngressRegistry().Register(ingressCfg.Name, ingress_parser.ParseIngress(ingressCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.RouterRegistry().GetAll() {
		registry.RouterRegistry().Unregister(name)
	}
	for i, routerCfg := range cfg.Routers {
		// R19-F02: nil 项显式报错，不得 panic。
		if routerCfg == nil {
			return 0, fmt.Errorf("router config is nil")
		}
		if skipEmptyName("router", i, routerCfg.Name) {
			continue
		}
		if err := registry.RouterRegistry().Register(routerCfg.Name, router_parser.ParseRouter(routerCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.SDRegistry().GetAll() {
		registry.SDRegistry().Unregister(name)
	}
	for i, sdCfg := range cfg.SDs {
		// R19-F02: nil 项显式报错，不得 panic。
		if sdCfg == nil {
			return 0, fmt.Errorf("sd config is nil")
		}
		if skipEmptyName("sd", i, sdCfg.Name) {
			continue
		}
		if err := registry.SDRegistry().Register(sdCfg.Name, sd_parser.ParseSD(sdCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.ObserverRegistry().GetAll() {
		registry.ObserverRegistry().Unregister(name)
	}
	for i, observerCfg := range cfg.Observers {
		// R19-F02: nil 项显式报错，不得 panic。
		if observerCfg == nil {
			return 0, fmt.Errorf("observer config is nil")
		}
		if skipEmptyName("observer", i, observerCfg.Name) {
			continue
		}
		if err := registry.ObserverRegistry().Register(observerCfg.Name, observer_parser.ParseObserver(observerCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.RecorderRegistry().GetAll() {
		registry.RecorderRegistry().Unregister(name)
	}
	for i, recorderCfg := range cfg.Recorders {
		// R19-F02: nil 项显式报错，不得 panic。
		if recorderCfg == nil {
			return 0, fmt.Errorf("recorder config is nil")
		}
		if skipEmptyName("recorder", i, recorderCfg.Name) {
			continue
		}
		if err := registry.RecorderRegistry().Register(recorderCfg.Name, recorder_parser.ParseRecorder(recorderCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.TrafficLimiterRegistry().GetAll() {
		registry.TrafficLimiterRegistry().Unregister(name)
	}
	for i, limiterCfg := range cfg.Limiters {
		// R19-F02: nil 项显式报错，不得 panic。
		if limiterCfg == nil {
			return 0, fmt.Errorf("limiter config is nil")
		}
		if skipEmptyName("limiter", i, limiterCfg.Name) {
			continue
		}
		if err := registry.TrafficLimiterRegistry().Register(limiterCfg.Name, limiter_parser.ParseTrafficLimiter(limiterCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.ConnLimiterRegistry().GetAll() {
		registry.ConnLimiterRegistry().Unregister(name)
	}
	for i, limiterCfg := range cfg.CLimiters {
		// R19-F02: nil 项显式报错，不得 panic。
		if limiterCfg == nil {
			return 0, fmt.Errorf("conn limiter config is nil")
		}
		if skipEmptyName("conn limiter", i, limiterCfg.Name) {
			continue
		}
		if err := registry.ConnLimiterRegistry().Register(limiterCfg.Name, limiter_parser.ParseConnLimiter(limiterCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.RateLimiterRegistry().GetAll() {
		registry.RateLimiterRegistry().Unregister(name)
	}
	for i, limiterCfg := range cfg.RLimiters {
		// R19-F02: nil 项显式报错，不得 panic。
		if limiterCfg == nil {
			return 0, fmt.Errorf("rate limiter config is nil")
		}
		if skipEmptyName("rate limiter", i, limiterCfg.Name) {
			continue
		}
		if err := registry.RateLimiterRegistry().Register(limiterCfg.Name, limiter_parser.ParseRateLimiter(limiterCfg)); err != nil {
			return 0, err
		}
	}

	for name := range registry.HopRegistry().GetAll() {
		registry.HopRegistry().Unregister(name)
	}
	for i, hopCfg := range cfg.Hops {
		// R19-F02: nil 项显式报错，不得 panic。
		if hopCfg == nil {
			return 0, fmt.Errorf("hop config is nil")
		}
		if skipEmptyName("hop", i, hopCfg.Name) {
			continue
		}
		hop, err := hop_parser.ParseHop(hopCfg, logger.Default())
		if err != nil {
			// R1-C (C-R1-03): a hop whose node names a deleted
			// resolver must not fail the whole load at startup
			// (same leftover shape as the ghost chain/service:
			// the on-disk config may predate the delete-time
			// refusal). Skip just that hop, loudly, and load the
			// rest. Chains naming the skipped hop are skipped in
			// turn by the HopNotFoundError branch below.
			var resolverNotFound *node_parser.ResolverNotFoundError
			if errors.As(err, &resolverNotFound) {
				logger.Default().Errorf("skipping hop %q: references missing resolver %q (deleted or never created); hop will not be loaded", hopCfg.Name, resolverNotFound.Resolver)
				continue
			}
			// D42-02 (lenient/cold-start only): any other
			// single-line ParseHop error is skipped loudly in
			// the same shape — see the resolver section above
			// for why one bad line must not fail the whole
			// load on cold start. In strict mode (Reload) the
			// error fails the load so the caller rolls back.
			if lenient {
				// D42B-02: NOT counted — see the resolver
				// section above; only service-section generic
				// skips feed the D42-02 cold-start guard.
				logger.Default().Errorf("skipping hop %q: %v; hop will not be loaded", hopCfg.Name, err)
				continue
			}
			return 0, err
		}
		if err := registry.HopRegistry().Register(hopCfg.Name, hop); err != nil {
			if closer, ok := hop.(io.Closer); ok {
				_ = closer.Close()
			}
			return 0, err
		}
	}

	for name := range registry.ChainRegistry().GetAll() {
		registry.ChainRegistry().Unregister(name)
	}
	// R2-C (C-R2-01): chains skipped below leave resolvers that were
	// seeded with their lazy wrapper holding a dead wrapper (its
	// Route returns nil once the seed is unregistered here and the
	// chain is never re-registered). Record the skipped names so the
	// resolver re-check after this section can skip those resolvers,
	// loudly, in the same shape as C-R1-04.
	skippedChains := map[string]bool{}
	for i, chainCfg := range cfg.Chains {
		// R19-F02: nil 项显式报错，不得 panic。
		if chainCfg == nil {
			return 0, fmt.Errorf("chain config is nil")
		}
		if skipEmptyName("chain", i, chainCfg.Name) {
			continue
		}
		c, err := chain_parser.ParseChain(chainCfg, logger.Default())
		if err != nil {
			// D41-05: a chain that references a deleted hop must not
			// fail the whole load at startup (same leftover shape as
			// the D-NEW-07 ghost chain: the on-disk config may predate
			// the delete-time refusal). Skip just that chain, loudly,
			// and load the rest. Services naming the skipped chain
			// are skipped in turn by the ChainNotFoundError branch
			// below.
			var hopNotFound *chain_parser.HopNotFoundError
			if errors.As(err, &hopNotFound) {
				logger.Default().Errorf("skipping chain %q: references missing hop %q (deleted or never created); chain will not be loaded", chainCfg.Name, hopNotFound.Hop)
				skippedChains[chainCfg.Name] = true
				continue
			}
			// R1-C (C-R1-03): same skip-loudly shape for a chain
			// whose inline hop node names a deleted resolver.
			var resolverNotFound *node_parser.ResolverNotFoundError
			if errors.As(err, &resolverNotFound) {
				logger.Default().Errorf("skipping chain %q: references missing resolver %q (deleted or never created); chain will not be loaded", chainCfg.Name, resolverNotFound.Resolver)
				skippedChains[chainCfg.Name] = true
				continue
			}
			// D42-02 (lenient/cold-start only): any other
			// single-line ParseChain error is skipped loudly in
			// the same shape — see the resolver section above
			// for why one bad line must not fail the whole load
			// on cold start. The name is recorded in
			// skippedChains like the typed branches: a resolver
			// whose nameserver chain was this chain still holds
			// the seeded lazy wrapper, and the C-R2-01 re-check
			// below must unregister it instead of leaving a dead
			// resolver that looks alive. In strict mode
			// (Reload) the error fails the load so the caller
			// rolls back.
			if lenient {
				// D42B-02: NOT counted — see the resolver
				// section above; only service-section generic
				// skips feed the D42-02 cold-start guard.
				logger.Default().Errorf("skipping chain %q: %v; chain will not be loaded", chainCfg.Name, err)
				skippedChains[chainCfg.Name] = true
				continue
			}
			return 0, err
		}
		if err := registry.ChainRegistry().Register(chainCfg.Name, c); err != nil {
			if closer, ok := c.(io.Closer); ok {
				_ = closer.Close()
			}
			return 0, err
		}
	}

	// R2-C (C-R2-01): a resolver whose nameserver chain was in this
	// config but failed to parse above still holds the seeded lazy
	// wrapper from the R1-C pre-seed loop — the seed was unregistered
	// here and the chain never re-registered, so the wrapper's Route
	// returns nil and the resolver looks alive in the panel while
	// every lookup fails (same symptom as C-R1-04, only the trigger
	// differs: "chain failed to parse" instead of "chain deleted").
	// Re-check the resolvers loaded before the chain section: any
	// resolver naming a skipped chain is unregistered, loudly, in
	// the same skip shape as C-R1-04. Only chains skipped above are
	// considered, so a resolver whose chain parsed fine is untouched
	// — the pre-seed logic itself is not changed. This runs before
	// the service section, so a service naming the skipped resolver
	// is in turn skipped by the D41-05 branch below.
	if len(skippedChains) > 0 {
		for _, resolverCfg := range cfg.Resolvers {
			if resolverCfg == nil {
				continue
			}
			var deadChain string
			for _, server := range resolverCfg.Nameservers {
				if server == nil || strings.TrimSpace(server.Chain) == "" {
					continue
				}
				if skippedChains[server.Chain] {
					deadChain = server.Chain
					break
				}
			}
			if deadChain == "" {
				continue
			}
			registry.ResolverRegistry().Unregister(resolverCfg.Name)
			logger.Default().Errorf("skipping resolver %q: references chain %q that failed to parse and was not loaded; resolver will not be loaded", resolverCfg.Name, deadChain)
		}
	}

	for name := range registry.ServiceRegistry().GetAll() {
		unloadService(name)
	}
	for i, svcCfg := range cfg.Services {
		if svcCfg == nil {
			return 0, fmt.Errorf("service config is nil")
		}
		if skipEmptyName("service", i, svcCfg.Name) {
			continue
		}
		if paused, _ := svcCfg.Metadata["paused"].(bool); paused {
			continue
		}
		svc, err := service_parser.ParseService(svcCfg)
		if err != nil {
			// D-NEW-07 leftover: a service that references a chain
			// which no longer exists must not take the whole agent
			// down at startup. The on-disk config may predate the
			// delete-time refusal, so a poisoned entry can still be
			// sitting in gost.json — and before this fix it made the
			// entire config load fail, leaving the agent in a fatal
			// restart loop. Skip just that service, loudly, and load
			// the rest. The fail-closed parse itself is untouched:
			// ParseService still errors for a missing chain.
			var notFound *service_parser.ChainNotFoundError
			var limiterNotFound *service_parser.LimiterNotFoundError
			var resolverNotFound *service_parser.ResolverNotFoundError
			var hopNotFound *chain_parser.HopNotFoundError
			var nodeResolverNotFound *node_parser.ResolverNotFoundError
			switch {
			case errors.As(err, &notFound):
				logger.Default().Errorf("skipping service %q: references missing chain %q (deleted or never created); service will not be loaded", svcCfg.Name, notFound.Chain)
				continue
			case errors.As(err, &limiterNotFound):
				// D41-02: same skip-loudly shape as the ghost chain
				// above — a service naming a deleted limiter must not
				// fail the whole load, and must not start unlimited.
				logger.Default().Errorf("skipping service %q: references missing %s %q (deleted or never created); service will not be loaded", svcCfg.Name, limiterNotFound.Kind, limiterNotFound.Name)
				continue
			case errors.As(err, &resolverNotFound):
				// D41-05: same skip-loudly shape for a deleted
				// resolver — a service that can never resolve must
				// not fail the whole load, and must not start broken.
				logger.Default().Errorf("skipping service %q: references missing resolver %q (deleted or never created); service will not be loaded", svcCfg.Name, resolverNotFound.Resolver)
				continue
			case errors.As(err, &hopNotFound):
				// R1-C (C-R1-02): same skip-loudly shape for a
				// service forwarding through a deleted hop.
				logger.Default().Errorf("skipping service %q: references missing hop %q (deleted or never created); service will not be loaded", svcCfg.Name, hopNotFound.Hop)
				continue
			case errors.As(err, &nodeResolverNotFound):
				// R1-C (C-R1-03): same skip-loudly shape for a
				// service whose forwarder inline node names a
				// deleted resolver.
				logger.Default().Errorf("skipping service %q: references missing resolver %q (deleted or never created); service will not be loaded", svcCfg.Name, nodeResolverNotFound.Resolver)
				continue
			}
			// D42-02 (lenient/cold-start only): any other
			// single-line ParseService error is skipped loudly
			// in the same shape — one bad service must not fail
			// the whole load on cold start, where there is no
			// previous config to roll back to. This covers
			// unknown listener/handler types and listen bind
			// failures ("address already in use"): a failed
			// ParseService leaves no half-bound listener behind —
			// ParseService binds only inside ln.Init, errors
			// before Init bind nothing, and every error path
			// after Init runs its deferred ln.Close (plus the
			// handler and owned-closer cleanups), so skipping the
			// service leaks no socket. The error is still named
			// with the service (R17-C) in the skip log. In
			// strict mode (Reload) the error fails the load so
			// the caller rolls back.
			if lenient {
				// D42B-02: this is the ONLY generic-skip count
				// that feeds the D42-02 cold-start guard in
				// load() — a service skipped for its own
				// malformed line, not a bad resolver/hop/chain.
				serviceGenericSkips++
				logger.Default().Errorf("skipping service %q: %v; service will not be loaded", svcCfg.Name, fmt.Errorf("parse service %q: %w", svcCfg.Name, err))
				continue
			}
			// R17-C: name the service — the raw error is usually a bare
			// bind failure ("address already in use") with no indication
			// of which service (or duplicated service) caused it.
			return 0, fmt.Errorf("parse service %q: %w", svcCfg.Name, err)
		}
		if svc != nil {
			// R17-C: name the service in the duplicate error — a bare
			// "registry: duplicate object" gives forensics nothing to
			// match against the poisoned gost.json (R17-X-01).
			if err := registry.ServiceRegistry().Register(svcCfg.Name, svc); err != nil {
				svc.Close()
				return 0, fmt.Errorf("register service %q: %w", svcCfg.Name, err)
			}
		}
	}

	return serviceGenericSkips, nil
}
