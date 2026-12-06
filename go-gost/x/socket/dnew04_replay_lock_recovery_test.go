package socket

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// D-NEW-04 (P2): the D-NEW-01 persistent claim set had two holes in the
// same mechanism family:
//  1. a corrupt seen-commands.json failed the set closed forever
//     (loadFailed) with no remote recovery path — every panel command
//     was refused until someone SSHed in to delete the file;
//  2. persistLocked was a read-modify-write guarded only by a
//     process-local mutex, so two agent processes sharing one binary
//     directory overwrote each other's claims and reopened replay
//     windows.
//
// The fix: a corrupt file is quarantined aside
// (seen-commands.json.corrupt-<unixnano>), the set starts empty with
// replay protection marked degraded for one replay window and the
// degradation is reported in the handshake (replaydegraded=1); every
// load/persist runs under an inter-process flock and the persist
// re-reads the file and merges it into the in-memory map while
// holding the lock, so concurrent writers union instead of
// overwriting.

func TestDNew04CorruptFileQuarantinedNotLocked(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen-commands.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	set := newPersistentSeenCommandIDs(path)
	if !set.replayDegraded() {
		t.Fatal("corrupt claim file must mark replay protection degraded")
	}
	if set.size() != 0 {
		t.Fatalf("corrupt claim file must start from an empty set, size=%d", set.size())
	}
	// The corrupt file is quarantined aside, never deleted (forensics).
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("corrupt claim file must be moved aside, stat err=%v", err)
	}
	matches, err := filepath.Glob(filepath.Join(dir, "seen-commands.json.corrupt-*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("exactly one quarantined file must exist, got %v", matches)
	}
	raw, err := os.ReadFile(matches[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "{not json" {
		t.Fatalf("quarantined file must keep the corrupt bytes, got %q", raw)
	}

	// Commands are NOT locked out: a fresh claim succeeds and the
	// file is rewritten cleanly by the next persist.
	now := time.Now()
	if !set.claim("dnew04-corrupt-1", now) {
		t.Fatal("claim after quarantine must succeed, not refuse every command")
	}
	raw, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "dnew04-corrupt-1") {
		t.Fatalf("persisted claim file must record the new claim, got %s", raw)
	}
	// The rewritten file loads cleanly: no degradation on the next start.
	reloaded := newPersistentSeenCommandIDs(path)
	if reloaded.replayDegraded() {
		t.Fatal("clean rewritten claim file must not report degradation")
	}
	if reloaded.claim("dnew04-corrupt-1", now) {
		t.Fatal("reloaded set must still reject the claim recorded before the restart")
	}
}

func TestDNew04CorruptFileReporterStillExecutes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"claims":}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reporter, panel := newD1TestReporter(t)
	reporter.setSeenCommandsFile(path)
	if !reporter.seenCommands.replayDegraded() {
		t.Fatal("reporter must report degradation after loading a corrupt claim file")
	}
	reporter.handleReceivedMessage(websocket.TextMessage, d1EncryptEnvelope(t, CommandMessage{
		Type: "TuneStatus", RequestId: "dnew04-corrupt-exec-1",
	}))
	resp := d1ReadResponse(t, panel)
	if resp.Type != "TuneStatusResponse" || !resp.Success {
		t.Fatalf("command on a quarantined claim set must execute, got %+v", resp)
	}
}

func TestDNew04EmptyFileIsNotDegraded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	set := newPersistentSeenCommandIDs(path)
	if set.replayDegraded() {
		t.Fatal("empty claim file must not report degradation")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("empty claim file must be left in place, stat err=%v", err)
	}
}

func TestDNew04DegradedFlagExpiresAfterReplayWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	set := newPersistentSeenCommandIDs(path)
	if !set.replayDegraded() {
		t.Fatal("fresh quarantine must report degradation")
	}
	set.mu.Lock()
	set.degradedUntil = time.Now().Add(-time.Second)
	set.mu.Unlock()
	if set.replayDegraded() {
		t.Fatal("degradation must clear once the replay window after the quarantine has passed")
	}
}

