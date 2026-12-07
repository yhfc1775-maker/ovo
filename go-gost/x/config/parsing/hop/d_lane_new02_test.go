// D-LANE-NEW-02: a null node entry inside hops[].nodes[] was silently
// dropped — an admin could not tell the node table was short. Fixed
// behaviour: the nil entry is skipped loudly (Warnf naming the index
// and the hop name), like the D42-01 nil hop.
package hop

import (
	"bytes"
	"strings"
	"testing"

	corelogger "github.com/go-gost/core/logger"
	"github.com/go-gost/x/config"
	_ "github.com/go-gost/x/connector/relay"
	_ "github.com/go-gost/x/dialer/tcp"
	xlogger "github.com/go-gost/x/logger"
)

func TestDLaneNew02ParseHopSkipsNilNode(t *testing.T) {
	var buf bytes.Buffer
	log := xlogger.NewLogger(
		xlogger.OutputOption(&buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)

	h, err := ParseHop(&config.HopConfig{
		Name: "d-lane-hop",
		Nodes: []*config.NodeConfig{
			{
				Name:      "node-a",
				Addr:      "127.0.0.1:1",
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
			},
			nil,
			{
				Name:      "node-b",
				Addr:      "127.0.0.1:2",
				Connector: &config.ConnectorConfig{Type: "relay"},
				Dialer:    &config.DialerConfig{Type: "tcp"},
			},
		},
	}, log)
	if err != nil {
		t.Fatalf("ParseHop with a nil node entry must succeed, got: %v", err)
	}
	if h == nil {
		t.Fatal("ParseHop with a nil node entry returned nil hop")
	}
	for _, want := range []string{"skipping nil node entry", "index 1", "d-lane-hop"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
}

func TestDLaneNew02ParseHopAllNilNodes(t *testing.T) {
	var buf bytes.Buffer
	log := xlogger.NewLogger(
		xlogger.OutputOption(&buf),
		xlogger.FormatOption(corelogger.TextFormat),
		xlogger.LevelOption(corelogger.WarnLevel),
	)

	h, err := ParseHop(&config.HopConfig{
		Name:  "d-lane-hop-empty",
		Nodes: []*config.NodeConfig{nil, nil},
	}, log)
	if err != nil {
		t.Fatalf("ParseHop with all-nil nodes must succeed (empty hop), got: %v", err)
	}
	if h == nil {
		t.Fatal("ParseHop with all-nil nodes returned nil hop")
	}
	for _, want := range []string{"skipping nil node entry", "index 0", "index 1", "d-lane-hop-empty"} {
		if !strings.Contains(buf.String(), want) {
			t.Fatalf("expected skip log to mention %q, log was:\n%s", want, buf.String())
		}
	}
}
