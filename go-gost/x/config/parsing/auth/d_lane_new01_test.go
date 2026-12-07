// D-LANE-NEW-01: a null auth entry inside authers[].auths[] (on-disk
// JSON null read back as a nil *AuthConfig) dereferenced user.Username
// in ParseAuther and panicked cold-start LoadLenient — the test process
// died with SIGSEGV before the fix. StripNilConfigItems only stripped
// top-level nils, so the nested null reached the parser alive.
//
// Fixed behaviour: the nil entry is skipped loudly (Warnf naming the
// index and the auther name) and the auther loads with the remaining
// users. D-LANE-NEW-02: an empty-username entry is likewise named
// instead of silently dropped.
package auth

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

func TestDLaneNew01ParseAutherNilAuthSkipped(t *testing.T) {
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()

	auther := ParseAuther(&config.AutherConfig{
		Name: "d-lane-auth",
		Auths: []*config.AuthConfig{
			{Username: "u1", Password: "p1"},
			nil,
			{Username: "", Password: "p2"},
			{Username: "u3", Password: "p3"},
		},
	})
	if auther == nil {
		t.Fatal("ParseAuther with a nil auth entry returned nil auther")
	}
	for _, want := range []string{"skipping nil auth entry", "index 1", "d-lane-auth", "skipping empty auth entry", "index 2"} {
		if !cap.hasSubstring(want) {
			t.Fatalf("expected skip log to mention %q, got messages: %v", want, cap.messages())
		}
	}
}

func TestDLaneNew01ParseAutherJSONNullAuth(t *testing.T) {
	// The exact on-disk trigger: an auths array containing a JSON null.
	raw := `{"name":"d-lane-auth-json","auths":[{"username":"u1","password":"p1"},null]}`
	var cfg config.AutherConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal auther config with JSON null auth: %v", err)
	}
	if len(cfg.Auths) != 2 || cfg.Auths[1] != nil {
		t.Fatalf("expected 2 auths with index 1 nil after unmarshal, got %+v", cfg.Auths)
	}
	cap, restore := dLaneInstallCaptureLogger(t)
	defer restore()
	auther := ParseAuther(&cfg)
	if auther == nil {
		t.Fatal("ParseAuther with a JSON null auth entry returned nil auther")
	}
	if !cap.hasSubstring("skipping nil auth entry") || !cap.hasSubstring("index 1") {
		t.Fatalf("expected a skip log naming index 1, got messages: %v", cap.messages())
	}
}
