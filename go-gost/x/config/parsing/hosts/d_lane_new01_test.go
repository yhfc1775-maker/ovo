// D-LANE-NEW-01: a null mapping entry inside hosts[].mappings[]
// (on-disk JSON null read back as a nil *HostMappingConfig)
// dereferenced mapping.IP in ParseHostMapper and panicked cold-start
// LoadLenient. StripNilConfigItems only stripped top-level nils, so
// the nested null reached the parser alive.
//
// Fixed behaviour: the nil entry is skipped loudly (Warnf naming the
// index and the hosts name) and the mapper loads with the remaining
// mappings. D-LANE-NEW-02: an empty or unparseable-IP mapping is
// likewise named instead of silently dropped.
package hosts

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
)

type dLaneCaptureLogger struct {
	mu   sync.Mutex
	msgs []string
}

func (l *dLaneCaptureLogger) record(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, fmt.Sprintf(format, args...))
}

func (l *dLaneCaptureLogger) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.msgs))
	copy(out, l.msgs)
	return out
}

func (l *dLaneCaptureLogger) hasSubstring(s string) bool {
	for _, m := range l.messages() {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

func (l *dLaneCaptureLogger) WithFields(map[string]any) logger.Logger { return l }
func (l *dLaneCaptureLogger) Trace(args ...any)                       {}
func (l *dLaneCaptureLogger) Tracef(format string, args ...any)       {}
func (l *dLaneCaptureLogger) Debug(args ...any)                       {}
func (l *dLaneCaptureLogger) Debugf(format string, args ...any)       {}
func (l *dLaneCaptureLogger) Info(args ...any)                        {}
func (l *dLaneCaptureLogger) Infof(format string, args ...any)        {}
func (l *dLaneCaptureLogger) Warn(args ...any)                        {}
func (l *dLaneCaptureLogger) Warnf(format string, args ...any)        { l.record(format, args...) }
func (l *dLaneCaptureLogger) Error(args ...any)                       {}
func (l *dLaneCaptureLogger) Errorf(format string, args ...any)       { l.record(format, args...) }
func (l *dLaneCaptureLogger) Fatal(args ...any)                       {}
func (l *dLaneCaptureLogger) Fatalf(format string, args ...any)       {}
func (l *dLaneCaptureLogger) GetLevel() logger.LogLevel               { return "" }
func (l *dLaneCaptureLogger) IsLevelEnabled(logger.LogLevel) bool     { return false }

func dLaneInstallCaptureLogger(t *testing.T) (*dLaneCaptureLogger, func()) {
	t.Helper()
	prev := logger.Default()
	cap := &dLaneCaptureLogger{}
	logger.SetDefault(cap)
	return cap, func() {
		if prev != nil {
			logger.SetDefault(prev)
		}
	}
}

func TestDLaneNew01ParseHostMapperNilMappingSkipped(t *testing.T) {
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()

	hm := ParseHostMapper(&config.HostsConfig{
		Name: "d-lane-hosts",
		Mappings: []*config.HostMappingConfig{
			{Hostname: "a.example.test", IP: "127.0.0.1"},
			nil,
			{Hostname: "", IP: "127.0.0.2"},
			{Hostname: "bad.example.test", IP: "not-an-ip"},
			{Hostname: "b.example.test", IP: "127.0.0.3"},
		},
	})
	if hm == nil {
		t.Fatal("ParseHostMapper with a nil mapping entry returned nil mapper")
	}
	for _, want := range []string{"skipping nil hosts mapping entry", "index 1", "d-lane-hosts", "skipping empty hosts mapping entry", "index 2", "skipping hosts mapping entry", "index 3", "not-an-ip"} {
		if !cap.hasSubstring(want) {
			t.Fatalf("expected skip log to mention %q, got messages: %v", want, cap.messages())
		}
	}
}

func TestDLaneNew01ParseHostMapperJSONNullMapping(t *testing.T) {
	// The exact on-disk trigger: a mappings array containing a JSON null.
	raw := `{"name":"d-lane-hosts-json","mappings":[{"hostname":"a.example.test","ip":"127.0.0.1"},null]}`
	var cfg config.HostsConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal hosts config with JSON null mapping: %v", err)
	}
	if len(cfg.Mappings) != 2 || cfg.Mappings[1] != nil {
		t.Fatalf("expected 2 mappings with index 1 nil after unmarshal, got %+v", cfg.Mappings)
	}
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()
	hm := ParseHostMapper(&cfg)
	if hm == nil {
		t.Fatal("ParseHostMapper with a JSON null mapping entry returned nil mapper")
	}
	if !cap.hasSubstring("skipping nil hosts mapping entry") || !cap.hasSubstring("index 1") {
		t.Fatalf("expected a skip log naming index 1, got messages: %v", cap.messages())
	}
}
