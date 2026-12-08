package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// EF 2.1.42 第九轮复审跟进（EF-R9-NEW-01/02）。
//
// EF-R9-NEW-01：其余 3 处删除类 syncRealmNodes 调用点仍静默丢弃离线
// 跳过——离线跳过返回 nil error，各漏斗 err != nil 才记日志/警告的
// 分支根本不触发，syncRealmNodes 自身也不记跳过日志。修复选型：
//   - deleteForwardServicesOnNodeBatchWithTimeout 的 realm 分支（9 处
//     调用方的共享漏斗）：在漏斗内记日志点名（节点 + 转发 + 重连后收敛）。
//   - deleteNodeByIDAfterGuardsOutcome 级联删隧道收尾：记日志点名
//     （隧道 + 跳过的入口节点 + 重连后收敛）。
//   - deleteTunnelByIDWithOutcome 删隧道后收敛：跳过集进既有
//     outcome.RuntimeWarnings（删隧道回执通道，单删/批量删/resolution
//     三路均已合并），并记日志点名。
// 确认待定不是跳过，不进警告/日志。残留本身随节点重连重渲染自收敛，
// 本修复补的是信号，不是收敛载体。

// TestEFR9P3DeleteForwardBatchRealmOfflineSkipLogs ——
// EF-R9-NEW-01 调用点 1（离线）：realm 隧道 + 入口节点离线时，
// deleteForwardServicesOnNodeBatchWithTimeout 须返回 nil error
// （跳过不是失败，删除本身继续），但日志必须留档点名节点、转发
// 与“重连后收敛”。
func TestEFR9P3DeleteForwardBatchRealmOfflineSkipLogs(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)
	// 内核行须先存在：syncRealmNodes 渲染端点后，
	// ensureRealmKernel(nodeID, true) 有既有行才返回行、继而下发
	// KernelApply、离线失败记入跳过集；无行时直接跳过、本测试要
	// 的日志根本不会产生（同 R8 NEW-01 的机理）。
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	if err := a.h.deleteForwardServicesOnNodeBatchWithTimeout(fwd, 1, defaultNodeCommandTimeout); err != nil {
		t.Fatalf("deleteForwardServicesOnNodeBatchWithTimeout(realm, offline) must return nil (skip is not a failure), got %v", err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "realm node skipped offline") || !strings.Contains(logs, "重连后收敛") {
		t.Fatalf("offline realm skip must be logged with node + forward + reconnect-convergence note, logs:\n%s", logs)
	}
	if !strings.Contains(logs, fmt.Sprintf("forward_id=%d", fwd.ID)) || !strings.Contains(logs, "node_id=1") {
		t.Fatalf("offline realm skip log must name the forward and node, logs:\n%s", logs)
	}
}

// TestEFR9P3DeleteForwardBatchRealmOnlineNodeNoSkipLog ——
// EF-R9-NEW-01 调用点 1（反向守卫）：节点在线、KernelApply 正常
// 回执时，清理不得记离线跳过日志。
func TestEFR9P3DeleteForwardBatchRealmOnlineNodeNoSkipLog(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: ""})
	fwd := seedEFRealmForward(t, a, 0, 0)
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	if err := a.h.deleteForwardServicesOnNodeBatchWithTimeout(fwd, 1, defaultNodeCommandTimeout); err != nil {
		t.Fatalf("deleteForwardServicesOnNodeBatchWithTimeout(realm, online): %v", err)
	}
	if logs := buf.String(); strings.Contains(logs, "realm node skipped offline") {
		t.Fatalf("online realm node must not log an offline skip, logs:\n%s", logs)
	}
}

// seedEFR9RealmForwardTwoNodes 为站点 2 搭双节点场景：realm 隧道的
// 唯一入口节点是节点 2（离线存活），节点 1（待删）只挂一条转发端口
// 因而参与该隧道。删节点 1 级联删掉隧道后，收敛须触及存活的离线入
// 口节点 2——若入口就是被删节点自身，级联删行后其节点记录已不存在，
// syncRealmNodes 在 getNodeRecord 即报错返回，本来就无可收敛对象，
// 测不到 R9 所说的“离线入口节点残留”场景。
// createNode2=false 时不建节点 2 行（在线 harness 已由
// newKernelApplyScriptedAgent 建好两节点 live agent）。
func seedEFR9RealmForwardTwoNodes(t *testing.T, a *cleanupAgent, createNode2 bool) *forwardRecord {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if createNode2 {
		if err := a.h.repo.DB().Create(&model.Node{ID: 2, Name: "relay-2", Secret: "ef-r9-node-2-secret", ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
			t.Fatalf("create node 2: %v", err)
		}
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r9-realm-tunnel", 2)
	// 节点 1 再占一条 chain 行（出口跳）：它仅靠 forward_port 参与
	// 隧道时，级联前的 cleanupTunnelForwardsDataPlane 会先摘掉它的
	// 端口行，级联物化参与集时隧道即掉出候选、删不掉——chain 行让
	// 参与关系扛过清理（与生产里多跳隧道同构）。
	tx := a.h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	if err := a.h.repo.CreateChainTunnelTx(tx, tunnelID, "3", 1, sql.NullInt64{}, "", 2, "tls", ""); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create chain hop for node 1: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("commit tx: %v", err)
	}
	if err := a.h.repo.DB().Exec(`UPDATE tunnel SET engine = 'realm' WHERE id = ?`, tunnelID).Error; err != nil {
		t.Fatalf("mark tunnel realm: %v", err)
	}
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r9-realm-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1, 2}, 22000, "", nil, 0, 0, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	forward, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	if tunnel, err := a.h.getTunnelRecord(tunnelID); err != nil || !tunnelIsRealm(tunnel) {
		t.Fatalf("tunnel engine not loaded as realm: %+v %v", tunnel, err)
	}
	return forward
}

