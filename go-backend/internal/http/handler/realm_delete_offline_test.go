// B-REALM-DEL / B-REALM-RES: realm DeleteService / ResumeService on an
// offline node must fail loudly (typed S-04 nodeOfflineError, like the
// gost path), never swallow. True-machine repro (2026-12-01): the
// pre-fix controlRealmForward returned nil for Delete/Resume, so an
// offline forwardDelete answered code 0 and deleted the DB row while
// the agent kept forwarding (:1632 still TLS-open); an offline resume
// marked the row Active while nothing was listening.
// Harness: nodeSwapFakeAgent — node 1 online (real WS fake agent),
// node 2 offline (row only, never connects). Shape mirrors
// f3SeedForwardOnNodes, with a realm tunnel and a realm kernel row per
// node: without a kernel row syncRealmNodes skips the node outright
// (nothing installed means nothing to remove — vacuous success is
// honest there), so the row is seeded to make the offline apply
// actually attempted.

package handler

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"
	"time"
)

// realmDelSeedForward creates a user, realm tunnel 41 (Type 1) and one
// active forward with a port on each given node, plus a realm kernel row
// (installed 2.9.6, running) on each node.
func realmDelSeedForward(t *testing.T, a *nodeSwapFakeAgent, nodeIDs []int64) *forwardRecord {
	t.Helper()
	r := a.h.repo
	nowMs := time.Now().UnixMilli()
	userID, err := r.CreateUser("realm-del-user", "hash", 1, 0, 0, 0, 10, 1, 0, nowMs)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := r.DB().Exec(`INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, inx)
		VALUES(41, 'realm-del-tunnel', 1.0, 1, 'tls', 2, ?, ?, 1, 0)`, nowMs, nowMs).Error; err != nil {
		t.Fatalf("insert tunnel: %v", err)
	}
	if err := r.DB().Exec(`UPDATE tunnel SET engine = 'realm' WHERE id = 41`).Error; err != nil {
		t.Fatalf("set engine realm: %v", err)
	}
	if err := r.DB().Exec(`INSERT INTO user_tunnel(user_id, tunnel_id, num, flow, flow_mib, in_flow, out_flow, flow_reset_time, exp_time, status)
		VALUES(?, 41, 10, 100000, 0, 0, 0, 1, ?, 1)`, userID, nowMs+86400000).Error; err != nil {
		t.Fatalf("insert user_tunnel: %v", err)
	}
	if err := r.DB().Exec(`INSERT INTO forward(user_id, user_name, name, tunnel_id, remote_addr, strategy, in_flow, out_flow, created_time, updated_time, status, inx)
		VALUES(?, ?, 'realm-del-fwd', 41, '1.1.1.1:443', 'fifo', 0, 0, ?, ?, 1, 0)`, userID, "realm-del-user", nowMs, nowMs).Error; err != nil {
		t.Fatalf("insert forward: %v", err)
	}
	fwdID := mustLastInsertID(t, r, "realm-del-fwd")
	for _, nodeID := range nodeIDs {
		if err := r.DB().Exec(`INSERT INTO forward_port(forward_id, node_id, port) VALUES(?, ?, 24511)`, fwdID, nodeID).Error; err != nil {
			t.Fatalf("insert forward_port: %v", err)
		}
		if err := r.DB().Exec(`INSERT INTO node_kernel(node_id, kernel_type, version, installed_version, status, enabled, created_time, updated_time)
			VALUES(?, 'realm', '2.9.6', '2.9.6', 'running', 1, ?, ?)`, nodeID, nowMs, nowMs).Error; err != nil {
			t.Fatalf("insert node_kernel: %v", err)
		}
	}
	return &forwardRecord{ID: fwdID, UserID: userID, TunnelID: 41, Status: 1}
}

func realmDelAssertOfflineError(t *testing.T, err error, wantNode int64) {
	t.Helper()
	if err == nil {
		t.Fatalf("B-REALM-DEL: realm control on an offline node must fail, got nil (caller would delete the DB row while the agent keeps forwarding)")
	}
	var offErr *nodeOfflineError
	if !errors.As(err, &offErr) {
		t.Fatalf("B-REALM-DEL: offline realm error must be a nodeOfflineError, got %T: %v", err, err)
	}
	if len(offErr.nodeIDs) != 1 || offErr.nodeIDs[0] != wantNode {
		t.Fatalf("B-REALM-DEL: offline realm error must name node %d, got %v", wantNode, offErr.nodeIDs)
	}
	if !isNodeOfflineOrTimeoutError(err) || !isNodeUnreachableError(err) {
		t.Fatalf("B-REALM-DEL: typed offline error must classify as offline/unreachable, got %v", err)
	}
}

// Control plane: offline delete fails loud through both the direct
// control and the dispatch funnel forwardDelete uses.
func TestRealmDelDeleteOfflineNodeFailsLoud(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{2})

	realmDelAssertOfflineError(t, a.h.controlRealmForward(forward, "DeleteService"), 2)
	realmDelAssertOfflineError(t, a.h.controlForwardServices(forward, "DeleteService", true), 2)
	if got := a.commandsOfType("KernelApply"); len(got) != 0 {
		t.Fatalf("B-REALM-DEL: offline node must receive no KernelApply, got %d", len(got))
	}
}

