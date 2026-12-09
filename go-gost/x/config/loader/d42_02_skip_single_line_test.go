package loader_test

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/loader"
	_ "github.com/go-gost/x/handler/auto"
	_ "github.com/go-gost/x/listener/tcp"
	"github.com/go-gost/x/registry"
)

// D42-02 (design (a), cold-start only): on cold start there is no
// previous config to roll back to, so ANY single-line parse error
// in the resolver, hop, chain or service section is skipped loudly
// — naming the line and the cause — and the rest of the config
// still loads. The parsers themselves stay fail-closed; only the
// loader isolates the bad line instead of failing the whole load.
// These tests drive LoadLenient (the cold-start entry); strict
// Load (Reload: SIGHUP / API) still fails the load so the caller
// rolls back — that split is pinned by
// TestAgentStartupAndFailedReloadPreservePanelRules in
// go-gost/tests/lifecycle, not here. One test per section, plus
// an all-bad test. The reverse check (revert loader.go, these
// tests fail; restore it, they pass) is the proof the skip is
// what makes them green, not the fixture.
func d42Cleanup(t *testing.T) func() {
	t.Helper()
	return func() {
		for name, svc := range registry.ServiceRegistry().GetAll() {
			if svc != nil {
				svc.Close()
			}
			registry.ServiceRegistry().Unregister(name)
		}
		for name := range registry.ChainRegistry().GetAll() {
			registry.ChainRegistry().Unregister(name)
		}
		for name := range registry.HopRegistry().GetAll() {
			registry.HopRegistry().Unregister(name)
		}
		for name := range registry.ResolverRegistry().GetAll() {
			registry.ResolverRegistry().Unregister(name)
		}
	}
}

func d42LogFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "gost.log")
}

func d42Load(t *testing.T, logFile string, cfg *config.Config) {
	t.Helper()
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	if cfg.Log == nil {
		cfg.Log = &config.LogConfig{Output: logFile, Format: "text"}
	}
	if err := loader.LoadLenient(cfg); err != nil {
		t.Fatalf("LoadLenient must succeed with a bad single line (skip loudly), got: %v", err)
	}
}

func d42AssertLogMentions(t *testing.T, logFile string, wants ...string) {
	t.Helper()
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range wants {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}

func d42GoodService(name string) *config.ServiceConfig {
	return &config.ServiceConfig{Name: name, Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}}
}

// Bad resolver: a nameserver chain that does not exist. (ParseResolver
// today only returns the two typed errors — ChainNotFound and
// NoUsableNameserver — so the blanket branch is defence-in-depth for
// future parse errors; this test pins the section behaviour via the
// missing-chain trigger.)
func TestD42_02SkipsBadResolver(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Resolvers: []*config.ResolverConfig{
			{Name: "d42-bad-resolver", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "d42-missing-chain"}}},
			{Name: "d42-good-resolver"},
		},
		Services: []*config.ServiceConfig{d42GoodService("d42-good-svc")},
	}
	d42Load(t, logFile, cfg)
	if registry.ResolverRegistry().IsRegistered("d42-bad-resolver") {
		t.Fatal("resolver referencing a missing chain must have been skipped")
	}
	if !registry.ResolverRegistry().IsRegistered("d42-good-resolver") {
		t.Fatal("good resolver was not loaded")
	}
	if registry.ServiceRegistry().Get("d42-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile, "skipping resolver", "d42-bad-resolver", "d42-missing-chain")
}

// Bad hop: a node with an unregistered connector type — a ParseHop
// error that is NOT the ResolverNotFound family, so it failed the
// whole load before D42-02.
func TestD42_02SkipsBadHop(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Hops: []*config.HopConfig{
			{Name: "d42-bad-hop", Nodes: []*config.NodeConfig{{Name: "d42-bad-node", Addr: "127.0.0.1:1080", Connector: &config.ConnectorConfig{Type: "invalid-connector"}}}},
			{Name: "d42-good-hop"},
		},
		Services: []*config.ServiceConfig{d42GoodService("d42-good-svc")},
	}
	d42Load(t, logFile, cfg)
	if registry.HopRegistry().IsRegistered("d42-bad-hop") {
		t.Fatal("hop with an unregistered connector must have been skipped")
	}
	if !registry.HopRegistry().IsRegistered("d42-good-hop") {
		t.Fatal("good hop was not loaded")
	}
	if registry.ServiceRegistry().Get("d42-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile, "skipping hop", "d42-bad-hop", "unregistered connector: invalid-connector")
}