// TestEFR9P3DeleteNodeCascadeRealmOfflineSkipLogs ——
// EF-R9-NEW-01 调用点 2（离线）：删节点级联删掉 realm 隧道、存活的
// 入口节点 2 离线时，收敛跳过须记日志点名隧道与跳过的入口节点；删除
// 本身仍成功、隧道进级联删除清单、节点 2 记录保留。
func TestEFR9P3DeleteNodeCascadeRealmOfflineSkipLogs(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR9RealmForwardTwoNodes(t, a, true)
	// 内核行须先存在于入口节点 2：删后零端点时
	// ensureRealmKernel(2, false) 有既有行才返回行、继而下发
	// KernelApply、离线失败记入跳过集。
	if _, err := a.h.ensureRealmKernel(2, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	_, _, outcome, err := a.h.deleteNodeByIDAfterGuardsOutcome(1, &nodeDeleteGuard{})
	if err != nil {
		t.Fatalf("deleteNodeByIDAfterGuardsOutcome: %v", err)
	}
	if outcome == nil || len(outcome.deletedTunnels) == 0 {
		t.Fatalf("cascade must report the deleted realm tunnel, outcome=%+v", outcome)
	}
	logs := buf.String()
	if !strings.Contains(logs, "realm tunnel convergence skipped offline") || !strings.Contains(logs, "重连后收敛") {
		t.Fatalf("offline realm tunnel convergence skip must be logged, logs:\n%s", logs)
	}
	if !strings.Contains(logs, fmt.Sprintf("tunnel_id=%d", fwd.TunnelID)) {
		t.Fatalf("cascade skip log must name the tunnel, logs:\n%s", logs)
	}
	if n, _ := a.h.repo.GetNodeRecord(1); n != nil {
		t.Fatalf("node record survived delete: %+v", n)
	}
	if n, _ := a.h.repo.GetNodeRecord(2); n == nil {
		t.Fatalf("surviving entry node 2 must not be deleted")
	}
}

// TestEFR9P3DeleteNodeCascadeRealmOnlineNodeNoSkipLog ——
// EF-R9-NEW-01 调用点 2（反向守卫）：入口节点在线时，删节点级联
// 收敛不得记离线跳过日志。
func TestEFR9P3DeleteNodeCascadeRealmOnlineNodeNoSkipLog(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: "", 2: ""})
	seedEFR9RealmForwardTwoNodes(t, a, false)
	if _, err := a.h.ensureRealmKernel(2, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	_, _, _, err := a.h.deleteNodeByIDAfterGuardsOutcome(1, &nodeDeleteGuard{})
	if err != nil {
		t.Fatalf("deleteNodeByIDAfterGuardsOutcome: %v", err)
	}
	if logs := buf.String(); strings.Contains(logs, "realm tunnel convergence skipped offline") {
		t.Fatalf("online entry node must not log a convergence skip, logs:\n%s", logs)
	}
}

// TestEFR9P3DeleteTunnelRealmOfflineSkipWarns ——
// EF-R9-NEW-01 调用点 3（离线）：删 realm 隧道、入口节点离线时，
// 跳过集须进 outcome.RuntimeWarnings（删隧道回执通道）并记日志
// 点名；隧道行仍须删除。
func TestEFR9P3DeleteTunnelRealmOfflineSkipWarns(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	outcome, err := a.h.deleteTunnelByIDWithOutcome(fwd.TunnelID)
	if err != nil {
		t.Fatalf("deleteTunnelByIDWithOutcome: %v", err)
	}
	if outcome == nil || len(outcome.RuntimeWarnings) == 0 {
		t.Fatalf("offline realm entry skip must enter outcome.RuntimeWarnings, outcome=%+v", outcome)
	}
	if joined := strings.Join(outcome.RuntimeWarnings, "；"); !strings.Contains(joined, "重连后收敛") {
		t.Fatalf("runtime warning must name the reconnect convergence, warnings=%v", outcome.RuntimeWarnings)
	}
	if logs := buf.String(); !strings.Contains(logs, "realm entry convergence skipped offline") {
		t.Fatalf("offline realm entry skip must also be logged, logs:\n%s", logs)
	}
	if tr, _ := a.h.repo.GetTunnelRecord(fwd.TunnelID); tr != nil {
		t.Fatalf("tunnel row must be deleted, got %+v", tr)
	}
}

