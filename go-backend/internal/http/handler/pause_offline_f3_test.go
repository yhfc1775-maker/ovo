// F-3: PauseService on an offline node must fail loudly, never swallow.
// True-machine repro (2026-12-01): agent alive but disconnected from the
// panel keeps forwarding with its old config; the old swallow in
// controlForwardServices returned nil, so the expiry job marked the user
// disabled and the forward paused in DB while traffic kept flowing — and
// DisableUser removed the user from ListExpiredActiveUserIDs, so the
// failed pause was never retried.
// Fix under test:
//   - controlForwardServices collects offline nodes for PauseService and
//     returns nodeOfflineError (S-04 style), pausing online nodes first;
//   - manual pause / batch pause / expiry / quota callers already fail
//     visibly on a non-nil error (row stays Active);
//   - disableExpiredUsers / disableExpiredUserTunnels retry pauses of
//     already-disabled expired users/tunnels every minute.
// Harness: nodeSwapFakeAgent — node 1 online (real WS fake agent), node 2
// offline (row only, never connects). Shape mirrors f4SeedForwardOnNode.

package handler

import (
	"errors"
	"testing"
	"time"
)

// f3SeedForwardOnNodes creates a user, tunnel 41 (Type 1, tls) and one
// active forward with a port on each given node. userExpMs / utExpMs are
// the user and user_tunnel expiry times (0 = never expires).
func f3SeedForwardOnNodes(t *testing.T, a *nodeSwapFakeAgent, user string, userExpMs, utExpMs int64, nodeIDs []int64) *forwardRecord {
	t.Helper()
	r := a.h.repo
	nowMs := time.Now().UnixMilli()
	userID, err := r.CreateUser(user, "hash", 1, userExpMs, 0, 0, 10, 1, 0, nowMs)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := r.DB().Exec(`INSERT INTO tunnel(id, name, traffic_ratio, type, protocol, flow, created_time, updated_time, status, inx)
		VALUES(41, 'f3-tunnel', 1.0, 1, 'tls', 2, ?, ?, 1, 0)`, nowMs, nowMs).Error; err != nil {
		t.Fatalf("insert tunnel: %v", err)
	}
	if err := r.DB().Exec(`INSERT INTO user_tunnel(user_id, tunnel_id, num, flow, flow_mib, in_flow, out_flow, flow_reset_time, exp_time, status)
		VALUES(?, 41, 10, 100000, 0, 0, 0, 1, ?, 1)`, userID, utExpMs).Error; err != nil {
		t.Fatalf("insert user_tunnel: %v", err)
	}
	if err := r.DB().Exec(`INSERT INTO forward(user_id, user_name, name, tunnel_id, remote_addr, strategy, in_flow, out_flow, created_time, updated_time, status, inx)
		VALUES(?, ?, 'f3-fwd', 41, '203.0.113.1:443', 'fifo', 0, 0, ?, ?, 1, 0)`, userID, user, nowMs, nowMs).Error; err != nil {
		t.Fatalf("insert forward: %v", err)
	}
	fwdID := mustLastInsertID(t, r, "f3-fwd")
	for _, nodeID := range nodeIDs {
		if err := r.DB().Exec(`INSERT INTO forward_port(forward_id, node_id, port) VALUES(?, ?, 24511)`, fwdID, nodeID).Error; err != nil {
			t.Fatalf("insert forward_port: %v", err)
		}
	}
	return &forwardRecord{ID: fwdID, UserID: userID, TunnelID: 41, Status: 1}
}

func f3AssertOfflineError(t *testing.T, err error, wantNode int64) {
	t.Helper()
	if err == nil {
		t.Fatalf("F-3: PauseService on an offline node must fail, got nil (row would be marked paused while the agent keeps forwarding)")
	}
	var offErr *nodeOfflineError
	if !errors.As(err, &offErr) {
		t.Fatalf("F-3: offline pause error must be a nodeOfflineError, got %T: %v", err, err)
	}
	if len(offErr.nodeIDs) != 1 || offErr.nodeIDs[0] != wantNode {
		t.Fatalf("F-3: offline pause must name node %d, got %v", wantNode, offErr.nodeIDs)
	}
}

// Control plane: offline pause fails loud and delivers nothing.
func TestF3PauseOfflineNodeFailsLoud(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := f3SeedForwardOnNodes(t, a, "f3-user", 0, time.Now().UnixMilli()+86400000, []int64{2})

	f3AssertOfflineError(t, a.h.controlForwardServices(forward, "PauseService", false), 2)
	if got := a.commandsOfType("PauseService"); len(got) != 0 {
		t.Fatalf("F-3: offline node must receive no PauseService command, got %d", len(got))
	}
}

// Control plane: online pause still works (no regression on the happy path).
func TestF3PauseOnlineNodeSucceeds(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := f3SeedForwardOnNodes(t, a, "f3-user", 0, time.Now().UnixMilli()+86400000, []int64{1})

	if err := a.h.controlForwardServices(forward, "PauseService", false); err != nil {
		t.Fatalf("F-3: PauseService on an online node must succeed, got %v", err)
	}
	if got := a.commandsOfType("PauseService"); len(got) == 0 {
		t.Fatalf("F-3: online node must receive a PauseService command")
	}
}