// Bad chain: an inline hop whose node has an unregistered connector
// type — the ParseHop error propagates out of ParseChain as a plain
// error, not HopNotFound/ResolverNotFound, so it failed the whole
// load before D42-02.
func TestD42_02SkipsBadChain(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Chains: []*config.ChainConfig{
			{Name: "d42-bad-chain", Hops: []*config.HopConfig{{Name: "d42-inline-hop", Nodes: []*config.NodeConfig{{Name: "d42-bad-node", Addr: "127.0.0.1:1080", Connector: &config.ConnectorConfig{Type: "invalid-connector"}}}}}},
			{Name: "d42-good-chain"},
		},
		Services: []*config.ServiceConfig{d42GoodService("d42-good-svc")},
	}
	d42Load(t, logFile, cfg)
	if registry.ChainRegistry().IsRegistered("d42-bad-chain") {
		t.Fatal("chain with an unparsable inline hop must have been skipped")
	}
	if !registry.ChainRegistry().IsRegistered("d42-good-chain") {
		t.Fatal("good chain was not loaded")
	}
	if registry.ServiceRegistry().Get("d42-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile, "skipping chain", "d42-bad-chain", "unregistered connector: invalid-connector")
}

// Bad service: an unknown listener type — a ParseService error that
// is NOT the NotFound family, so it failed the whole load before
// D42-02.
func TestD42_02SkipsBadService(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{Name: "d42-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
			d42GoodService("d42-good-svc"),
		},
	}
	d42Load(t, logFile, cfg)
	if registry.ServiceRegistry().Get("d42-bad-svc") != nil {
		t.Fatal("service with an unknown listener type must have been skipped")
	}
	if registry.ServiceRegistry().Get("d42-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile, "skipping service", "d42-bad-svc", "unknown listener: invalid-listener")
}