// TestEFR9P3DeleteTunnelRealmOnlineNodeNoWarning ——
// EF-R9-NEW-01 调用点 3（反向守卫）：入口节点在线时，删隧道不得
// 产生 RuntimeWarnings，也不得记离线跳过日志。
func TestEFR9P3DeleteTunnelRealmOnlineNodeNoWarning(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: ""})
	fwd := seedEFRealmForward(t, a, 0, 0)
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	outcome, err := a.h.deleteTunnelByIDWithOutcome(fwd.TunnelID)
	if err != nil {
		t.Fatalf("deleteTunnelByIDWithOutcome: %v", err)
	}
	if outcome != nil && len(outcome.RuntimeWarnings) > 0 {
		t.Fatalf("online realm entry must not warn, warnings=%v", outcome.RuntimeWarnings)
	}
	if logs := buf.String(); strings.Contains(logs, "realm entry convergence skipped offline") {
		t.Fatalf("online realm entry must not log a convergence skip, logs:\n%s", logs)
	}
}

// TestEFR9P3TunnelDeleteReceiptCarriesRealmOfflineSkip ——
// EF-R9-NEW-01 调用点 3（回执端到端）：单删隧道 handler 须把
// outcome.RuntimeWarnings 合并进回执 warning，离线入口节点的
// 残留端点不得只进日志、回执仍报干净成功。
func TestEFR9P3TunnelDeleteReceiptCarriesRealmOfflineSkip(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	res := httptest.NewRecorder()
	a.h.tunnelDelete(res, newAuthenticatedJSONRequest(t, map[string]any{"id": fwd.TunnelID}))
	var env struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode tunnel-delete response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("tunnel delete must succeed (code 0), got code=%d msg=%q (body=%s)", env.Code, env.Msg, res.Body.String())
	}
	if !strings.Contains(env.Warning, "重连后收敛") {
		t.Fatalf("tunnel-delete receipt must warn about the offline entry node's residue, got warning=%q (body=%s)", env.Warning, res.Body.String())
	}
}

// TestEFR9P3DeferTunnelRuntimeApplyReasonRepoTimeoutIsHardFailure ——
// EF-R9-NEW-02：deferTunnelRuntimeApplyReason 的超时组通用臂口径是
// “timeout/超时子串命中即判超时、只覆盖传输层超时文本”；函数头注释
// 承诺 “Storage diagnostics can contain 'timeout' too”，靠
// isRepoError 先行拦截。本测试钉住该拦截与该口径：含 timeout 文案的
// 仓储错仍是硬失败 ("", false)，不得被通用臂误判成“节点超时待重试”；
// 非仓储的传输层超时文本仍走通用臂判 timeout。
func TestEFR9P3DeferTunnelRuntimeApplyReasonRepoTimeoutIsHardFailure(t *testing.T) {
	// (1) 仓储错含英文 timeout → 硬失败。
	repoTimeout := markRepoError(errors.New("storage: query timeout after 30s"))
	if reason, ok := deferTunnelRuntimeApplyReason(repoTimeout); ok || reason != "" {
		t.Fatalf("deferTunnelRuntimeApplyReason(repo %q) = (%q, %v), want (\"\", false): storage diagnostics containing 'timeout' must stay a hard failure", repoTimeout.Error(), reason, ok)
	}
	// (2) 仓储错含中文 超时 → 硬失败。
	repoTimeoutCN := markRepoError(errors.New("仓储查询超时：连接池耗尽"))
	if reason, ok := deferTunnelRuntimeApplyReason(repoTimeoutCN); ok || reason != "" {
		t.Fatalf("deferTunnelRuntimeApplyReason(repo %q) = (%q, %v), want (\"\", false): storage diagnostics containing '超时' must stay a hard failure", repoTimeoutCN.Error(), reason, ok)
	}
	// (3) %w 包装的仓储错（含 timeout）→ 仍硬失败（拦截靠
	// errors.As，不怕面板侧前缀遮住标记）。
	wrapped := fmt.Errorf("tunnel apply failed: %w", markRepoError(errors.New("db timeout")))
	if reason, ok := deferTunnelRuntimeApplyReason(wrapped); ok || reason != "" {
		t.Fatalf("deferTunnelRuntimeApplyReason(%%w-wrapped repo %q) = (%q, %v), want (\"\", false)", wrapped.Error(), reason, ok)
	}
	// (4) 反向守卫：非仓储的传输层超时文本仍走通用臂 → timeout。
	plain := errors.New("read tcp: i/o timeout")
	if reason, ok := deferTunnelRuntimeApplyReason(plain); !ok || reason != "timeout" {
		t.Fatalf("deferTunnelRuntimeApplyReason(plain %q) = (%q, %v), want (\"timeout\", true): the substring arm must still classify transport timeouts", plain.Error(), reason, ok)
	}
	// (5) 中文 超时 同理。
	plainCN := errors.New("连接超时")
	if reason, ok := deferTunnelRuntimeApplyReason(plainCN); !ok || reason != "timeout" {
		t.Fatalf("deferTunnelRuntimeApplyReason(plain %q) = (%q, %v), want (\"timeout\", true)", plainCN.Error(), reason, ok)
	}
}