// Control plane: offline resume fails loud (B-REALM-RES) instead of
// marking the row Active while nothing listens.
func TestRealmDelResumeOfflineNodeFailsLoud(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{2})

	realmDelAssertOfflineError(t, a.h.controlRealmForward(forward, "ResumeService"), 2)
	realmDelAssertOfflineError(t, a.h.controlForwardServices(forward, "ResumeService", false), 2)
	if got := a.commandsOfType("KernelApply"); len(got) != 0 {
		t.Fatalf("B-REALM-RES: offline node must receive no KernelApply, got %d", len(got))
	}
}

// Control plane: online delete still renders (no over-blocking on the
// happy path) — the forward is dropped from node 1's realm config.
func TestRealmDelDeleteOnlineNodeSucceeds(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{1})

	if err := a.h.controlRealmForward(forward, "DeleteService"); err != nil {
		t.Fatalf("B-REALM-DEL: DeleteService on an online node must succeed, got %v", err)
	}
	if got := a.commandsOfType("KernelApply"); len(got) == 0 {
		t.Fatalf("B-REALM-DEL: online node must receive a KernelApply removing the forward")
	}
}

// Control plane: online resume still renders.
func TestRealmDelResumeOnlineNodeSucceeds(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{1})

	if err := a.h.controlRealmForward(forward, "ResumeService"); err != nil {
		t.Fatalf("B-REALM-RES: ResumeService on an online node must succeed, got %v", err)
	}
	if got := a.commandsOfType("KernelApply"); len(got) == 0 {
		t.Fatalf("B-REALM-RES: online node must receive a KernelApply restoring the forward")
	}
}

// Control plane, mixed nodes (gost pause parity): the online side is
// still rendered, and the offline side is still reported loudly.
func TestRealmDelDeleteMixedNodesRendersOnlineAndReportsOffline(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{1, 2})

	realmDelAssertOfflineError(t, a.h.controlRealmForward(forward, "DeleteService"), 2)
	if got := a.commandsOfType("KernelApply"); len(got) == 0 {
		t.Fatalf("B-REALM-DEL: online node in a mixed forward must still be rendered, got no KernelApply")
	}
}

// Regression: the F-3 pause leg keeps failing loudly on an offline
// node (wording verbatim — the F-3 true-machine receipt).
func TestRealmDelPauseOfflineNodeStillFailsLoud(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{2})

	err := a.h.controlRealmForward(forward, "PauseService")
	if err == nil {
		t.Fatalf("F-3: PauseService on an offline node must fail, got nil")
	}
	if err.Error() != "节点不在线，realm 暂停未下发，转发保持运行状态" {
		t.Fatalf("F-3: pause receipt must keep its verified wording, got %q", err.Error())
	}
}

// Delete-user funnel (cleanupForwardsDataPlane, offlineTolerant=false):
// an offline realm delete hard-fails and the DB row is kept.
func TestRealmDelDeleteUserFunnelKeepsRowOffline(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{2})

	deleted, err := a.h.cleanupForwardsDataPlane(41, []forwardRecord{*forward}, "用户", false)
	if err == nil {
		t.Fatalf("B-REALM-DEL: delete-user funnel must fail on an offline realm node, got nil (deleted=%v)", deleted)
	}
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 1 {
		t.Fatalf("B-REALM-DEL: delete-user funnel must keep the forward row on offline failure, status=%d", got)
	}
}

// Tunnel-delete funnel (cleanupForwardsDataPlane, offlineTolerant=true):
// the established X-P1-1 tolerant path — the row is deleted and the
// residue is cleaned by the reconnect re-render (same as gost). The
// typed error is what routes it there: isNodeUnreachableError must
// recognise it, or the tunnel delete would hard-fail instead. The log
// line proves the tolerant branch (not a silent success) was taken.
func TestRealmDelTunnelDeleteFunnelTolerantOffline(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := realmDelSeedForward(t, a, []int64{2})

	var logBuf bytes.Buffer
	oldLogOut := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(oldLogOut) })

	deleted, err := a.h.cleanupForwardsDataPlane(41, []forwardRecord{*forward}, "隧道", true)
	if err != nil {
		t.Fatalf("B-REALM-DEL: tunnel-delete funnel must take the X-P1-1 tolerant path on an offline realm node, got err %v", err)
	}
	if len(deleted) != 1 || deleted[0].ID != forward.ID {
		t.Fatalf("B-REALM-DEL: tunnel-delete funnel must report the forward deleted, got %+v", deleted)
	}
	if !strings.Contains(logBuf.String(), "node offline, forward marked for reconnect cleanup") {
		t.Fatalf("B-REALM-DEL: tunnel-delete funnel must log the offline-tolerant branch, log=%q", logBuf.String())
	}
}
