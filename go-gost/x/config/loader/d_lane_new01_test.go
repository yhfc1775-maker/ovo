// D-LANE-NEW-01 end to end: the exact crash from the finding — a
// config with one null auth entry, one null hosts mapping and one null
// ingress rule next to a good service — used to kill the test process
// with SIGSEGV inside LoadLenient (stack: ParseAuther parse.go:50 <-
// register loader.go <- load <- LoadLenient). After the fix the cold
// start loads, the poisoned entries are skipped loudly, and the good
// service is up.
package loader_test

import (
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/registry"
)

func TestDLaneNew01LoadLenientNestedNulls(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Authers: []*config.AutherConfig{
			{Name: "d-lane-auth", Auths: []*config.AuthConfig{
				{Username: "u1", Password: "p1"},
				nil,
				{Username: "u2", Password: "p2"},
			}},
		},
		Hosts: []*config.HostsConfig{
			{Name: "d-lane-hosts", Mappings: []*config.HostMappingConfig{
				{Hostname: "a.example.test", IP: "127.0.0.1"},
				nil,
			}},
		},
		Ingresses: []*config.IngressConfig{
			{Name: "d-lane-ingress", Rules: []*config.IngressRuleConfig{
				{Hostname: "a.example.test", Endpoint: "127.0.0.1:8080"},
				nil,
			}},
		},
		Services: []*config.ServiceConfig{d42GoodService("d-lane-good-svc")},
	}
	// d42Load fails the test on error; before the fix this call
	// never returned — the process died with SIGSEGV.
	d42Load(t, logFile, cfg)
	if !registry.AutherRegistry().IsRegistered("d-lane-auth") {
		t.Fatal("auther with a nil auth entry was not loaded")
	}
	if !registry.HostsRegistry().IsRegistered("d-lane-hosts") {
		t.Fatal("hosts with a nil mapping entry was not loaded")
	}
	if !registry.IngressRegistry().IsRegistered("d-lane-ingress") {
		t.Fatal("ingress with a nil rule entry was not loaded")
	}
	if registry.ServiceRegistry().Get("d-lane-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile,
		"skipping nil auth entry", "d-lane-auth",
		"skipping nil hosts mapping entry", "d-lane-hosts",
		"skipping nil ingress rule entry", "d-lane-ingress",
	)
}
