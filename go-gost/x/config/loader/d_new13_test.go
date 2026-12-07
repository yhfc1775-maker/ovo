// D-NEW-13 (loader layer): the exact crash from the finding — a
// service with a null recorder entry next to a clean service used to
// fail the whole LoadLenient with "register panicked during config
// load" (the panic backstop cannot resume mid-register), so the
// clean service never came up either. After the fix the cold start
// loads and both services are up.
package loader_test

import (
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/registry"
)

func TestDNew13LoadLenientNullServiceRecorder(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{
				Name:      "d-new13-poisoned-svc",
				Addr:      "127.0.0.1:0",
				Handler:   &config.HandlerConfig{Type: "auto"},
				Listener:  &config.ListenerConfig{Type: "tcp"},
				Recorders: []*config.RecorderObject{nil},
			},
			d42GoodService("d-new13-good-svc"),
		},
	}
	// Before the fix this call failed the whole load (panic in
	// ParseService's recorder loop); d42Load fails the test on error.
	d42Load(t, logFile, cfg)
	if registry.ServiceRegistry().Get("d-new13-poisoned-svc") == nil {
		t.Fatal("service with a null recorder entry was not loaded")
	}
	if registry.ServiceRegistry().Get("d-new13-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	d42AssertLogMentions(t, logFile,
		"skipping nil recorder entry", "d-new13-poisoned-svc",
	)
}
