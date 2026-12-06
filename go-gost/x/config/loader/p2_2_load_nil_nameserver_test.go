// P2-2 (load path): a resolver whose nameservers array holds a JSON
// null must not panic loader.Load — the agent used to die in
// ParseResolver on every startup and systemd restarted it into the
// same panic, with the file never cleaned.
//
// Fixed behaviour: Load succeeds and the resolver is registered
// (the nil entry is skipped inside ParseResolver); the resolver is
// NOT silently dropped, which is what the loader's panic-recovery
// backstop would do if the parse still panicked.
package loader_test

import (
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/config/loader"
	"github.com/go-gost/x/registry"
)

func TestP22LoaderLoadNilNameserverResolver(t *testing.T) {
	const name = "p2-2-loader-resolver"
	defer registry.ResolverRegistry().Unregister(name)
	defer registry.ChainRegistry().Unregister(name)

	cfg := &config.Config{
		Resolvers: []*config.ResolverConfig{{
			Name: name,
			Nameservers: []*config.NameserverConfig{
				{Addr: "127.0.0.1:53"},
				nil,
				{Addr: "127.0.0.1:54"},
			},
		}},
	}
	if err := loader.Load(cfg); err != nil {
		t.Fatalf("loader.Load with a nil nameserver entry returned error: %v", err)
	}
	if !registry.ResolverRegistry().IsRegistered(name) {
		t.Fatalf("resolver %q was not registered after Load; want it loaded with the nil nameserver skipped", name)
	}
}
