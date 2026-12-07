// D-NEW-15 (loader layer): the forwarder nil-node warning carried
// only the node index — with several forwarding services an admin
// could not tell which service had dropped a node. ParseService
// passed the bare log to parseForwarder instead of the serviceLogger
// (which carries service: <name>); the call site now passes
// serviceLogger, so the warning line itself is tagged with the
// service name like the chain-group one.
//
// The assertion is line-level on purpose: the service's "listening
// on" line always carries the service name, so whole-file
// containment would pass even with the bug — only the skip line
// itself must name the service.
package loader_test

import (
	"os"
	"strings"
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/registry"
)

func TestDNew15ForwarderNilNodeLogNamesService(t *testing.T) {
	defer d42Cleanup(t)()
	logFile := d42LogFile(t)
	cfg := &config.Config{
		Services: []*config.ServiceConfig{
			{
				Name:     "d-new15-svc",
				Addr:     "127.0.0.1:0",
				Handler:  &config.HandlerConfig{Type: "forward"},
				Listener: &config.ListenerConfig{Type: "tcp"},
				Forwarder: &config.ForwarderConfig{Nodes: []*config.ForwardNodeConfig{
					nil,
					{Name: "n", Addr: "127.0.0.1:1"},
				}},
			},
			d42GoodService("d-new15-good-svc"),
		},
	}
	d42Load(t, logFile, cfg)
	if registry.ServiceRegistry().Get("d-new15-svc") == nil {
		t.Fatal("forwarding service with a nil forwarder node entry was not loaded")
	}
	if registry.ServiceRegistry().Get("d-new15-good-svc") == nil {
		t.Fatal("good service was not loaded")
	}
	data, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("read log file: %v", err)
	}
	found := false
	for _, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "skipping nil node entry") {
			found = true
			if !strings.Contains(line, "d-new15-svc") {
				t.Fatalf("forwarder skip log line must name the service, got:\n%s", line)
			}
		}
	}
	if !found {
		t.Fatalf("expected a forwarder skip log line, log was:\n%s", string(data))
	}
}