// Control plane: a forward spanning an online and an offline node pauses
// the online side and still reports the offline side loudly.
func TestF3PauseMixedNodesPausesOnlineAndReportsOffline(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	forward := f3SeedForwardOnNodes(t, a, "f3-user", 0, time.Now().UnixMilli()+86400000, []int64{1, 2})

	f3AssertOfflineError(t, a.h.controlForwardServices(forward, "PauseService", false), 2)
	if got := a.commandsOfType("PauseService"); len(got) == 0 {
		t.Fatalf("F-3: online node in a mixed forward must still be paused, got no PauseService command")
	}
}

// Expiry job (F-3 repro shape): expired user, forward on an offline node.
// The user is still disabled, but the forward must stay Active — the panel
// must not claim paused — and the retry sweep must not lie either while
// the node stays offline.
func TestF3ExpiredDisableOfflinePauseKeepsForwardActive(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	nowMs := time.Now().UnixMilli()
	forward := f3SeedForwardOnNodes(t, a, "f3-exp-off", nowMs-3600*1000, nowMs+86400000, []int64{2})

	a.h.disableExpiredUsers(nowMs)
	state, err := a.h.repo.GetUserAuthState(forward.UserID)
	if err != nil {
		t.Fatalf("get user state: %v", err)
	}
	if state.Status != 0 {
		t.Fatalf("F-3: expired user must still be disabled, status=%d", state.Status)
	}
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 1 {
		t.Fatalf("F-3: forward on an offline node must stay Active after a failed pause, status=%d (panel must not claim paused)", got)
	}
	if got := a.commandsOfType("PauseService"); len(got) != 0 {
		t.Fatalf("F-3: offline node must receive no PauseService command, got %d", len(got))
	}

	a.h.retryExpiredDisabledUserPauses(nowMs)
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 1 {
		t.Fatalf("F-3: retry with the node still offline must keep the forward Active, status=%d", got)
	}
}

// Expiry job, online node: user disabled AND forward actually paused.
func TestF3ExpiredDisableOnlinePauseLands(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	nowMs := time.Now().UnixMilli()
	forward := f3SeedForwardOnNodes(t, a, "f3-exp-on", nowMs-3600*1000, nowMs+86400000, []int64{1})

	a.h.disableExpiredUsers(nowMs)
	state, err := a.h.repo.GetUserAuthState(forward.UserID)
	if err != nil {
		t.Fatalf("get user state: %v", err)
	}
	if state.Status != 0 {
		t.Fatalf("F-3: expired user must be disabled, status=%d", state.Status)
	}
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 0 {
		t.Fatalf("F-3: forward on an online node must be paused by the expiry job, status=%d", got)
	}
	if got := a.commandsOfType("PauseService"); len(got) == 0 {
		t.Fatalf("F-3: online node must receive a PauseService command")
	}
}

// Retry carrier: a user already disabled by an earlier tick (pause failed
// then) whose forward is still active gets paused once the node is back.
func TestF3RetrySweepPausesAlreadyDisabledExpiredUser(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	nowMs := time.Now().UnixMilli()
	forward := f3SeedForwardOnNodes(t, a, "f3-retry", nowMs-3600*1000, nowMs+86400000, []int64{1})

	// Simulate the earlier tick: user disabled, forward still active.
	if err := a.h.repo.DisableUser(forward.UserID, nowMs); err != nil {
		t.Fatalf("disable user: %v", err)
	}
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 1 {
		t.Fatalf("precondition: forward must start Active, got %d", got)
	}

	a.h.retryExpiredDisabledUserPauses(nowMs)
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 0 {
		t.Fatalf("F-3: retry sweep must pause the forward of an already-disabled expired user, status=%d", got)
	}
	if got := a.commandsOfType("PauseService"); len(got) == 0 {
		t.Fatalf("F-3: retry sweep must deliver a PauseService command")
	}
}

// Tunnel-expiry job (same gap, grant level): expired user_tunnel grant on
// an offline node — grant disabled, forward stays Active, retry does not lie.
func TestF3ExpiredTunnelDisableOfflinePauseKeepsForwardActive(t *testing.T) {
	a := newNodeSwapFakeAgent(t)
	nowMs := time.Now().UnixMilli()
	forward := f3SeedForwardOnNodes(t, a, "f3-tun-off", 0, nowMs-3600*1000, []int64{2})

	a.h.disableExpiredUserTunnels(nowMs)
	items, err := a.h.repo.ListExpiredDisabledUserTunnels(nowMs)
	if err != nil {
		t.Fatalf("list expired disabled tunnels: %v", err)
	}
	found := false
	for _, item := range items {
		if item.UserID == forward.UserID && item.TunnelID == 41 {
			found = true
		}
	}
	if !found {
		t.Fatalf("F-3: expired user tunnel grant must be disabled, items=%+v", items)
	}
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 1 {
		t.Fatalf("F-3: forward on an offline node must stay Active after a failed tunnel-expiry pause, status=%d", got)
	}

	a.h.retryExpiredDisabledUserTunnelPauses(nowMs)
	if got := c05ForwardStatus(t, a.h.repo, forward.ID); got != 1 {
		t.Fatalf("F-3: tunnel retry with the node still offline must keep the forward Active, status=%d", got)
	}
}
