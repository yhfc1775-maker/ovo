package socket

import (
	"strings"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	xlogger "github.com/go-gost/x/logger"
	"github.com/go-gost/x/registry"
)

// D-NEW-07: deleting a chain or limiter while a service still
// references it must be refused — and the refusal must name the
// service(s) — instead of unregistering the name and leaving the
// running service enforcing a deleted limiter or failing every dial.

func dnew07SetupChain(t *testing.T, name string) {
	t.Helper()
	corelogger.SetDefault(xlogger.Nop())
	registry.ChainRegistry().Unregister(name)
	t.Cleanup(func() { registry.ChainRegistry().Unregister(name) })
	if err := createChain(createChainRequest{Data: config.ChainConfig{Name: name}}); err != nil {
		t.Fatalf("setup createChain %s: %v", name, err)
	}
}

func dnew07SetupLimiter(t *testing.T, name string) {
	t.Helper()
	corelogger.SetDefault(xlogger.Nop())
	registry.TrafficLimiterRegistry().Unregister(name)
	t.Cleanup(func() { registry.TrafficLimiterRegistry().Unregister(name) })
	if err := createLimiter(createLimiterRequest{Data: config.LimiterConfig{Name: name, Limits: []string{"$ 1"}}}); err != nil {
		t.Fatalf("setup createLimiter %s: %v", name, err)
	}
}

func dnew07SetupConnLimiter(t *testing.T, name string) {
	t.Helper()
	corelogger.SetDefault(xlogger.Nop())
	registry.ConnLimiterRegistry().Unregister(name)
	t.Cleanup(func() { registry.ConnLimiterRegistry().Unregister(name) })
	if err := createConnLimiter(createLimiterRequest{Data: config.LimiterConfig{Name: name, Limits: []string{"$ 1"}}}); err != nil {
		t.Fatalf("setup createConnLimiter %s: %v", name, err)
	}
}

func TestDNew07DeleteChainRefusedWhileServiceReferences(t *testing.T) {
	chainName := "dnew07-refuse-chain"
	svcA := "dnew07-svc-a"
	svcB := "dnew07-svc-b"

	cases := map[string]func() *config.Config{
		"handler chain": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcA, Handler: &config.HandlerConfig{Chain: chainName}},
			}}
		},
		"listener chain": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcA, Listener: &config.ListenerConfig{Chain: chainName}},
			}}
		},
		"chain group member": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcA, Handler: &config.HandlerConfig{
					ChainGroup: &config.ChainGroupConfig{Chains: []string{"other-chain", chainName}},
				}},
			}}
		},
		"multiple services named": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcB, Handler: &config.HandlerConfig{Chain: chainName}},
				{Name: svcA, Listener: &config.ListenerConfig{Chain: chainName}},
				{Name: "dnew07-svc-unrelated", Handler: &config.HandlerConfig{Chain: "other-chain"}},
			}}
		},
		"resolver nameserver": func() *config.Config {
			return &config.Config{Resolvers: []*config.ResolverConfig{
				{Name: "dnew07-resolver", Nameservers: []*config.NameserverConfig{
					{Addr: "127.0.0.1:53", Chain: chainName},
				}},
			}}
		},
	}

	for tcName, build := range cases {
		t.Run(tcName, func(t *testing.T) {
			originalConfig := config.Global()
			defer config.Set(originalConfig)
			config.Set(build())
			dnew07SetupChain(t, chainName)

			err := deleteChain(deleteChainRequest{Chain: chainName})
			if err == nil {
				t.Fatalf("expected deleteChain to refuse while referenced")
			}
			if !strings.Contains(err.Error(), chainName) {
				t.Fatalf("expected refusal to name the chain, got %v", err)
			}
			// The refusal must name the referrer(s).
			if tcName == "multiple services named" {
				if !strings.Contains(err.Error(), svcA) || !strings.Contains(err.Error(), svcB) {
					t.Fatalf("expected refusal to name both services, got %v", err)
				}
				if strings.Contains(err.Error(), "dnew07-svc-unrelated") {
					t.Fatalf("refusal must not name unrelated services, got %v", err)
				}
			} else if tcName == "resolver nameserver" {
				if !strings.Contains(err.Error(), "dnew07-resolver") {
					t.Fatalf("expected refusal to name the resolver, got %v", err)
				}
			} else if !strings.Contains(err.Error(), svcA) {
				t.Fatalf("expected refusal to name service %s, got %v", svcA, err)
			}
			// Refusal changes nothing: runtime and config untouched.
			if !registry.ChainRegistry().IsRegistered(chainName) {
				t.Fatalf("refused delete must leave the chain registered")
			}
			if !chainInConfig(config.Global(), chainName) {
				t.Fatalf("refused delete must leave the chain in config")
			}
		})
	}
}

