// D-LANE-NEW-02: a null route entry inside routers[].routes[] had a
// guard but was silently dropped, and a route with no destination or
// no gateway was likewise silently dropped — an admin could not tell
// the route table was short. Fixed behaviour: both are skipped loudly
// (Warnf naming the index and the router name).
package router

import (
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

func TestDLaneNew02ParseRouterNilAndEmptyRoutesSkipped(t *testing.T) {
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()

	r := ParseRouter(&config.RouterConfig{
		Name: "d-lane-router",
		Routes: []*config.RouterRouteConfig{
			{Dst: "10.0.0.0/8", Gateway: "192.168.0.1"},
			nil,
			{Dst: "10.1.0.0/16", Gateway: ""},
			{Dst: "10.2.0.0/16", Gateway: "192.168.0.2"},
		},
	})
	if r == nil {
		t.Fatal("ParseRouter with a nil route entry returned nil router")
	}
	for _, want := range []string{"skipping nil route entry", "index 1", "d-lane-router", "skipping empty route entry", "index 2"} {
		if !cap.hasSubstring(want) {
			t.Fatalf("expected skip log to mention %q, got messages: %v", want, cap.messages())
		}
	}
}
