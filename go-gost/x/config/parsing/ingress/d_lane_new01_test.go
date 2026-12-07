// D-LANE-NEW-01: a null rule entry inside ingresses[].rules[] (on-disk
// JSON null read back as a nil *IngressRuleConfig) dereferenced
// rule.Hostname in ParseIngress and panicked cold-start LoadLenient.
// StripNilConfigItems only stripped top-level nils, so the nested null
// reached the parser alive.
//
// Fixed behaviour: the nil entry is skipped loudly (Warnf naming the
// index and the ingress name) and the ingress loads with the remaining
// rules. D-LANE-NEW-02: an empty-hostname/endpoint rule is likewise
// named instead of silently dropped.
package ingress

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

func TestDLaneNew01ParseIngressNilRuleSkipped(t *testing.T) {
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()

	ing := ParseIngress(&config.IngressConfig{
		Name: "d-lane-ingress",
		Rules: []*config.IngressRuleConfig{
			{Hostname: "a.example.test", Endpoint: "127.0.0.1:8080"},
			nil,
			{Hostname: "", Endpoint: "127.0.0.1:8081"},
			{Hostname: "b.example.test", Endpoint: "127.0.0.1:8082"},
		},
	})
	if ing == nil {
		t.Fatal("ParseIngress with a nil rule entry returned nil ingress")
	}
	for _, want := range []string{"skipping nil ingress rule entry", "index 1", "d-lane-ingress", "skipping empty ingress rule entry", "index 2"} {
		if !cap.hasSubstring(want) {
			t.Fatalf("expected skip log to mention %q, got messages: %v", want, cap.messages())
		}
	}
}

func TestDLaneNew01ParseIngressJSONNullRule(t *testing.T) {
	// The exact on-disk trigger: a rules array containing a JSON null.
	raw := `{"name":"d-lane-ingress-json","rules":[{"hostname":"a.example.test","endpoint":"127.0.0.1:8080"},null]}`
	var cfg config.IngressConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal ingress config with JSON null rule: %v", err)
	}
	if len(cfg.Rules) != 2 || cfg.Rules[1] != nil {
		t.Fatalf("expected 2 rules with index 1 nil after unmarshal, got %+v", cfg.Rules)
	}
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()
	ing := ParseIngress(&cfg)
	if ing == nil {
		t.Fatal("ParseIngress with a JSON null rule entry returned nil ingress")
	}
	if !cap.hasSubstring("skipping nil ingress rule entry") || !cap.hasSubstring("index 1") {
		t.Fatalf("expected a skip log naming index 1, got messages: %v", cap.messages())
	}
}
