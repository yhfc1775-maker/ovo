// R4-P3-03 (load path): a resolver whose nameservers are all nil
// must not be registered as a healthy empty resolver, and must not
// fail the whole load either — the loader skips it loudly (same
// shape as the ChainNotFoundError skip, C-R1-04) and loads the
// rest. A service referencing the skipped resolver is in turn
// skipped loudly (D41-05 ResolverNotFoundError), while an
// unrelated good service still loads.
package loader_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/loader"
	"github.com/go-gost/x/registry"

	_ "github.com/go-gost/x/handler/auto"
	_ "github.com/go-gost/x/listener/tcp"
)

func TestR4P303LoaderSkipsAllNilNameserverResolver(t *testing.T) {
	unlock := config.LockMutation()
	defer unlock()
	original := config.Global()
	defer config.Set(original)
	defer func() {
		for _, name := range []string{"r4p3-03-bad-svc", "r4p3-03-good-svc"} {
			if svc := registry.ServiceRegistry().Get(name); svc != nil {
				svc.Close()
			}
			registry.ServiceRegistry().Unregister(name)
		}
		registry.ResolverRegistry().Unregister("r4p3-03-bad")
		registry.ResolverRegistry().Unregister("r4p3-03-good")
	}()
	logFile := filepath.Join(t.TempDir(), "gost.log")
	cfg := &config.Config{
		Log: &config.LogConfig{Output: logFile, Format: "text"},
		Resolvers: []*config.ResolverConfig{
			{Name: "r4p3-03-bad", Nameservers: []*config.NameserverConfig{nil, nil}},
			{Name: "r4p3-03-good", Nameservers: []*config.NameserverConfig{{Addr: "127.0.0.1:53"}}},
		},
		Services: []*config.ServiceConfig{
			{Name: "r4p3-03-bad-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}, Resolver: "r4p3-03-bad"},
			{Name: "r4p3-03-good-svc", Addr: "127.0.0.1:0", Handler: &config.HandlerConfig{Type: "auto"}, Listener: &config.ListenerConfig{Type: "tcp"}},
		},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("Load with an all-nil-nameserver resolver must succeed (skip loudly), got: %v", err)
	}
	if registry.ResolverRegistry().IsRegistered("r4p3-03-bad") {
		t.Fatal("all-nil-nameserver resolver must not be registered")
	}
	if !registry.ResolverRegistry().IsRegistered("r4p3-03-good") {
		t.Fatal("good resolver was not registered")
	}
	if registry.ServiceRegistry().Get("r4p3-03-bad-svc") != nil {
		t.Fatal("service referencing the skipped resolver must have been skipped")
	}
	if registry.ServiceRegistry().Get("r4p3-03-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}

	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	for _, want := range []string{
		"skipping resolver", "r4p3-03-bad",
		"skipping service", "r4p3-03-bad-svc",
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, string(data))
		}
	}
}
