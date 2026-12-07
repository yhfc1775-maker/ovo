// D-NEW-14: an empty-name top-level entry was silently dropped by
// registry.Register("") with no log anywhere, so a hand-edited
// config could lose an entry without a trace. Every section loop
// now Warns (index + section) and skips the entry; the good service
// still loads. The resolver pre-seed loop stays silent for the same
// chain on purpose — the chain section names it once, so one dropped
// entry logs exactly one warning.
package loader_test

import (
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/registry"
)

func TestDNew14LoadLenientEmptyNameEntriesWarned(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Loggers:    []*config.LoggerConfig{{}},
		Authers:    []*config.AutherConfig{{}},
		Admissions: []*config.AdmissionConfig{{}},
		Bypasses:   []*config.BypassConfig{{}},
		Resolvers:  []*config.ResolverConfig{{}},
		Hosts:      []*config.HostsConfig{{}},
		Ingresses:  []*config.IngressConfig{{}},
		Routers:    []*config.RouterConfig{{}},
		SDs:        []*config.SDConfig{{}},
		Observers:  []*config.ObserverConfig{{}},
		Recorders:  []*config.RecorderConfig{{}},
		Limiters:   []*config.LimiterConfig{{}},
		CLimiters:  []*config.LimiterConfig{{}},
		RLimiters:  []*config.LimiterConfig{{}},
		Hops:       []*config.HopConfig{{}},
		Chains:     []*config.ChainConfig{{}},
		Services: []*config.ServiceConfig{
			{},
			d42GoodService("d-new14-good-svc"),
		},
	}
	d42Load(t, logFile, cfg)
	if registry.ServiceRegistry().Get("d-new14-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile,
		"skipping logger config at index 0 with empty name",
		"skipping auther config at index 0 with empty name",
		"skipping admission config at index 0 with empty name",
		"skipping bypass config at index 0 with empty name",
		"skipping resolver config at index 0 with empty name",
		"skipping hosts config at index 0 with empty name",
		"skipping ingress config at index 0 with empty name",
		"skipping router config at index 0 with empty name",
		"skipping sd config at index 0 with empty name",
		"skipping observer config at index 0 with empty name",
		"skipping recorder config at index 0 with empty name",
		"skipping limiter config at index 0 with empty name",
		"skipping conn limiter config at index 0 with empty name",
		"skipping rate limiter config at index 0 with empty name",
		"skipping hop config at index 0 with empty name",
		"skipping chain config at index 0 with empty name",
		"skipping service config at index 0 with empty name",
	)
}
