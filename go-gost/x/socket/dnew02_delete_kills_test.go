package socket

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/go-gost/x/config"
	"github.com/go-gost/x/registry"
)

// D-NEW-02 (P2): deleteServices used to only unregister the service
// (listener + handler closed) and never kill established TCP
// connections — only pauseServices did. A deleted forward's live
// game/download sessions kept running until the peer disconnected.
// Delete now reuses pause's exact kill (killServiceConnections):
// /proc/net scan, ss -K both directions, fail loud when the kill
// cannot run or does not land. Update/replacement keeps the old
// smooth handover and must NOT kill (guarded below).

func dnew02ProcFixture(t *testing.T, dir, tcpContent string) string {
	t.Helper()
	procDir := filepath.Join(dir, "procnet")
	if err := os.Mkdir(procDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "tcp"), []byte(tcpContent), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(procDir, "tcp6"), []byte(""), 0600); err != nil {
		t.Fatal(err)
	}
	oldProcNetDir := procNetDir
	procNetDir = procDir
	t.Cleanup(func() { procNetDir = oldProcNetDir })
	return procDir
}

func dnew02AssertDeleted(t *testing.T, name string) {
	t.Helper()
	if registry.ServiceRegistry().Get(name) != nil {
		t.Fatalf("service %s must be unregistered after delete", name)
	}
	cfg, ok := r19SafeGlobal(t)
	if !ok {
		return
	}
	for _, s := range cfg.Services {
		if s != nil && s.Name == name {
			t.Fatalf("service %s must be removed from config after delete", name)
		}
	}
}

func TestDNew02DeleteServicesKillsViaSS(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "ss.log")
	procDir := dnew02ProcFixture(t, dir, `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:7293 00000000:0000 08 00000000:001786C1 00:00000000 00000000     0        0 12347 1 0000000000000000 100 0 0 10 0
`)
	c04WriteFakeBin(t, dir, "ss", "#!/bin/sh\necho \"$@\" >> \""+logFile+"\"\n: > \""+filepath.Join(procDir, "tcp")+"\"\n: > \""+filepath.Join(procDir, "tcp6")+"\"\nexit 0\n")
	name := "dnew02-delete-ss"
	c04RegisterFixedAddrService(t, name, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 29331})
	t.Setenv("PATH", dir)

	if err := deleteServices(deleteServicesRequest{Services: []string{name}}); err != nil {
		t.Fatalf("delete with fake ss: %v", err)
	}
	b, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("ss was not invoked during delete: %v", err)
	}
	if !strings.Contains(string(b), "sport = :29331") {
		t.Fatalf("ss args = %q, want sport filter for port 29331", string(b))
	}
	if !strings.Contains(string(b), "dport = :29331") {
		t.Fatalf("ss args = %q, want dport filter for port 29331", string(b))
	}
	dnew02AssertDeleted(t, name)
}

func TestDNew02DeleteServicesKillNotLandingIsError(t *testing.T) {
	dir := t.TempDir()
	dnew02ProcFixture(t, dir, `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:7293 00000000:0000 01 00000000:00000000 00:00000000 00000000     0        0 12347 1 0000000000000000 100 0 0 10 0
`)
	c04WriteFakeBin(t, dir, "ss", "#!/bin/sh\nexit 0\n")
	name := "dnew02-delete-noland"
	c04RegisterFixedAddrService(t, name, &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 29331})
	t.Setenv("PATH", dir)

	err := deleteServices(deleteServicesRequest{Services: []string{name}})
	if err == nil || !strings.Contains(err.Error(), "still alive") {
		t.Fatalf("delete with a kill that does not land must fail loud, got %v", err)
	}
	if !strings.Contains(err.Error(), "delete saved") {
		t.Fatalf("delete kill failure must name the delete operation, got %v", err)
	}
	// Like pause, the delete itself is saved (config + registry are
	// gone); only the connections failed to die, and that is the
	// loud error above.
	dnew02AssertDeleted(t, name)
}

func TestDNew02DeleteServicesKillFailureIsError(t *testing.T) {
	dir := t.TempDir() // empty: no ss, no tcpkill on PATH
	ln, _, _ := c04EstablishedListener(t)
	name := "dnew02-delete-nokill"
	c04RegisterFixedAddrService(t, name, ln.Addr())
	t.Setenv("PATH", dir)

	err := deleteServices(deleteServicesRequest{Services: []string{name}})
	if err == nil || !strings.Contains(err.Error(), "close connections") {
		t.Fatalf("delete with no killers must fail loud, got %v", err)
	}
}

func TestDNew02DeleteServicesSkipsKillWithoutConnections(t *testing.T) {
	dir := t.TempDir() // empty: no ss, no tcpkill on PATH
	name := "dnew02-delete-noconn"
	port := c04FreePort(t)
	c04CreateRealService(t, name, port)
	t.Setenv("PATH", dir)

	if err := deleteServices(deleteServicesRequest{Services: []string{name}}); err != nil {
		t.Fatalf("delete without connections must succeed even with no killers: %v", err)
	}
	dnew02AssertDeleted(t, name)
}

func TestDNew02DeleteMissingSucceedsWithoutKill(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "ss.log")
	c04WriteFakeBin(t, dir, "ss", "#!/bin/sh\necho \"$@\" >> \""+logFile+"\"\nexit 0\n")
	r19SeedSocketConfig(t, &config.Config{})
	t.Setenv("PATH", dir)

	// F-A05 idempotence: deleting a missing service still succeeds,
	// and with no address known there is nothing to kill.
	if err := deleteServices(deleteServicesRequest{Services: []string{"dnew02-missing"}}); err != nil {
		t.Fatalf("deleteServices(missing) must succeed: %v", err)
	}
	if _, err := os.Stat(logFile); !os.IsNotExist(err) {
		t.Fatal("delete of a missing service must not invoke the connection killer")
	}
}

// Guard: updateServices replacement is a smooth handover — the old
// service's connections are NOT killed when it is swapped for a new
// generation. Only delete (and pause) kill.
func TestDNew02UpdateServicesDoesNotKillConnections(t *testing.T) {
	dir := t.TempDir()
	logFile := filepath.Join(dir, "ss.log")
	c04WriteFakeBin(t, dir, "ss", "#!/bin/sh\necho \"$@\" >> \""+logFile+"\"\nexit 0\n")
	name := "dnew02-update-nokill"
	port := c04FreePort(t)
	c04CreateRealService(t, name, port)
	newPort := c04FreePort(t)
	t.Setenv("PATH", dir)

	cfg := config.ServiceConfig{Name: name, Addr: fmt.Sprintf("127.0.0.1:%d", newPort)}
	if err := updateServices(updateServicesRequest{Data: []config.ServiceConfig{cfg}}); err != nil {
		t.Fatalf("update service: %v", err)
	}
	if _, err := os.Stat(logFile); !os.IsNotExist(err) {
		t.Fatal("updateServices replacement must not invoke the connection killer (smooth handover)")
	}
	if registry.ServiceRegistry().Get(name) == nil {
		t.Fatal("replacement service must be registered after update")
	}
}
