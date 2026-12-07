package handler

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/ws"
)

// X lane — ovo 2.1.42 第四轮复审修复（X-R4-NEW-01 / X-R4-NEW-02）：
//   - X-R4-NEW-01：转发侧 6 条用户面路径 + 薄封装 8 处丢弃类型化跳过集，
//     离线跳过只剩警告、无 pending、无 30 秒重试。测试先以旧签名写红
//     （复现问题，见 logs/red-run2.log：20/22 红），再随签名改动同步
//     更新断言形式；行为断言（回执 pending + 警告 + 排期）自始不变。
//   - X-R4-NEW-02：离线判型改走 errors.Is(err, ws.ErrNodeOffline)，
//     不再扫 "节点不在线" 文案；哨兵字面改写后仍须判离线。

// xR4P3SeedAdminAndTunnelH is xR4P3SeedAdminAndTunnel for a bare *Handler
// (nft fixture), which has no *cleanupAgent wrapper.
func xR4P3SeedAdminAndTunnelH(t *testing.T, h *Handler, tunnelID int64) {
	t.Helper()
	if err := h.repo.DB().Exec(`
		INSERT INTO user_tunnel(user_id, tunnel_id, speed_id, num, flow, in_flow, out_flow, flow_reset_time, exp_time, status)
		VALUES(1, ?, NULL, 99999, 99999, 0, 0, 1, 2727251700000, 1)
	`, tunnelID).Error; err != nil {
		t.Fatalf("seed user_tunnel: %v", err)
	}
}

// xR4P3SeedAdminAndTunnel seeds the admin user and its user_tunnel row
// for one tunnel (forwardCreate / forwardUpdate / batch HTTP surfaces
// require both).
func xR4P3SeedAdminAndTunnel(t *testing.T, a *cleanupAgent, tunnelID int64) {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil && !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("create user: %v", err)
	}
	// 离线脚手架节点的 Port 是单口 "30000"（NodeRecord.PortRange 即
	// 取 Port），显式口/换隧道口径会把它当允许范围拒掉与离线无关
	// 的口；放宽到全量以便测到同步面。
	if err := a.h.repo.DB().Exec(`UPDATE node SET port = '1000-65535' WHERE id = 1`).Error; err != nil {
		t.Fatalf("widen node port range: %v", err)
	}
	if err := a.h.repo.DB().Exec(`
		INSERT INTO user_tunnel(user_id, tunnel_id, speed_id, num, flow, in_flow, out_flow, flow_reset_time, exp_time, status)
		VALUES(1, ?, NULL, 99999, 99999, 0, 0, 1, 2727251700000, 1)
	`, tunnelID).Error; err != nil {
		t.Fatalf("seed user_tunnel: %v", err)
	}
}

func xR4P3RetryQueued(t *testing.T, a *cleanupAgent, nodeID int64) bool {
	t.Helper()
	a.h.upgradeMu.Lock()
	defer a.h.upgradeMu.Unlock()
	_, queued := a.h.nodeLocalRuntimeRetryQueued[nodeID]
	return queued
}

func xR4P3WarningsHave(warnings []string, substrs ...string) bool {
	for _, w := range warnings {
		hit := true
		for _, s := range substrs {
			if !strings.Contains(w, s) {
				hit = false
				break
			}
		}
		if hit {
			return true
		}
	}
	return false
}

