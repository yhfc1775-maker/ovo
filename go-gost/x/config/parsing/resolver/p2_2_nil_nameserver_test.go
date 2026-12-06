// P2-2: a null nameserver entry in the persisted resolver config
// (on-disk JSON null read back as a nil *NameserverConfig) must be
// skipped loudly, not dereferenced.
//
// Background: ParseResolver only nil-checked the entry inside the
// chain branch and dereferenced server.Addr below it, so one null
// entry panicked the agent on every startup. StripNilConfigItems
// only strips top-level nils, and JSON null is valid so the
// whole-file corrupt-config isolation never fired — the agent
// Fatal-looped with nobody cleaning the file.
//
// Fixed behaviour: nil nameserver entries are skipped, the skipped
// index is named in a warning log, and the resolver is built from
// the surviving entries.
package resolver

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
)

// p22CaptureLogger records Warnf/Errorf messages so the test can
// assert the skipped entry is named (index + resolver name).
type p22CaptureLogger struct {
	mu   sync.Mutex
	msgs []string
}

func (l *p22CaptureLogger) record(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.msgs = append(l.msgs, fmt.Sprintf(format, args...))
}

func (l *p22CaptureLogger) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, len(l.msgs))
	copy(out, l.msgs)
	return out
}

func (l *p22CaptureLogger) hasSubstring(s string) bool {
	for _, m := range l.messages() {
		if strings.Contains(m, s) {
			return true
		}
	}
	return false
}

func (l *p22CaptureLogger) WithFields(map[string]any) logger.Logger { return l }
func (l *p22CaptureLogger) Trace(args ...any)                       {}
func (l *p22CaptureLogger) Tracef(format string, args ...any)       {}
func (l *p22CaptureLogger) Debug(args ...any)                       {}
func (l *p22CaptureLogger) Debugf(format string, args ...any)       {}
func (l *p22CaptureLogger) Info(args ...any)                        {}
func (l *p22CaptureLogger) Infof(format string, args ...any)        {}
func (l *p22CaptureLogger) Warn(args ...any)                        {}
func (l *p22CaptureLogger) Warnf(format string, args ...any)        { l.record(format, args...) }
func (l *p22CaptureLogger) Error(args ...any)                       {}
func (l *p22CaptureLogger) Errorf(format string, args ...any)       { l.record(format, args...) }
func (l *p22CaptureLogger) Fatal(args ...any)                       {}
func (l *p22CaptureLogger) Fatalf(format string, args ...any)       {}
func (l *p22CaptureLogger) GetLevel() logger.LogLevel               { return "" }
func (l *p22CaptureLogger) IsLevelEnabled(logger.LogLevel) bool     { return false }

// p22InstallCaptureLogger swaps in a recording default logger and
// returns it plus a restore func.
func p22InstallCaptureLogger(t *testing.T) (*p22CaptureLogger, func()) {
	t.Helper()
	prev := logger.Default()
	cap := &p22CaptureLogger{}
	logger.SetDefault(cap)
	return cap, func() {
		if prev != nil {
			logger.SetDefault(prev)
		}
	}
}

func TestP22ParseResolverNilNameserverSkipped(t *testing.T) {
	cap, restore := p22InstallCaptureLogger(t)
	defer restore()

	cfg := &config.ResolverConfig{
		Name: "p2-2-resolver",
		Nameservers: []*config.NameserverConfig{
			{Addr: "127.0.0.1:53"},
			nil,
			{Addr: "127.0.0.1:54"},
		},
	}
	r, err := ParseResolver(cfg)
	if err != nil {
		t.Fatalf("ParseResolver with a nil nameserver entry returned error: %v", err)
	}
	if r == nil {
		t.Fatal("ParseResolver with a nil nameserver entry returned nil resolver")
	}
	// The skipped entry must be named: index 1, in this resolver.
	if !cap.hasSubstring("index 1") || !cap.hasSubstring("p2-2-resolver") {
		t.Fatalf("expected a skip log naming index 1 of resolver p2-2-resolver, got messages: %v", cap.messages())
	}
}

func TestP22ParseResolverAllNilNameservers(t *testing.T) {
	// R4-P3-03 (supersedes the P2-2-era assertion here, which
	// accepted an all-nil resolver as a built empty resolver):
	// entries were configured but every one was nil, so zero
	// usable nameservers remain — ParseResolver must refuse with
	// a named error instead of building an empty resolver whose
	// Resolve returns (nil, nil) while looking healthy.
	cfg := &config.ResolverConfig{
		Name:        "p2-2-all-nil",
		Nameservers: []*config.NameserverConfig{nil, nil},
	}
	r, err := ParseResolver(cfg)
	if r != nil {
		t.Fatalf("ParseResolver with all-nil nameservers returned a resolver; want none: %v", r)
	}
	if err == nil {
		t.Fatal("ParseResolver with all-nil nameservers returned nil error; want *NoUsableNameserverError")
	}
	var noUsable *NoUsableNameserverError
	if !errors.As(err, &noUsable) {
		t.Fatalf("expected *NoUsableNameserverError, got %T %v", err, err)
	}
	if noUsable.Resolver != "p2-2-all-nil" || noUsable.Entries != 2 {
		t.Fatalf("expected error naming resolver p2-2-all-nil with 2 entries, got %+v", noUsable)
	}
}

func TestP22ParseResolverJSONNullNameserver(t *testing.T) {
	// The exact on-disk trigger: a nameservers array containing a
	// JSON null, as a hand-edited or old-version gost.json may hold.
	raw := `{"name":"p2-2-json","nameservers":[{"addr":"127.0.0.1:53"},null,{"addr":"127.0.0.1:54"}]}`
	var cfg config.ResolverConfig
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("unmarshal resolver config with JSON null nameserver: %v", err)
	}
	if len(cfg.Nameservers) != 3 || cfg.Nameservers[1] != nil {
		t.Fatalf("expected 3 nameservers with index 1 nil after unmarshal, got %+v", cfg.Nameservers)
	}
	cap, restore := p22InstallCaptureLogger(t)
	defer restore()
	r, err := ParseResolver(&cfg)
	if err != nil {
		t.Fatalf("ParseResolver with JSON null nameserver returned error: %v", err)
	}
	if r == nil {
		t.Fatal("ParseResolver with JSON null nameserver returned nil resolver")
	}
	if !cap.hasSubstring("index 1") {
		t.Fatalf("expected a skip log naming index 1, got messages: %v", cap.messages())
	}
}
