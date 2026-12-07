// D-NEW-13 (parser layer): a JSON null inside
// services[].recorders[] deserializes to a nil *RecorderObject and
// used to dereference r.Metadata in ParseService, panicking
// cold-start LoadLenient. The nil entry is now skipped (the
// captured router carries only the surviving recorder) and the
// service still parses.
//
// Note: this package cannot SetDefault a buffer logger — the core
// logger's atomic.Value already holds the Nop type stored by other
// tests in this package, and storing a different concrete type
// panics. The skip log line itself is asserted at the loader layer
// (d_new13_test.go in config/loader), where the file logger owns
// the default.
package service

import (
	"encoding/json"
	"testing"

	corechain "github.com/go-gost/core/chain"
	"github.com/go-gost/x/config"
)

func TestDNew13ParseServiceJSONNullRecorderSkipped(t *testing.T) {
	registerFloorFakes()
	var cfg config.ServiceConfig
	raw := `{"name":"d-new13-json-svc","addr":"127.0.0.1:0","listener":{"type":"r217floor"},"handler":{"type":"r217floor"},"recorders":[null,{"name":"d-new13-r","record":"stdout"}]}`
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal service with null recorder: %v", err)
	}
	if len(cfg.Recorders) != 2 || cfg.Recorders[0] != nil {
		t.Fatalf("JSON null recorder must deserialize to a nil *RecorderObject at index 0, got %+v", cfg.Recorders)
	}
	floorCaptured = nil
	// Before the fix this call panicked (nil deref on r.Metadata).
	s, err := ParseService(&cfg)
	if err != nil {
		t.Fatalf("ParseService with a null recorder entry must succeed, got: %v", err)
	}
	defer s.Close()
	if floorCaptured == nil {
		t.Fatal("handler factory captured no router")
	}
	r, ok := floorCaptured.(interface {
		Options() *corechain.RouterOptions
	})
	if !ok {
		t.Fatalf("captured router %T has no Options()", floorCaptured)
	}
	recorders := r.Options().Recorders
	if len(recorders) != 1 {
		t.Fatalf("expected the nil recorder skipped and the valid one kept (1 recorder), got %d: %+v", len(recorders), recorders)
	}
	if recorders[0].Record != "stdout" {
		t.Fatalf("expected the surviving recorder to be the valid entry, got %+v", recorders[0])
	}
}
