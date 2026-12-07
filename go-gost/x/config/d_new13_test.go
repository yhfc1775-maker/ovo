// D-NEW-13 (strip layer): StripNilConfigItems missed
// services[].recorders[] — the one nested nil D-LANE-NEW-01 left
// behind. A null recorder entry reached ParseService alive and
// panicked cold-start LoadLenient. It is now stripped like the
// other nested nils and reported per kind.
package config

import (
	"strings"
	"testing"
)

func TestDNew13StripServiceRecordersNil(t *testing.T) {
	cfg := &Config{
		Services: []*ServiceConfig{
			{Name: "d-new13-svc", Recorders: []*RecorderObject{{Name: "r1"}, nil, {Name: "r2"}}},
			{Name: "d-new13-clean", Recorders: []*RecorderObject{{Name: "r3"}}},
			nil,
		},
	}
	stripped := StripNilConfigItems(cfg)
	joined := strings.Join(stripped, ";")
	if !strings.Contains(joined, "1 nil service recorder(s)") {
		t.Fatalf("expected stripped report to mention %q, got %v", "1 nil service recorder(s)", stripped)
	}
	if len(cfg.Services) != 2 {
		t.Fatalf("top-level nil service not stripped as expected: %d services", len(cfg.Services))
	}
	if len(cfg.Services[0].Recorders) != 2 || cfg.Services[0].Recorders[0].Name != "r1" || cfg.Services[0].Recorders[1].Name != "r2" {
		t.Fatalf("service recorders not stripped as expected: %+v", cfg.Services[0].Recorders)
	}
	if len(cfg.Services[1].Recorders) != 1 || cfg.Services[1].Recorders[0].Name != "r3" {
		t.Fatalf("clean service recorders must be untouched: %+v", cfg.Services[1].Recorders)
	}
}