// TestXR4P3ForwardCreateOfflineSkipWarnsAndRetries —— X-R4-NEW-01
// （mutations.go forwardCreate / createForwardWithPortRetry）。
// 入口离线时创建转发：回执仍是 code 0，但 warnings 须含 pending
// 行（跳过 + 已排期自动重试），且节点排期 30 秒重试。
func TestXR4P3ForwardCreateOfflineSkipWarnsAndRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	tunnelID := seedTunnelForNftables(t, a.h, "x-r4p3-create-tunnel", 1)
	xR4P3SeedAdminAndTunnel(t, a, tunnelID)

	res := httptest.NewRecorder()
	a.h.forwardCreate(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"tunnelId": tunnelID, "name": "x-r4p3-create", "remoteAddr": "203.0.113.5:443", "inPort": 30005,
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode create response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("create receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if !xR4P3WarningsHave(env.Data.Warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("create receipt warnings must carry the pending line, got %v (body=%s)", env.Data.Warnings, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("offline create skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3ForwardUpdateOfflineSkipWarnsAndRetries —— X-R4-NEW-01
// （mutations.go forwardUpdate）。入口离线时更新转发：同创建面口径。
func TestXR4P3ForwardUpdateOfflineSkipWarnsAndRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	xR4P3SeedAdminAndTunnel(t, a, fwd.TunnelID)

	res := httptest.NewRecorder()
	a.h.forwardUpdate(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"id": fwd.ID, "tunnelId": fwd.TunnelID, "name": "x-r4p3-upd",
		"remoteAddr": "203.0.113.9:8443", "inPort": 22020,
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode update response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("update receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if !xR4P3WarningsHave(env.Data.Warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("update receipt warnings must carry the pending line, got %v (body=%s)", env.Data.Warnings, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("offline update skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3ForwardBatchRedeployOfflineSkipIsPending —— X-R4-NEW-01 /
// EF-R4-NEW-01（mutations.go forwardBatchRedeploy）。离线跳过不得计
// success：须计 pending + 警告 + 30 秒重试排期（与 tunnelBatchRedeploy
// 同形）。
func TestXR4P3ForwardBatchRedeployOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	xR4P3SeedAdminAndTunnel(t, a, fwd.TunnelID)

	res := httptest.NewRecorder()
	a.h.forwardBatchRedeploy(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"ids": []int64{fwd.ID},
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			SuccessCount int `json:"successCount"`
			FailCount    int `json:"failCount"`
			PendingCount int `json:"pendingCount"`
			Pending      []struct {
				ID     int64  `json:"id"`
				Reason string `json:"reason"`
			} `json:"pending"`
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch redeploy response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch redeploy receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if env.Data.SuccessCount != 0 || env.Data.FailCount != 0 || env.Data.PendingCount != 1 {
		t.Fatalf("success/fail/pending = %d/%d/%d, want 0/0/1 (body=%s)", env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
	if len(env.Data.Pending) != 1 || !strings.Contains(env.Data.Pending[0].Reason, "已排期自动重试") {
		t.Fatalf("pending entries = %+v, want 1 with a queued-retry reason (body=%s)", env.Data.Pending, res.Body.String())
	}
	if !xR4P3WarningsHave(env.Data.Warnings, "不在线", "已跳过下发") {
		t.Fatalf("batch receipt warnings must name the offline skip, got %v (body=%s)", env.Data.Warnings, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("batch redeploy pending must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3ForwardBatchRedeployNftOfflineSkipIsPending —— X-R4-NEW-01 /
// EF-R4-NEW-01（forwardBatchRedeploy nft 分支）：nft 节点 SSH 不可达时
// reconcile 失败须走 pending（与 tunnelBatchRedeploy nft 分支同形），
// 不再计 fail。
func TestXR4P3ForwardBatchRedeployNftOfflineSkipIsPending(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	// SSH 指向本地已关闭端口：拨号即刻被拒（不是超时挂起）。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("open probe listener: %v", err)
	}
	closedPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	seedNftablesSSHConfigWithHost(t, h, fixture.nodeID, "127.0.0.1", closedPort)
	tunnelID := seedTunnelForNftables(t, h, "x-r4p3-nft-batch-tunnel", fixture.nodeID)
	fwd := seedForwardForNftables(t, h, tunnelID, fixture.nodeID, "203.0.113.9:9001", 22000)
	xR4P3SeedAdminAndTunnelH(t, h, tunnelID)

	res := httptest.NewRecorder()
	h.forwardBatchRedeploy(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"ids": []int64{fwd.ID},
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			SuccessCount int `json:"successCount"`
			FailCount    int `json:"failCount"`
			PendingCount int `json:"pendingCount"`
			Pending      []struct {
				ID     int64  `json:"id"`
				Reason string `json:"reason"`
			} `json:"pending"`
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch redeploy response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch redeploy receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if env.Data.SuccessCount != 0 || env.Data.FailCount != 0 || env.Data.PendingCount != 1 {
		t.Fatalf("success/fail/pending = %d/%d/%d, want 0/0/1 (body=%s)", env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
	if len(env.Data.Pending) != 1 || !strings.Contains(env.Data.Pending[0].Reason, "已排期自动重试") {
		t.Fatalf("pending entries = %+v, want 1 with a queued-retry reason (body=%s)", env.Data.Pending, res.Body.String())
	}
	h.upgradeMu.Lock()
	_, queued := h.nodeLocalRuntimeRetryQueued[fixture.nodeID]
	h.upgradeMu.Unlock()
	if !queued {
		t.Fatal("nft batch pending must schedule the 30s node-local-runtime retry")
	}
}

// TestXR4P3ForwardBatchChangeTunnelOfflineSkipIsPending —— X-R4-NEW-01 /
// EF-R4-NEW-01（mutations.go forwardBatchChangeTunnel）。换隧道后下发
// 跳过：不得计 success，须计 pending + 警告 + 排期。
func TestXR4P3ForwardBatchChangeTunnelOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	xR4P3SeedAdminAndTunnel(t, a, fwd.TunnelID)
	targetTunnelID := seedTunnelForNftables(t, a.h, "x-r4p3-change-target", 1)
	xR4P3SeedAdminAndTunnel(t, a, targetTunnelID)

	res := httptest.NewRecorder()
	a.h.forwardBatchChangeTunnel(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"forwardIds": []int64{fwd.ID}, "targetTunnelId": targetTunnelID,
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			SuccessCount int `json:"successCount"`
			FailCount    int `json:"failCount"`
			PendingCount int `json:"pendingCount"`
			Pending      []struct {
				ID     int64  `json:"id"`
				Reason string `json:"reason"`
			} `json:"pending"`
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch change-tunnel response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch change-tunnel receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if env.Data.SuccessCount != 0 || env.Data.FailCount != 0 || env.Data.PendingCount != 1 {
		t.Fatalf("success/fail/pending = %d/%d/%d, want 0/0/1 (body=%s)", env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
	if len(env.Data.Pending) != 1 || !strings.Contains(env.Data.Pending[0].Reason, "已排期自动重试") {
		t.Fatalf("pending entries = %+v, want 1 with a queued-retry reason (body=%s)", env.Data.Pending, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("batch change-tunnel pending must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3SpeedLimitResyncOfflineSkipRetries —— X-R4-NEW-01
// （mutations.go resyncForwardsForSpeedLimit）。限速重推跳过离线节点
// 时，warnings 须含 pending 行且排期重试。
func TestXR4P3SpeedLimitResyncOfflineSkipRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)

	warnings := a.h.resyncForwardsForSpeedLimit(1, []int64{fwd.ID})
	if !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("speed-limit resync warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("speed-limit resync skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3SyncUserMaxConnOfflineSkipWarnsAndRetries —— X-R4-NEW-01
// （mutations.go syncUserMaxConnForwards）。最大连接数同步跳过离线
// 节点时须带回跳过集；调用方（userUpdate）据此标 pending 行并排期重试。
func TestXR4P3SyncUserMaxConnOfflineSkipWarnsAndRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	_ = fwd

	warnings, skipped, err := a.h.syncUserMaxConnForwards(1)
	if err != nil {
		t.Fatalf("syncUserMaxConnForwards(offline node) = %v, want nil error with a pending skip", err)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("syncUserMaxConnForwards skipped = %v, want [1]", skipped)
	}
	// 调用方收口：pending 行 + 排期。
	warnings = a.h.appendSkippedPendingWarning(warnings, skipped)
	if !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("max-conn sync warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("max-conn sync skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3UserTunnelAssignOfflineSkipWarnsAndRetries —— X-R4-NEW-01
// （mutations.go upsertUserTunnel / syncUserTunnelForwards）。用户隧道
// 分配后转发重下发跳过离线节点：回执不得悄悄成功，须带 pending 警告
// 并排期重试；失势 limiter 清理不得碰跳过节点（离线节点发不出命令，
// 本断言以“未向离线节点发 DeleteLimiters”刻画——offline agent 无
// 会话，任何命令都发不出去，故以排期 + 回执断言为主）。
func TestXR4P3UserTunnelAssignOfflineSkipWarnsAndRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, time.Now().UnixMilli()+86400000, 1, 1, 100, 1, 0, time.Now().UnixMilli()); err != nil {
		t.Fatalf("create user: %v", err)
	}

	res := httptest.NewRecorder()
	a.h.userTunnelAssign(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"userId": 1, "tunnelId": fwd.TunnelID,
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode user-tunnel assign response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("user-tunnel assign receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if !xR4P3WarningsHave(env.Data.Warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("user-tunnel assign receipt warnings must carry the pending line, got %v (body=%s)", env.Data.Warnings, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("user-tunnel sync skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3SyncUserTunnelForwardsOfflineSkipIsPending —— X-R4-NEW-01
// （mutations.go syncUserTunnelForwards，直测）。跳过集随 error 一并
// 回传；调用方据此标 pending 行并排期重试。
func TestXR4P3SyncUserTunnelForwardsOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	_ = fwd

	skipped, err := a.h.syncUserTunnelForwards(1, fwd.TunnelID)
	if err != nil {
		t.Fatalf("syncUserTunnelForwards(offline node) = %v, want nil error with a pending skip", err)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("syncUserTunnelForwards skipped = %v, want [1]", skipped)
	}
	// 调用方收口：pending 行 + 排期。
	if warnings := a.h.appendSkippedPendingWarning(nil, skipped); !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("user-tunnel forward sync warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("user-tunnel forward sync skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3RollbackForwardMutationOfflineSkipIsPending —— X-R4-NEW-01
// （mutations.go rollbackForwardMutation，直测）。回滚重推跳过离线节点
// 时不得报“补偿已确认”：须带回跳过集；调用方据此标 pending 并排期重试。
func TestXR4P3RollbackForwardMutationOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	ports, err := a.h.listForwardPorts(fwd.ID)
	if err != nil {
		t.Fatalf("list forward ports: %v", err)
	}

	skipped, err := a.h.rollbackForwardMutation(fwd, ports)
	if err != nil {
		t.Fatalf("rollbackForwardMutation(offline node) = %v, want nil error with a pending skip", err)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("rollbackForwardMutation skipped = %v, want [1]", skipped)
	}
	// 调用方收口：pending 行 + 排期。
	if warnings := a.h.appendSkippedPendingWarning(nil, skipped); !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("rollback repush warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("rollback repush skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3SwitchTunnelEngineOfflineSkipIsPending —— X-R4-NEW-01
// （realm.go switchTunnelEngine，直测 realm→gost）。切换跳过离线节点
// 时不得报成功：须带回跳过集；调用方（tunnelUpdate）据此标 pending
// 并排期重试。
func TestXR4P3SwitchTunnelEngineOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd, _ := seedEFR3P3RealmForwards(t, a)

	skipped, _, err := a.h.switchTunnelEngine(fwd.TunnelID, true, []int64{1}, []int64{1})
	if err != nil {
		t.Fatalf("switchTunnelEngine(realm->gost, offline node) = %v, want nil error with a pending skip", err)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("switchTunnelEngine skipped = %v, want [1]", skipped)
	}
	// 调用方收口：pending 行 + 排期。
	if warnings := a.h.appendSkippedPendingWarning(nil, skipped); !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("engine-switch warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("engine-switch skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3ApplyRelayRemoteAddrOfflineSkipIsPending —— X-R4-NEW-01
// （kernel_relay.go applyRelayRemoteAddr，直测）。重算地址后重推跳过
// 离线节点时须带回跳过集；调用方（resync 三面）据此标 pending 并排期重试。
func TestXR4P3ApplyRelayRemoteAddrOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)

	skipped, err := a.h.applyRelayRemoteAddr(fwd, "203.0.113.2:443")
	if err != nil {
		t.Fatalf("applyRelayRemoteAddr(offline node) = %v, want nil error with a pending skip", err)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("applyRelayRemoteAddr skipped = %v, want [1]", skipped)
	}
	// 调用方收口：pending 行 + 排期。
	if warnings := a.h.appendSkippedPendingWarning(nil, skipped); !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("relay retarget warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("relay retarget skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// xR4P3SeedManagedRelay seeds one managed relay forward whose stored
// RemoteAddr differs from the recomputed relay target, on the offline
// node 1: inbound Listen 0.0.0.0:8443 (share address resolves to the
// node's ServerIP 127.0.0.1, so the target is 127.0.0.1:8443).
func xR4P3SeedManagedRelay(t *testing.T, a *cleanupAgent) (row *model.NodeInbound, tunnelID int64) {
	t.Helper()
	now := time.Now().UnixMilli()
	tunnelID = seedTunnelForNftables(t, a.h, "x-r4p3-relay-tunnel", 1)
	row = &model.NodeInbound{
		NodeID: 1, Name: "x-r4p3-landing", Protocol: "vless",
		Listen: "0.0.0.0", Port: 8443, CreatedTime: now, UpdatedTime: now,
	}
	if err := a.h.repo.DB().Create(row).Error; err != nil {
		t.Fatalf("seed inbound: %v", err)
	}
	fwd := seedForwardForNftables(t, a.h, tunnelID, 1, "203.0.113.1:8443", 22030)
	if err := a.h.repo.CreateInboundRelay(&model.NodeInboundRelay{
		InboundID: row.ID, ForwardID: fwd.ID, Name: "x-r4p3-relay", Managed: 1, CreatedTime: now,
	}); err != nil {
		t.Fatalf("seed relay: %v", err)
	}
	return row, tunnelID
}

// TestXR4P3RetargetRelaysOfflineSkipIsPending —— X-R4-NEW-01
// （kernel_external.go retargetRelays）。中转重定向跳过离线节点时，
// 跳过不是失败（不进 problems），须带回跳过集；调用方据此标 pending
// 并排期重试（inboundExternalUpdate 单独成句、remote_source 走
// noticeErr 不进完整性门）。
func TestXR4P3RetargetRelaysOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	row, _ := xR4P3SeedManagedRelay(t, a)

	problems, skipped := a.h.retargetRelays(row)
	if len(problems) != 0 {
		t.Fatalf("retargetRelays problems = %v, want none (offline skip is pending, not a failure)", problems)
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("retargetRelays skipped = %v, want [1]", skipped)
	}
	// 调用方收口：pending 行 + 排期。
	if warnings := a.h.appendSkippedPendingWarning(nil, skipped); !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("retargetRelays pending line must render, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("retarget skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3ResyncManagedRelayRemoteAddrsOfflineSkipRetries —— X-R4-NEW-01
// （kernel_relay.go resyncManagedRelayRemoteAddrsForTunnel）。隧道中转
// 目标重算跳过离线节点时，warnings 须含 pending 行且排期重试。
func TestXR4P3ResyncManagedRelayRemoteAddrsOfflineSkipRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	_, tunnelID := xR4P3SeedManagedRelay(t, a)

	warnings := a.h.resyncManagedRelayRemoteAddrsForTunnel(tunnelID)
	if !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("relay resync warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("relay resync skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3SyncRelayProxyProtocolOfflineSkipRetries —— X-R4-NEW-01
// （kernel_protect.go syncRelayProxyProtocol）。PROXY 开关同步跳过离线
// 节点时，warnings 须含 pending 行且排期重试。
func TestXR4P3SyncRelayProxyProtocolOfflineSkipRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	now := time.Now().UnixMilli()
	tunnelID := seedTunnelForNftables(t, a.h, "x-r4p3-pp-tunnel", 1)
	xrayID := fix5SeedKernel(t, a.h, 1, "xray")
	row := fix5SeedInbound(t, a.h, xrayID, 1, "x-r4p3-pp-x", "vless", 28413, 1)
	fwd := seedForwardForNftables(t, a.h, tunnelID, 1, "1.1.1.1:443", 20213)
	if err := a.h.repo.UpdateForward(fwd.ID, fwd.Name, fwd.TunnelID, fwd.RemoteAddr, fwd.Strategy, now,
		fwd.SpeedID, fwd.MaxConn, fwd.IPMaxConn, fwd.IPSpeedID, 0, 0, 0); err != nil {
		t.Fatalf("set send=0: %v", err)
	}
	if err := a.h.repo.CreateInboundRelay(&model.NodeInboundRelay{
		InboundID: row.ID, ForwardID: fwd.ID, Name: "rel", Managed: 1, CreatedTime: now,
	}); err != nil {
		t.Fatalf("seed relay: %v", err)
	}
	stored, err := a.h.repo.GetNodeInbound(row.ID)
	if err != nil || stored == nil {
		t.Fatalf("get inbound: %v", err)
	}

	warnings := a.h.syncRelayProxyProtocol(*stored)
	if !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("proxy-protocol sync warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("proxy-protocol sync skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3InboundRelayCreateOfflineSkipWarnsAndRetries —— X-R4-NEW-01
// （kernel_relay.go createRelayForward / inboundRelayCreate）。新建中转
// 时首次同步跳过离线节点：回执仍是 code 0，但 warnings 须含 pending
// 行且排期重试（服务未落地不得悄悄报成功）。
func TestXR4P3InboundRelayCreateOfflineSkipWarnsAndRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	tunnelID := seedTunnelForNftables(t, a.h, "x-r4p3-relay-create-tunnel", 1)
	xR4P3SeedAdminAndTunnel(t, a, tunnelID)
	now := time.Now().UnixMilli()
	row := &model.NodeInbound{
		NodeID: 1, Name: "x-r4p3-relay-create-in", Protocol: "vless",
		Listen: "0.0.0.0", Port: 8443, CreatedTime: now, UpdatedTime: now,
	}
	if err := a.h.repo.DB().Create(row).Error; err != nil {
		t.Fatalf("seed inbound: %v", err)
	}

	res := httptest.NewRecorder()
	a.h.inboundRelayCreate(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"inboundId": row.ID, "tunnelId": tunnelID, "inPort": 30006, "name": "x-r4p3-relay",
	}))
	var env struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Warning string `json:"warning"`
		Data    struct {
			ID        int64 `json:"id"`
			ForwardID int64 `json:"forwardId"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode relay create response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("relay create receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	joined := env.Warning
	if !strings.Contains(joined, "已排期自动重试") || !strings.Contains(joined, "不在线") {
		t.Fatalf("relay create receipt warning must carry the pending line, got warning=%q (body=%s)", env.Warning, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("relay create skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3TunnelDeleteForwardMigrationOfflineSkipRetries —— X-R4-NEW-01
// （tunnel_delete_resolution.go applyTunnelDeleteForwardMigration）。
// 删隧道迁移转发时下发跳过离线节点：warnings 须含 pending 行且排期重试。
func TestXR4P3TunnelDeleteForwardMigrationOfflineSkipRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	targetTunnelID := seedTunnelForNftables(t, a.h, "x-r4p3-migrate-target", 1)
	oldPorts, err := a.h.listForwardPorts(fwd.ID)
	if err != nil {
		t.Fatalf("list forward ports: %v", err)
	}

	warnings, err := a.h.applyTunnelDeleteForwardMigration(tunnelForwardMigrationPlan{
		forward: fwd, oldPorts: oldPorts, targetTunnelID: targetTunnelID,
		targetPort: 22020, keptNodeIDs: []int64{1},
	})
	if err != nil {
		t.Fatalf("applyTunnelDeleteForwardMigration(offline node) = %v, want nil error with a pending skip", err)
	}
	if !xR4P3WarningsHave(warnings, "不在线", "已跳过下发", "已排期自动重试") {
		t.Fatalf("migration warnings must carry the pending line, got %v", warnings)
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("migration skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3TunnelUpdateEngineSwitchOfflineSkipWarnsAndRetries —— X-R4-NEW-01
// （realm.go switchTunnelEngine 经 tunnelUpdate）。realm→gost 切换跳过
// 离线节点：回执仍是 code 0“已保存”，但须带 pending 警告并排期重试。
func TestXR4P3TunnelUpdateEngineSwitchOfflineSkipWarnsAndRetries(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd, _ := seedEFR3P3RealmForwards(t, a)

	res := httptest.NewRecorder()
	a.h.tunnelUpdate(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"id": fwd.TunnelID, "engine": "gost",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	}))
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode tunnel update response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("tunnel update receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	joined := strings.Join(env.Data.Warnings, "\n") + "\n" + env.Msg
	if !strings.Contains(joined, "已排期自动重试") || !strings.Contains(joined, "不在线") {
		t.Fatalf("tunnel update receipt must carry the pending line, got msg=%q warnings=%v (body=%s)", env.Msg, env.Data.Warnings, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("engine-switch skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR4P3OfflineClassificationUsesSentinelNotText —— X-R4-NEW-02。
// 哨兵字面改写后仍须判离线，旧文案不得再判离线：中心分类器、
// reconcileFailureNote 与延迟归因一律走 errors.Is(err, ws.ErrNodeOffline)。
func TestXR4P3OfflineClassificationUsesSentinelNotText(t *testing.T) {
	orig := ws.ErrNodeOffline
	ws.ErrNodeOffline = errors.New("node is offline (rewritten sentinel)")
	defer func() { ws.ErrNodeOffline = orig }()

	rewritten := ws.ErrNodeOffline
	if !isNodeOfflineOrTimeoutError(rewritten) {
		t.Fatal("rewritten offline sentinel must still classify as offline (old code: text scan misses it)")
	}
	if reason, ok := deferTunnelRuntimeApplyReason(rewritten); !ok || reason != "offline" {
		t.Fatalf("deferTunnelRuntimeApplyReason(rewritten sentinel) = (%q, %v), want (\"offline\", true)", reason, ok)
	}
	if isNodeOfflineOrTimeoutError(errors.New("节点不在线")) {
		t.Fatal("the old literal text must no longer classify as offline once the sentinel is rewritten")
	}
	if note := reconcileFailureNote([]kernelReconcileFailure{{KernelType: "xray", Err: rewritten}}, "白名单", "白名单"); note != "" {
		t.Fatalf("reconcileFailureNote(rewritten sentinel) = %q, want empty (offline failures are not real failures)", note)
	}
	if note := reconcileFailureNote([]kernelReconcileFailure{{KernelType: "xray", Err: errors.New("节点不在线")}}, "白名单", "白名单"); note == "" {
		t.Fatal("reconcileFailureNote(old literal text) must no longer be skipped as offline once the sentinel is rewritten")
	}
	if got := latencyCommandError(rewritten); got != "节点离线" {
		t.Fatalf("latencyCommandError(rewritten sentinel) = %q, want \"节点离线\"", got)
	}
	if got := latencyCommandError(errors.New("节点不在线")); got == "节点离线" {
		t.Fatalf("latencyCommandError(old literal text) = %q, must no longer map to \"节点离线\" once the sentinel is rewritten", got)
	}
}

// TestXR4P3WrappedSentinelClassifiesOffline —— X-R4-NEW-02 守卫：
// %w 包装的哨兵仍须判离线（链不断）。
func TestXR4P3WrappedSentinelClassifiesOffline(t *testing.T) {
	wrapped := fmt.Errorf("节点下发失败: %w", ws.ErrNodeOffline)
	if !isNodeOfflineOrTimeoutError(wrapped) {
		t.Fatalf("isNodeOfflineOrTimeoutError(%%w-wrapped sentinel) = false, want true (%v)", wrapped)
	}
	if reason, ok := deferTunnelRuntimeApplyReason(wrapped); !ok || reason != "offline" {
		t.Fatalf("deferTunnelRuntimeApplyReason(wrapped sentinel) = (%q, %v), want (\"offline\", true)", reason, ok)
	}
	if got := latencyCommandError(wrapped); got != "节点离线" {
		t.Fatalf("latencyCommandError(wrapped sentinel) = %q, want \"节点离线\"", got)
	}
}

// TestXR4P3SentinelRewriteKeepsKernelPending —— X-R4-NEW-02 端到端：
// 哨兵字面改写后，applyKernelWithMode 撞上离线仍须置 pending（不是
// error）；旧口径（文案扫描）会把改写后的哨兵误判成硬失败。
func TestXR4P3SentinelRewriteKeepsKernelPending(t *testing.T) {
	orig := ws.ErrNodeOffline
	ws.ErrNodeOffline = errors.New("node is offline (rewritten sentinel)")
	defer func() { ws.ErrNodeOffline = orig }()

	a := newOfflineRedeployAgent(t)
	kernelID := fix5SeedKernel(t, a.h, 1, "xray")
	if err := a.h.applyKernelWithMode(kernelID, false, nil, false); err == nil {
		t.Fatal("applyKernelWithMode(offline node) must fail, got nil")
	}
	k, err := a.h.repo.GetNodeKernel(kernelID)
	if err != nil || k == nil {
		t.Fatalf("get kernel: %v", err)
	}
	if k.Status != kernelStatusPending {
		t.Fatalf("offline kernel status = %q, want %q (pending, not error)", k.Status, kernelStatusPending)
	}
}

// TestXR4P3OnlineStillSucceeds —— 反向守卫：在线节点各面仍报成功、
// 无 pending、无排期。
func TestXR4P3OnlineStillSucceeds(t *testing.T) {
	a := newCleanupAgent(t)
	fwd := seedEFR3P3GostForward(t, a)
	xR4P3SeedAdminAndTunnel(t, a, fwd.TunnelID)

	res := httptest.NewRecorder()
	a.h.forwardBatchRedeploy(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"ids": []int64{fwd.ID},
	}))
	var env struct {
		Code int `json:"code"`
		Data struct {
			SuccessCount int `json:"successCount"`
			FailCount    int `json:"failCount"`
			PendingCount int `json:"pendingCount"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch redeploy response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 || env.Data.SuccessCount != 1 || env.Data.FailCount != 0 || env.Data.PendingCount != 0 {
		t.Fatalf("online batch redeploy = code %d success/fail/pending %d/%d/%d, want 0 1/0/0 (body=%s)",
			env.Code, env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
	if xR4P3RetryQueued(t, a, 1) {
		t.Fatal("online redeploy must not schedule a retry")
	}
}