func TestDNew04HandshakeDegradedParam(t *testing.T) {
	cands := []string{"wss://panel.example.com:443/system-info?type=1"}
	if got := appendReplayDegradedParam(append([]string(nil), cands...), false); len(got) != 1 || strings.Contains(got[0], "replaydegraded") {
		t.Fatalf("healthy agent must not report degradation, got %v", got)
	}
	got := appendReplayDegradedParam(append([]string(nil), cands...), true)
	if len(got) != 1 || !strings.Contains(got[0], "&replaydegraded=1") {
		t.Fatalf("degraded agent must report replaydegraded=1 in the handshake, got %v", got)
	}
}

func TestDNew04DualWriterClaimsNotLost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")
	now := time.Now()

	// Two independent claim sets on the same path simulate two agent
	// processes sharing one binary directory. Each holds its own
	// in-memory map; without the merge-under-flock, the later writer
	// would overwrite the earlier writer's claims wholesale.
	a := newPersistentSeenCommandIDs(path)
	b := newPersistentSeenCommandIDs(path)
	for _, pair := range [][2]string{
		{"dnew04-a1", "dnew04-b1"},
		{"dnew04-a2", "dnew04-b2"},
		{"dnew04-a3", "dnew04-b3"},
	} {
		if !a.claim(pair[0], now) {
			t.Fatalf("process A claim %s must succeed", pair[0])
		}
		if !b.claim(pair[1], now) {
			t.Fatalf("process B claim %s must succeed", pair[1])
		}
	}

	// A third load must see the union, not just the last writer's set.
	reloaded := newPersistentSeenCommandIDs(path)
	if reloaded.size() != 6 {
		t.Fatalf("merged claim set size=%d want 6 (3 per process)", reloaded.size())
	}
	for _, id := range []string{"dnew04-a1", "dnew04-a2", "dnew04-a3", "dnew04-b1", "dnew04-b2", "dnew04-b3"} {
		if reloaded.claim(id, now) {
			t.Fatalf("reloaded set must still hold %s as a duplicate", id)
		}
	}
	if reloaded.replayDegraded() {
		t.Fatal("clean dual-writer file must not report degradation")
	}
	// The on-disk file itself must contain all six ids.
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var f seenCommandsFile
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatalf("merged claim file must be valid JSON: %v", err)
	}
	if len(f.Claims) != 6 {
		t.Fatalf("on-disk claim count=%d want 6, got %v", len(f.Claims), f.Claims)
	}
}

func TestDNew04DualWriterConcurrentClaimsNotLost(t *testing.T) {
	path := filepath.Join(t.TempDir(), "seen-commands.json")
	now := time.Now()
	a := newPersistentSeenCommandIDs(path)
	b := newPersistentSeenCommandIDs(path)

	const perProcess = 50
	var wg sync.WaitGroup
	for i := 0; i < perProcess; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if !a.claim("dnew04-ca-"+strconv.Itoa(i), now) {
				t.Errorf("concurrent process A claim %d must succeed", i)
			}
		}(i)
		go func(i int) {
			defer wg.Done()
			if !b.claim("dnew04-cb-"+strconv.Itoa(i), now) {
				t.Errorf("concurrent process B claim %d must succeed", i)
			}
		}(i)
	}
	wg.Wait()

	reloaded := newPersistentSeenCommandIDs(path)
	if reloaded.size() != 2*perProcess {
		t.Fatalf("concurrent merged claim set size=%d want %d", reloaded.size(), 2*perProcess)
	}
}

// TestDNew04QuarantineRetentionKeepsNewestThree (B-R1-03):
// quarantining the same seen-commands file 5 times must leave only
// the newest 3 .corrupt-* files behind.
func TestDNew04QuarantineRetentionKeepsNewestThree(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "seen-commands.json")
	set := &seenCommandIDs{claims: make(map[string]time.Time), path: path}
	for i := 0; i < 5; i++ {
		if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
			t.Fatal(err)
		}
		set.quarantineCorruptFile("test corruption")
		time.Sleep(2 * time.Millisecond)
	}
	matches, err := filepath.Glob(path + ".corrupt-*")
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 3 {
		t.Fatalf("after 5 quarantines %d .corrupt-* files remain, want 3 (newest only): %v", len(matches), matches)
	}
}
