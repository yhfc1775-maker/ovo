// D-LANE-NEW-02: a null node entry inside a service forwarder's
// nodes[] and an empty chain name inside a service chain group were
// silently dropped. Fixed behaviour: both are skipped loudly (Warnf
// naming the index) so an admin can see the entry was dropped instead
// of assuming the forwarder / chain group is intact.
package service

import (
	"bytes"
	"strings"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	xlogger "github.com/go-gost/x/logger"
)

func TestDLaneNew02ParseForwarderSkipsNilNode(t *testing.T) {
	var buf bytes.Buffer
	log := xlogger.NewLogger(
		xlogger.OutputOption(&buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)

	// A forwarder with a Name/Hop would resolve a registered hop
	// instead of parsing nodes (parseForwarder), so the node loop
	// is reached with an unnamed forwarder — the CLI builds
	// forwarder configs with Nodes only, and that is the real
	// shape that carried a null node.
	h, err := parseForwarder(&config.ForwarderConfig{
		Nodes: []*config.ForwardNodeConfig{nil, nil},
	}, log)
	if err != nil {
		t.Fatalf("parseForwarder with nil node entries must succeed, got: %v", err)
	}
	if h == nil {
		t.Fatal("parseForwarder with nil node entries returned nil hop")
	}
	for _, want := range []string{"skipping nil node entry", "index 0", "index 1"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
}

func TestDLaneNew02ChainGroupSkipsEmptyChainName(t *testing.T) {
	var buf bytes.Buffer
	log := xlogger.NewLogger(
		xlogger.OutputOption(&buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)

	// Only empty names: all skipped, no chain, no error.
	cg, err := chainGroup("", &config.ChainGroupConfig{Chains: []string{"", "  "}}, log)
	if err != nil {
		t.Fatalf("chainGroup with only empty chain names must succeed, got: %v", err)
	}
	if cg != nil {
		t.Fatal("chainGroup with only empty chain names must return nil chainer")
	}
	for _, want := range []string{"skipping empty chain entry", "index 0", "index 1"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}

	// An empty name before a missing chain must still fail closed on
	// the missing chain (the skip must not swallow the error).
	if _, err := chainGroup("", &config.ChainGroupConfig{Chains: []string{"", "d-lane-missing-chain"}}, log); err == nil {
		t.Fatal("chainGroup with an empty name plus a missing chain must fail")
	}
}
