package socket

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// D-NEW-01 (P2): the replay claim set used to live only in memory, so
// every agent restart cleared it — and every UpgradeAgent causes a
// restart, inside the ±5min envelope window. A captured UpgradeAgent
// envelope replayed within the window after the restart executed a
// second time. The claim set is now persisted next to the binary
// (seen-commands.json, 0600, atomic tmp+rename); a fresh reporter
// loading the same file must still reject the replay.
//
// D39-04 is covered here too: a full set prunes expired claims only
// and refuses a new claim (fail-closed, loud log) instead of evicting
// a still-live claim, which would reopen that requestId's window.

func TestDNew01RestartReplayRejected(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")

	// First process: deliver once, it executes and the claim lands
	// on disk before the response is read.
	reporter1, panel1 := newD1TestReporter(t)
	reporter1.setSeenCommandsFile(path)
	envelope := d1EncryptEnvelope(t, CommandMessage{Type: "TuneStatus", RequestId: "dnew01-restart-1"})
	reporter1.handleReceivedMessage(websocket.TextMessage, envelope)
	resp := d1ReadResponse(t, panel1)
	if resp.Type != "TuneStatusResponse" || !resp.Success {
		t.Fatalf("first delivery must execute, got %+v", resp)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("claim file must exist after first delivery: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("claim file must be 0600, got %o", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "dnew01-restart-1") {
		t.Fatalf("claim file must record the requestId, got %s", raw)
	}

	// Simulated restart: a brand-new reporter loading the same file.
	// The envelope is byte-identical and its inner timestamp is still
	// fresh, so only the persisted claim can stop it.
	reporter2, panel2 := newD1TestReporter(t)
	reporter2.setSeenCommandsFile(path)
	reporter2.handleReceivedMessage(websocket.TextMessage, envelope)
	resp = d1ReadResponse(t, panel2)
	if resp.Type != "TuneStatusResponse" || resp.Success {
		t.Fatalf("replay after restart must be rejected, got %+v", resp)
	}
	if !strings.Contains(resp.Message, "重放") {
		t.Fatalf("restart replay rejection must name the cause, got %q", resp.Message)
	}

	// A fresh requestId on the restarted reporter still executes.
	reporter2.handleReceivedMessage(websocket.TextMessage, d1EncryptEnvelope(t, CommandMessage{
		Type: "TuneStatus", RequestId: "dnew01-restart-2",
	}))
	resp = d1ReadResponse(t, panel2)
	if resp.Type != "TuneStatusResponse" || !resp.Success {
		t.Fatalf("fresh envelope after restart must execute, got %+v", resp)
	}
}

func TestDNew01LoadPrunesExpiredClaims(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")
	now := time.Now()
	file := seenCommandsFile{Version: 1, Claims: map[string]int64{
		"dnew01-expired": now.Add(-time.Minute).UnixMilli(),
		"dnew01-live":    now.Add(commandReplayWindow).UnixMilli(),
	}}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	set := newPersistentSeenCommandIDs(path)
	if set.size() != 1 {
		t.Fatalf("load must prune the expired claim, size=%d want 1", set.size())
	}
	if !set.claim("dnew01-expired", now) {
		t.Fatal("expired claim must be fresh again after load pruning")
	}
	if set.claim("dnew01-live", now) {
		t.Fatal("live claim loaded from disk must still be a duplicate")
	}
}

func TestDNew01PersistFailureRefusesCommand(t *testing.T) {
	// Parent directory does not exist: the load sees no file (empty
	// set), but the claim's disk write cannot run. Fail-closed: the
	// command is refused and nothing is recorded in memory either,
	// so a retry after the disk recovers is not silently treated as
	// a replay, and the unrecorded command never executed.
	path := filepath.Join(t.TempDir(), "no-such-dir", "seen-commands.json")
	set := newPersistentSeenCommandIDs(path)
	now := time.Now()
	if set.claim("dnew01-nodisk-1", now) {
		t.Fatal("claim whose disk write fails must be refused, not silently allowed")
	}
	if set.size() != 0 {
		t.Fatalf("failed claim must be rolled back from memory, size=%d", set.size())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("failed claim must not create a file, stat err=%v", err)
	}
}

func TestDNew01FullSetRefusesWithoutEvictingLive(t *testing.T) {
	// Fill in memory (no disk write per claim), persist once, reload:
	// the full-set behaviour must be identical on the persistent set.
	set := newSeenCommandIDs()
	now := time.Now()
	for i := 0; i < maxSeenCommandIDs; i++ {
		if !set.claim(fmt.Sprintf("dnew01-flood-%d", i), now) {
			t.Fatalf("claim %d must be fresh while filling", i)
		}
	}
	if set.size() != maxSeenCommandIDs {
		t.Fatalf("size=%d want %d", set.size(), maxSeenCommandIDs)
	}
	// Oldest live claim must survive: it is still a duplicate, not
	// evicted to make room for the flood.
	if set.claim("dnew01-flood-0", now) {
		t.Fatal("oldest live claim must not be evicted when the set is full")
	}
	if set.claim("dnew01-flood-new", now) {
		t.Fatal("new claim must be refused while the set is full of live claims")
	}
	if set.size() != maxSeenCommandIDs {
		t.Fatalf("refused claim must not grow the set, size=%d", set.size())
	}

	path := filepath.Join(t.TempDir(), "seen-commands.json")
	set.path = path
	if err := set.persistLocked(now); err != nil {
		t.Fatalf("persist full set: %v", err)
	}
	reloaded := newPersistentSeenCommandIDs(path)
	if reloaded.size() != maxSeenCommandIDs {
		t.Fatalf("reloaded size=%d want %d", reloaded.size(), maxSeenCommandIDs)
	}
	if reloaded.claim("dnew01-flood-0", now) {
		t.Fatal("reloaded set must still hold the oldest live claim")
	}
	if reloaded.claim("dnew01-flood-new", now) {
		t.Fatal("reloaded full set must refuse a new claim")
	}

	// Pruning only expired claims makes room again: expire one entry,
	// the next claim succeeds, and every other live claim still holds.
	// The expiry must be visible on disk, not just in memory: the
	// D-NEW-04 persist merge re-reads the file, and a live on-disk
	// expiry for the same id is newer knowledge than an expired
	// in-memory copy, so it would (correctly) resurrect the claim.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var diskFile seenCommandsFile
	if err := json.Unmarshal(raw, &diskFile); err != nil {
		t.Fatal(err)
	}
	diskFile.Claims["dnew01-flood-1"] = now.Add(-time.Second).UnixMilli()
	raw, err = json.Marshal(diskFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	expired := newPersistentSeenCommandIDs(path)
	if expired.size() != maxSeenCommandIDs-1 {
		t.Fatalf("expired size=%d want %d", expired.size(), maxSeenCommandIDs-1)
	}
	if !expired.claim("dnew01-flood-new", now) {
		t.Fatal("new claim must succeed once an expired claim is pruned")
	}
	if expired.claim("dnew01-flood-0", now) {
		t.Fatal("oldest live claim must still be held after expired-only pruning")
	}
	if expired.size() != maxSeenCommandIDs {
		t.Fatalf("size after prune+claim=%d want %d", expired.size(), maxSeenCommandIDs)
	}
}
