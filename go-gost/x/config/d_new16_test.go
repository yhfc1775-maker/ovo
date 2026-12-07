// D-NEW-16 (strip layer): StripNilConfigItems missed
// resolvers[].nameservers[] — the last nested nil entry with no
// strip. A null nameserver survived the heal, was written back to
// the persisted file, and re-warned on every startup. It is now
// stripped like the other nested nils and reported per kind.
//
// Also covers the heal-log service naming (reaudit3 verdict 1):
// the heal log is the only trace of a poisoned nested entry on a
// real cold start, so the two service-loop notes now name the
// service — one entry per service so count and name line up.
package config

import (
	"strings"
	"testing"
)

func TestDNew16StripResolverNameserversNil(t *testing.T) {
	cfg := &Config{
		Resolvers: []*ResolverConfig{
			{Name: "d-new16-resolver", Nameservers: []*NameserverConfig{{Addr: "8.8.8.8"}, nil, {Addr: "1.1.1.1"}}},
			{Name: "d-new16-clean", Nameservers: []*NameserverConfig{{Addr: "9.9.9.9"}}},
			nil,
		},
	}
	stripped := StripNilConfigItems(cfg)
	joined := strings.Join(stripped, ";")
	if !strings.Contains(joined, "1 nil resolver nameserver(s)") {
		t.Fatalf("expected stripped report to mention %q, got %v", "1 nil resolver nameserver(s)", stripped)
	}
	if len(cfg.Resolvers) != 2 {
		t.Fatalf("top-level nil resolver not stripped as expected: %d resolvers", len(cfg.Resolvers))
	}
	ns := cfg.Resolvers[0].Nameservers
	if len(ns) != 2 || ns[0].Addr != "8.8.8.8" || ns[1].Addr != "1.1.1.1" {
		t.Fatalf("resolver nameservers not stripped as expected: %+v", ns)
	}
	if len(cfg.Resolvers[1].Nameservers) != 1 || cfg.Resolvers[1].Nameservers[0].Addr != "9.9.9.9" {
		t.Fatalf("clean resolver nameservers must be untouched: %+v", cfg.Resolvers[1].Nameservers)
	}
}

func TestDNew16HealLogNamesService(t *testing.T) {
	cfg := &Config{
		Services: []*ServiceConfig{
			{Name: "d-new16-svc-a", Forwarder: &ForwarderConfig{Nodes: []*ForwardNodeConfig{{Name: "f1"}, nil}}, Recorders: []*RecorderObject{nil, {Name: "r1"}}},
			{Name: "d-new16-svc-b", Recorders: []*RecorderObject{{Name: "r2"}, nil}},
		},
	}
	stripped := StripNilConfigItems(cfg)
	// Line-level assertions: a whole-report Contains would be
	// fooled by a service name appearing on another entry's line.
	lineWith := func(kind, svc string) {
		for _, line := range stripped {
			if strings.Contains(line, kind) {
				if !strings.Contains(line, svc) {
					t.Fatalf("heal log line %q must name service %q, got %v", kind, svc, stripped)
				}
				return
			}
		}
		t.Fatalf("expected a stripped entry mentioning %q, got %v", kind, stripped)
	}
	lineWith("forwarder node", `"d-new16-svc-a"`)
	lineWith("service recorder", `"d-new16-svc-a"`)
	// Two services each lose a recorder: the report must carry one
	// entry per service, not one aggregated entry with no name.
	recorderLines := 0
	for _, line := range stripped {
		if strings.Contains(line, "service recorder") {
			recorderLines++
			if !strings.Contains(line, `"d-new16-svc-a"`) && !strings.Contains(line, `"d-new16-svc-b"`) {
				t.Fatalf("service recorder heal log line must name its service, got %q", line)
			}
		}
	}
	if recorderLines != 2 {
		t.Fatalf("expected one service recorder entry per service (2), got %v", stripped)
	}
}