func TestDNew07DeleteChainSucceedsAfterServiceDeleted(t *testing.T) {
	chainName := "dnew07-sequence-chain"
	svcName := "dnew07-sequence-svc"
	originalConfig := config.Global()
	defer config.Set(originalConfig)
	config.Set(&config.Config{Services: []*config.ServiceConfig{
		{Name: svcName, Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Chain: chainName}},
	}})
	dnew07SetupChain(t, chainName)

	// While the service exists, the delete is refused.
	if err := deleteChain(deleteChainRequest{Chain: chainName}); err == nil {
		t.Fatalf("expected deleteChain to refuse while the service exists")
	}
	// deleteServices removes the reference first (config first, then
	// runtime — the order updateServices/deleteServices already use),
	// so the chain delete must then succeed: no conflict between the
	// new refusal and the service replacement/deletion paths.
	if err := deleteServices(deleteServicesRequest{Services: []string{svcName}}); err != nil {
		t.Fatalf("deleteServices: %v", err)
	}
	if err := deleteChain(deleteChainRequest{Chain: chainName}); err != nil {
		t.Fatalf("deleteChain after service delete must succeed: %v", err)
	}
	if registry.ChainRegistry().IsRegistered(chainName) {
		t.Fatalf("chain must be unregistered after successful delete")
	}
	if chainInConfig(config.Global(), chainName) {
		t.Fatalf("chain must be gone from config after successful delete")
	}
}

func TestDNew07DeleteLimiterRefusedWhileServiceReferences(t *testing.T) {
	limName := "dnew07-refuse-limiter"
	svcA := "dnew07-lim-svc-a"

	cases := map[string]func() *config.Config{
		"service limiter": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcA, Limiter: limName},
			}}
		},
		"service limiter in comma list": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcA, Limiter: "other-limiter, " + limName},
			}}
		},
		"handler limiter": func() *config.Config {
			return &config.Config{Services: []*config.ServiceConfig{
				{Name: svcA, Handler: &config.HandlerConfig{Limiter: limName}},
			}}
		},
	}

	for tcName, build := range cases {
		t.Run(tcName, func(t *testing.T) {
			originalConfig := config.Global()
			defer config.Set(originalConfig)
			config.Set(build())
			dnew07SetupLimiter(t, limName)

			err := deleteLimiter(deleteLimiterRequest{Limiter: limName})
			if err == nil {
				t.Fatalf("expected deleteLimiter to refuse while referenced")
			}
			if !strings.Contains(err.Error(), limName) || !strings.Contains(err.Error(), svcA) {
				t.Fatalf("expected refusal to name limiter and service, got %v", err)
			}
			if !registry.TrafficLimiterRegistry().IsRegistered(limName) {
				t.Fatalf("refused delete must leave the limiter registered")
			}
			if !limiterInConfig(config.Global(), limName, false) {
				t.Fatalf("refused delete must leave the limiter in config")
			}
		})
	}
}

func TestDNew07DeleteConnLimiterRefusedWhileServiceReferences(t *testing.T) {
	limName := "dnew07-refuse-climiter"
	svcName := "dnew07-clim-svc"
	originalConfig := config.Global()
	defer config.Set(originalConfig)
	config.Set(&config.Config{Services: []*config.ServiceConfig{
		{Name: svcName, CLimiter: limName},
	}})
	dnew07SetupConnLimiter(t, limName)

	err := deleteConnLimiter(deleteLimiterRequest{Limiter: limName})
	if err == nil {
		t.Fatalf("expected deleteConnLimiter to refuse while referenced")
	}
	if !strings.Contains(err.Error(), limName) || !strings.Contains(err.Error(), svcName) {
		t.Fatalf("expected refusal to name limiter and service, got %v", err)
	}
	if !registry.ConnLimiterRegistry().IsRegistered(limName) {
		t.Fatalf("refused delete must leave the conn limiter registered")
	}

	// Same sequence as chains: delete the service first, then the
	// limiter delete succeeds.
	if err := deleteServices(deleteServicesRequest{Services: []string{svcName}}); err != nil {
		t.Fatalf("deleteServices: %v", err)
	}
	if err := deleteConnLimiter(deleteLimiterRequest{Limiter: limName}); err != nil {
		t.Fatalf("deleteConnLimiter after service delete must succeed: %v", err)
	}
}

func TestDNew07DeleteUnreferencedChainAndLimiterStillSucceed(t *testing.T) {
	chainName := "dnew07-free-chain"
	limName := "dnew07-free-limiter"
	originalConfig := config.Global()
	defer config.Set(originalConfig)
	config.Set(&config.Config{})
	dnew07SetupChain(t, chainName)
	dnew07SetupLimiter(t, limName)

	if err := deleteChain(deleteChainRequest{Chain: chainName}); err != nil {
		t.Fatalf("deleteChain of unreferenced chain must succeed: %v", err)
	}
	if err := deleteLimiter(deleteLimiterRequest{Limiter: limName}); err != nil {
		t.Fatalf("deleteLimiter of unreferenced limiter must succeed: %v", err)
	}
}