// All four sections bad at once: Load still succeeds, every bad line
// is skipped loudly, and the one good service loads.
func TestD42_02SkipsAllBadLines(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Resolvers: []*config.ResolverConfig{
			{Name: "d42-bad-resolver", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53", Chain: "d42-missing-chain"}}},
		},
		Hops: []*config.HopConfig{
			{Name: "d42-bad-hop", Nodes: []*config.NodeConfig{{Name: "d42-bad-node", Addr: "127.0.0.1:1080", Connector: &config.ConnectorConfig{Type: "invalid-connector"}}}},
		},
		Chains: []*config.ChainConfig{
			{Name: "d42-bad-chain", Hops: []*config.HopConfig{{Name: "d42-inline-hop", Nodes: []*config.NodeConfig{{Name: "d42-bad-node", Addr: "127.0.0.1:1080", Connector: &config.ConnectorConfig{Type: "invalid-connector"}}}}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "d42-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
			d42GoodService("d42-good-svc"),
		},
	}
	d42Load(t, logFile, cfg)
	if registry.ResolverRegistry().IsRegistered("d42-bad-resolver") {
		t.Fatal("bad resolver must have been skipped")
	}
	if registry.HopRegistry().IsRegistered("d42-bad-hop") {
		t.Fatal("bad hop must have been skipped")
	}
	if registry.ChainRegistry().IsRegistered("d42-bad-chain") {
		t.Fatal("bad chain must have been skipped")
	}
	if registry.ServiceRegistry().Get("d42-bad-svc") != nil {
		t.Fatal("bad service must have been skipped")
	}
	if registry.ServiceRegistry().Get("d42-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile,
		"skipping resolver", "d42-bad-resolver",
		"skipping hop", "d42-bad-hop",
		"skipping chain", "d42-bad-chain",
		"skipping service", "d42-bad-svc",
	)
}

// Strict Load still fails the load on a generic single-line error:
// the lenient skip is cold-start only (LoadLenient). A reload with
// one bad service must fail so the caller rolls back — if this ever
// goes lenient, TestAgentStartupAndFailedReloadPreservePanelRules
// in go-gost/tests/lifecycle goes red with it.
func TestD42_02StrictLoadStillFails(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{Name: "d42-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
			d42GoodService("d42-good-svc"),
		},
	}
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	if cfg.Log == nil {
		cfg.Log = &config.LogConfig{Output: logFile, Format: "text"}
	}
	if err := loader.Load(cfg); err == nil {
		t.Fatal("strict Load must fail on a bad single line (rollback path), got nil error")
	}
}

// Lenient cold start is per-line, not a blanket swallow: a config
// whose ONLY service is malformed must still fail startup — the
// agent must not advertise a ready node with nothing loaded
// (TestAgentStartupAndFailedReloadPreservePanelRules pins this
// end to end). Control: a config whose services are all skipped
// via TYPED errors (ghost chain) still starts empty — well-formed
// but stale, and the panel must be able to reconnect and push a
// fresh config (D-NEW-07).
func TestD42_02LenientFailsWhenNothingLoads(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{Name: "d42-only-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	if cfg.Log == nil {
		cfg.Log = &config.LogConfig{Output: logFile, Format: "text"}
	}
	if err := loader.LoadLenient(cfg); err == nil {
		t.Fatal("LoadLenient must fail when a generic skip leaves zero services loaded, got nil error")
	}
}

func TestD42_02LenientStartsWithOnlyTypedSkips(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{Name: "d42-ghost-only", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "d42-missing-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	d42Load(t, logFile, cfg)
	if registry.ServiceRegistry().Get("d42-ghost-only") != nil {
		t.Fatal("ghost-chain service must have been skipped")
	}
}

// D42B-02 (1): all services paused + one bad hop line must still
// start empty. Paused services are skipped before ParseService
// (loader.go:674-676), so zero services loaded is the intended
// state — a generic skip in the hop section must not trip the
// D42-02 guard and Fatal-loop the agent, or the panel can never
// reconnect to unpause them.
func TestD42B_02PausedAllServicesWithBadHopStartsEmpty(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	paused := d42GoodService("d42b02-paused-svc")
	paused.Metadata = map[string]any{"paused": true}
	cfg := &config.Config{
		Hops: []*config.HopConfig{
			{Name: "d42b02-bad-hop", Nodes: []*config.NodeConfig{{Name: "d42b02-bad-node", Addr: "127.0.0.1:1080", Connector: &config.ConnectorConfig{Type: "invalid-connector"}}}},
		},
		Services: []*config.ServiceConfig{paused},
	}
	d42Load(t, logFile, cfg)
	if len(registry.ServiceRegistry().GetAll()) != 0 {
		t.Fatal("no service may be loaded: the only service was paused")
	}
	d42AssertLogMentions(t, logFile, "skipping hop", "d42b02-bad-hop")
}

// D42B-02 (2): all services typed-skipped (ghost chain) + one bad
// hop line must still start empty. The bad hop is a generic skip
// in a non-service section and says nothing about why zero
// services loaded — the guard must only count service-section
// generic skips, or this collides with the design pinned by
// TestD42_02LenientStartsWithOnlyTypedSkips.
func TestD42B_02AllTypedSkipsWithBadHopStartsEmpty(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Hops: []*config.HopConfig{
			{Name: "d42b02-bad-hop", Nodes: []*config.NodeConfig{{Name: "d42b02-bad-node", Addr: "127.0.0.1:1080", Connector: &config.ConnectorConfig{Type: "invalid-connector"}}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "d42b02-ghost-only", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "d42b02-missing-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	d42Load(t, logFile, cfg)
	if registry.ServiceRegistry().Get("d42b02-ghost-only") != nil {
		t.Fatal("ghost-chain service must have been skipped")
	}
	if len(registry.ServiceRegistry().GetAll()) != 0 {
		t.Fatal("no service may be loaded: the only service was typed-skipped")
	}
	d42AssertLogMentions(t, logFile, "skipping hop", "d42b02-bad-hop")
}

// F1-D-NEW-01 (D42B-02 (3)): one paused service + one malformed
// (generic-skip) service and zero good services must still start
// empty. The paused service is skipped before ParseService, so it
// is not a service that was "attempted to parse" — counting it in
// the D42-02 guard's want let this combination refuse the cold
// start and Fatal-loop the agent, locking the panel out of the one
// channel that could unpause the service. The control is
// TestD42_02LenientFailsWhenNothingLoads: with no paused service
// present, a lone malformed service must still refuse to start.
func TestD42B_02PausedPlusBadServiceStartsEmpty(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	paused := d42GoodService("f1d-paused-svc")
	paused.Metadata = map[string]any{"paused": true}
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			paused,
			{Name: "f1d-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	d42Load(t, logFile, cfg)
	if len(registry.ServiceRegistry().GetAll()) != 0 {
		t.Fatal("no service may be loaded: the only service was paused, the other malformed")
	}
	d42AssertLogMentions(t, logFile, "skipping service", "f1d-bad-svc", "unknown listener: invalid-listener")
}

// F1-D-NEW-01 sweep (D42B-02 (4)): one empty-name service + one
// malformed service and zero good services must still start empty.
// Same shape as (3): skipEmptyName drops the empty-name service
// before ParseService, so it was never attempted to parse and must
// not count toward the guard's want either.
func TestD42B_02EmptyNamePlusBadServiceStartsEmpty(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{Name: "", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "f1d-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	d42Load(t, logFile, cfg)
	if len(registry.ServiceRegistry().GetAll()) != 0 {
		t.Fatal("no service may be loaded: the only service was empty-named, the other malformed")
	}
	d42AssertLogMentions(t, logFile, "skipping service", "f1d-bad-svc", "unknown listener: invalid-listener")
}

// F1-D-NEW-01 sweep (D42B-02 (5)): one typed-skipped service
// (ghost chain) + one malformed service and zero good services
// must still start empty. The ghost service was attempted but
// skipped for a stale reference, not a malformed line — the empty
// state is not entirely attributable to malformed lines, so the
// guard must not refuse a start the panel can still fix by
// pushing a fresh config. Control for the guard's other side is
// TestD42_02LenientFailsWhenNothingLoads (lone malformed service
// still refuses).
func TestD42B_02TypedPlusBadServiceStartsEmpty(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{Name: "f1d-ghost-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto", Chain: "f1d-missing-chain"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "f1d-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	d42Load(t, logFile, cfg)
	if len(registry.ServiceRegistry().GetAll()) != 0 {
		t.Fatal("no service may be loaded: the only services were typed-skipped and malformed")
	}
	d42AssertLogMentions(t, logFile, "skipping service", "f1d-bad-svc", "unknown listener: invalid-listener")
}

// A failed reload must roll back to the previous config even when
// that config only loads leniently: the previous config is the
// last-known-good runtime state, proven loadable at cold start.
// Restoring it strictly would fail on the skipped line and leave
// the agent with no services (caught by real-machine verification
// on 094: "restore previous config failed: unknown listener").
func TestD42_02ReloadRollsBackToLenientPrevious(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	prev := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Services: []*config.ServiceConfig{
			{Name: "d42-prev-good", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
			{Name: "d42-prev-bad", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "invalid-listener"}},
		},
	}
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	if err := loader.LoadLenient(prev); err != nil {
		t.Fatalf("LoadLenient(previous) must succeed, got: %v", err)
	}
	addr := registry.ServiceRegistry().Get("d42-prev-good").Addr().String()
	prev.Services[0].Addr = addr
	config.Set(prev)
	serve := func(*config.Config) error {
		for _, svc := range registry.ServiceRegistry().GetAll() {
			go svc.Serve()
		}
		return nil
	}
	serve(prev)
	replacement := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Services: []*config.ServiceConfig{
			{Name: "d42-prev-good", Addr: addr, Handler: &config.HandlerConfig{Type: "handler-does-not-exist"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	err := loader.Reload(replacement, serve)
	if err == nil {
		t.Fatal("expected reload failure for the bad-handler replacement")
	}
	if strings.Contains(err.Error(), "restore previous config failed") {
		t.Fatalf("rollback must restore the leniently-loaded previous config, got: %v", err)
	}
	restored := registry.ServiceRegistry().Get("d42-prev-good")
	if restored == nil || restored.Addr().String() != addr {
		t.Fatal("previous service was not restored on its original port")
	}
	conn, err := net.DialTimeout("tcp", addr, time.Second)
	if err != nil {
		t.Fatalf("restored listener unavailable: %v", err)
	}
	conn.Close()
}
