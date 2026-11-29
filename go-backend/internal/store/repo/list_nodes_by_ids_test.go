package repo

import (
	"path/filepath"
	"testing"
	"time"
)

// ListNodesByIDs (P2-2/P2-3, PR #21 fix): batch-loads nodes for the
// getMyInbounds / inboundEndpoints hot paths — one chunked IN query
// instead of one GetNodeByID per distinct node.
func TestListNodesByIDs(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "list-nodes-by-ids.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	now := time.Now().UnixMilli()
	mk := func(name string) int64 {
		id, err := r.CreateNode(name, "secret", "198.51.100.10", nil, nil, "1000-65535", nil, nil, nil, nil, nil, 0, 0, 0, now, 1, "", "", 0, nil, "")
		if err != nil {
			t.Fatalf("create node %s: %v", name, err)
		}
		return id
	}
	a, b, c := mk("node-a"), mk("node-b"), mk("node-c")

	got, err := r.ListNodesByIDs([]int64{a, b, c, 999999})
	if err != nil {
		t.Fatalf("ListNodesByIDs: %v", err)
	}
	if len(got) != 3 || got[a] == nil || got[a].Name != "node-a" || got[b] == nil || got[b].Name != "node-b" || got[c] == nil || got[c].Name != "node-c" {
		t.Fatalf("unexpected map: %+v", got)
	}
	if _, ok := got[999999]; ok {
		t.Fatalf("missing ID must stay absent from the map")
	}

	got, err = r.ListNodesByIDs(nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("empty input must return an empty map, got %+v err=%v", got, err)
	}
}
