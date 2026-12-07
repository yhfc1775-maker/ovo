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
	"go-backend/internal/ws"
)

// X lane — ovo 2.1.42 第五轮复审修复（X-R5-NEW-01 ~ X-R5-NEW-06）：
//   - X-R5-NEW-01：forwardBatchRedeploy err 分支丢弃同回跳过集——先并集、后判 err。
//   - X-R5-NEW-02：inboundRelayCreate connlog 标记重推 err 分支丢弃同回跳过集——同上。
//   - X-R5-NEW-03：agent-拒绝离线臂（mutations.go deferTunnelRuntimeApplyReason）
//     无直接单元测试——四断言钉住该臂（字面硬编码，哨兵改写即报警）。
//   - X-R5-NEW-04：在途断线改走类型化哨兵 ws.ErrNodeDisconnected（CommandResult
//     带类型化断开信号，SendCommandContext 写出哨兵），latencyCommandError
//     的 "节点连接已断开" 文本臂改走 errors.Is。
//   - X-R5-NEW-05：超时改走类型化哨兵 ws.ErrNodeResponseTimeout（ws 侧定义并在
//     超时处写出），deferTunnelRuntimeApplyReason / isKernelApplyTimeoutError /
//     isNodeSwapSetTimeoutError 三处改走 errors.Is。
//   - X-R5-NEW-06：classifyTunnelTLSIssueCause 离线臂改走 errors.Is(err,
//     ws.ErrNodeOffline)，不再扫 "不在线" 子串；证书错误文案含 "不在线"
//     不得再误标为节点离线。
// 测试先写红（复现问题），再改代码变绿；行为断言自始不变。

// xR5P3AddTunnelEntryNode appends one entry node to a tunnel seeded by
// seedTunnelForNftables (chain_type "1", ordered by inx).
func xR5P3AddTunnelEntryNode(t *testing.T, h *Handler, tunnelID, nodeID int64, inx int) {
	t.Helper()
	tx := h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	if err := h.repo.CreateChainTunnelTx(tx, tunnelID, "1", nodeID, sql.NullInt64{}, "", inx, "tls", ""); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create chain tunnel: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("commit tx: %v", err)
	}
}

// TestXR5P3ForwardBatchRedeployErrWithSkipIsPending —— X-R5-NEW-01
// （mutations.go forwardBatchRedeploy）。两入口转发：节点 1（离线）在总速腿
// 跳过、后一端口取节点行失败（节点 2 的行已删）时，sync 回 err + skipped=[1]
// 共存；回执须 fail 1、pending 1（跳过不得随 err 分支丢弃），且节点 1 排期
// 30 秒重试。修前红：fail 1、pending 0、无排期。
func TestXR5P3ForwardBatchRedeployErrWithSkipIsPending(t *testing.T) {
	a := newTwoNodeSameNameAgent(t)
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := a.h.repo.DB().Exec(`
		INSERT INTO speed_limit(id, name, speed, created_time, status)
		VALUES(5, 'x-r5p3-total', 100, 1, 1)
	`).Error; err != nil {
		t.Fatalf("insert speed_limit: %v", err)
	}
	tunnelID := seedTunnelForNftables(t, a.h, "x-r5p3-getnode-tunnel", 1)
	// 注意：故意不给节点 2 建 chain 行——隧道入口只剩节点 1，
	// tunnelUsesNftables 才不会在端口循环之前就因节点 2 的行缺失
	// 而失败；转发端口仍覆盖节点 1、2（与
	// TestEFR4P3GetNodeRecordFailureKeepsSkipped 同形）。
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "x-r5p3-getnode-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1, 2}, 22000, "", 5, 0, 0, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	fwd, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	xR4P3SeedAdminAndTunnel(t, a, tunnelID)
	// 后一端口的节点行消失（删库竞态/仓储错）。
	if err := a.h.repo.DB().Exec(`DELETE FROM node WHERE id = 2`).Error; err != nil {
		t.Fatalf("delete node 2: %v", err)
	}

	// 节点 1（离线）报离线哨兵、节点 2（在线）的命令均成功。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if nodeID == 1 {
			return ws.CommandResult{}, ws.ErrNodeOffline
		}
		return ws.CommandResult{}, nil
	}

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
			Failures []struct {
				ID     int64  `json:"id"`
				Reason string `json:"reason"`
			} `json:"failures"`
			Warnings []string `json:"warnings"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch redeploy response: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch redeploy receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if env.Data.SuccessCount != 0 || env.Data.FailCount != 1 || env.Data.PendingCount != 1 {
		t.Fatalf("success/fail/pending = %d/%d/%d, want 0/1/1 (body=%s)", env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
	if len(env.Data.Pending) != 1 || !strings.Contains(env.Data.Pending[0].Reason, "已排期自动重试") {
		t.Fatalf("pending entries = %+v, want 1 with a queued-retry reason (body=%s)", env.Data.Pending, res.Body.String())
	}
	if !xR4P3WarningsHave(env.Data.Warnings, "不在线", "已跳过下发") {
		t.Fatalf("batch receipt warnings must name the offline skip, got %v (body=%s)", env.Data.Warnings, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("batch redeploy err+skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR5P3InboundRelayCreateRepushErrWithSkipIsPending —— X-R5-NEW-02
// （kernel_relay.go inboundRelayCreate）。多入口中转转发：首次同步全在线
// 成功（无跳过），connlog 标记重推时节点 1 变离线跳过、后一腿取节点行失败
// （节点 2 的行在重推途中被删，EF-R4-NEW-09 同形）；回执须 code 0 且带
// pending 行（跳过进 pending + 30 秒重试），同时保留重推失败警告。
// 修前红：回执只有重推失败警告、无 pending 行、无排期。
func TestXR5P3InboundRelayCreateRepushErrWithSkipIsPending(t *testing.T) {
	a := newTwoNodeSameNameAgent(t)
	tunnelID := seedTunnelForNftables(t, a.h, "x-r5p3-relay-repush-tunnel", 1)
	xR5P3AddTunnelEntryNode(t, a.h, tunnelID, 2, 2)
	xR4P3SeedAdminAndTunnel(t, a, tunnelID)
	// 中转入口端口须落在两节点的端口池内（validateLocalNodePort）。
	if err := a.h.repo.DB().Exec(`UPDATE node SET port = '1000-65535' WHERE id = 2`).Error; err != nil {
		t.Fatalf("widen node 2 port range: %v", err)
	}
	now := time.Now().UnixMilli()
	row := &model.NodeInbound{
		NodeID: 1, Name: "x-r5p3-relay-repush-in", Protocol: "vless",
		Listen: "0.0.0.0", Port: 8443, CreatedTime: now, UpdatedTime: now,
	}
	if err := a.h.repo.DB().Create(row).Error; err != nil {
		t.Fatalf("seed inbound: %v", err)
	}

	// 假发送方按 UpdateService 调用计数翻转：首轮（createRelayForward 内
	// 首次同步）两节点均成功；重推轮节点 1 变离线——在返回离线哨兵前先删
	// 节点 2 的行，使重推的后一腿在 getNodeRecord 处硬失败（与
	// TestEFR4P3GetNodeRecordFailureKeepsSkipped 的"跳过 + getNodeRecord
	// 硬失败"共存形态同构，只是删行发生在重推途中）。AddService 回退亦
	// 走同一翻转（离线），不得把回退成功读作该腿成功。
	updateCalls := map[int64]int{}
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if commandType == "UpdateService" {
			updateCalls[nodeID]++
		}
		if nodeID == 1 && updateCalls[nodeID] >= 2 {
			if err := a.h.repo.DB().Exec(`DELETE FROM node WHERE id = 2`).Error; err != nil {
				t.Fatalf("delete node 2 mid-repush: %v", err)
			}
			return ws.CommandResult{}, ws.ErrNodeOffline
		}
		return ws.CommandResult{}, nil
	}

	res := httptest.NewRecorder()
	a.h.inboundRelayCreate(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"inboundId": row.ID, "tunnelId": tunnelID, "inPort": 30006, "name": "x-r5p3-relay-repush",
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
	// 重推 err 分支的失败警告必须在（证明走到了 err 分支）。
	if !strings.Contains(env.Warning, "中转入口标记重推失败") {
		t.Fatalf("relay create receipt warning must name the repush failure, got warning=%q (body=%s)", env.Warning, res.Body.String())
	}
	// err 同回的跳过集不得丢：pending 行 + 排期。
	if !strings.Contains(env.Warning, "已排期自动重试") || !strings.Contains(env.Warning, "不在线") {
		t.Fatalf("relay create receipt warning must carry the pending line for the repush skip, got warning=%q (body=%s)", env.Warning, res.Body.String())
	}
	if !xR4P3RetryQueued(t, a, 1) {
		t.Fatal("relay create repush err+skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestXR5P3AgentRejectedOfflineArmDirect —— X-R5-NEW-03
// （mutations.go deferTunnelRuntimeApplyReason 的 agent-拒绝离线臂）。
// 四断言直接钉住该臂；离线字面硬编码现行 "节点不在线"，不读当前哨兵值——
// 哨兵字面一改写，本测试即报警（旧 agent 仍回旧文本即失配，须有意识地
// 处理，而非静默退化成硬失败）。
func TestXR5P3AgentRejectedOfflineArmDirect(t *testing.T) {
	// (1) *ws.CommandRejectedError + 现行字面 → offline。
	rejected := &ws.CommandRejectedError{Message: "节点不在线"}
	if reason, ok := deferTunnelRuntimeApplyReason(rejected); !ok || reason != "offline" {
		t.Fatalf("deferTunnelRuntimeApplyReason(CommandRejected %q) = (%q, %v), want (\"offline\", true)", rejected.Message, reason, ok)
	}
	// (2) plain errors.New 同文 → 不命中（全靠类型门）。
	plain := errors.New("节点不在线")
	if reason, ok := deferTunnelRuntimeApplyReason(plain); ok {
		t.Fatalf("deferTunnelRuntimeApplyReason(plain %q) = (%q, %v), want (\"\", false): the type gate must reject plain errors", plain.Error(), reason, ok)
	}
	// (3) CommandRejected 异文 → 不命中。
	other := &ws.CommandRejectedError{Message: "节点不在线，请稍后重试"}
	if reason, ok := deferTunnelRuntimeApplyReason(other); ok {
		t.Fatalf("deferTunnelRuntimeApplyReason(CommandRejected %q) = (%q, %v), want (\"\", false)", other.Message, reason, ok)
	}
	// (4) %w 包装的 CommandRejected（带面板前缀）→ offline：比对须看
	// agent 拒绝原文，而非带前缀的整串。
	wrapped := fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "节点不在线"})
	if reason, ok := deferTunnelRuntimeApplyReason(wrapped); !ok || reason != "offline" {
		t.Fatalf("deferTunnelRuntimeApplyReason(%%w-wrapped CommandRejected) = (%q, %v), want (\"offline\", true)", reason, ok)
	}
}

// TestXR5P3DisconnectSentinelRewriteKeepsLatencyOffline —— X-R5-NEW-04。
// 断开哨兵字面改写后，在途断线仍须归 "节点离线"；旧字面纯文本不得再判离线。
func TestXR5P3DisconnectSentinelRewriteKeepsLatencyOffline(t *testing.T) {
	orig := ws.ErrNodeDisconnected
	ws.ErrNodeDisconnected = errors.New("node connection lost (rewritten sentinel)")
	defer func() { ws.ErrNodeDisconnected = orig }()

	rewritten := ws.ErrNodeDisconnected
	if got := latencyCommandError(rewritten); got != "节点离线" {
		t.Fatalf("latencyCommandError(rewritten disconnect sentinel) = %q, want \"节点离线\"", got)
	}
	if got := latencyCommandError(fmt.Errorf("下发失败: %w", rewritten)); got != "节点离线" {
		t.Fatalf("latencyCommandError(%%w-wrapped rewritten disconnect sentinel) = %q, want \"节点离线\"", got)
	}
	if got := latencyCommandError(errors.New("节点连接已断开")); got == "节点离线" {
		t.Fatalf("latencyCommandError(old literal text) = %q, must no longer map to \"节点离线\" once the sentinel is rewritten", got)
	}
}

// TestXR5P3TimeoutSentinelRewriteKeepsPending —— X-R5-NEW-05。
// 超时哨兵字面改写后（新字面不含 "超时"/"timeout"），四处超时分类仍须
// 判超时；旧字面纯文本在哨兵口径的三处（kernel/swap/latency）不得再判超时。
// D-R6-NEW-02：latency 是第 4 处——latencyCommandError 的旧文本臂曾
// 是唯一仍扫 "等待节点响应超时" 字面的代码臂，补哨兵臂 + 旧字面负向。
func TestXR5P3TimeoutSentinelRewriteKeepsPending(t *testing.T) {
	orig := ws.ErrNodeResponseTimeout
	ws.ErrNodeResponseTimeout = errors.New("no reply within budget (rewritten sentinel)")
	defer func() { ws.ErrNodeResponseTimeout = orig }()

	rewritten := ws.ErrNodeResponseTimeout
	if reason, ok := deferTunnelRuntimeApplyReason(rewritten); !ok || reason != "timeout" {
		t.Fatalf("deferTunnelRuntimeApplyReason(rewritten timeout sentinel) = (%q, %v), want (\"timeout\", true)", reason, ok)
	}
	if reason, ok := deferTunnelRuntimeApplyReason(fmt.Errorf("下发失败: %w", rewritten)); !ok || reason != "timeout" {
		t.Fatalf("deferTunnelRuntimeApplyReason(%%w-wrapped rewritten timeout sentinel) = (%q, %v), want (\"timeout\", true)", reason, ok)
	}
	if !isKernelApplyTimeoutError(rewritten) {
		t.Fatal("isKernelApplyTimeoutError(rewritten timeout sentinel) = false, want true")
	}
	if !isNodeSwapSetTimeoutError(rewritten) {
		t.Fatal("isNodeSwapSetTimeoutError(rewritten timeout sentinel) = false, want true")
	}
	if isKernelApplyTimeoutError(errors.New("等待节点响应超时")) {
		t.Fatal("isKernelApplyTimeoutError(old literal text) must be false once the timeout sentinel is rewritten")
	}
	if isNodeSwapSetTimeoutError(errors.New("等待节点响应超时")) {
		t.Fatal("isNodeSwapSetTimeoutError(old literal text) must be false once the timeout sentinel is rewritten")
	}
	// D-R6-NEW-02：第 4 处 latency：改写后的哨兵（含 %w 包装）仍须
	// 归 "节点响应超时"；旧字面纯文本不再判超时；传输层英文 timeout
	// 仍覆盖。
	if got := latencyCommandError(rewritten); got != "节点响应超时" {
		t.Fatalf("latencyCommandError(rewritten timeout sentinel) = %q, want \"节点响应超时\"", got)
	}
	if got := latencyCommandError(fmt.Errorf("下发失败: %w", rewritten)); got != "节点响应超时" {
		t.Fatalf("latencyCommandError(%%w-wrapped rewritten timeout sentinel) = %q, want \"节点响应超时\"", got)
	}
	if got := latencyCommandError(errors.New("等待节点响应超时")); got == "节点响应超时" {
		t.Fatalf("latencyCommandError(old literal text) = %q, must no longer map to \"节点响应超时\" once the sentinel is rewritten", got)
	}
	if got := latencyCommandError(errors.New("read tcp 10.0.0.1:443: i/o timeout")); got != "节点响应超时" {
		t.Fatalf("latencyCommandError(transport i/o timeout) = %q, want \"节点响应超时\"", got)
	}
}

// TestXR5P3ClassifyTunnelTLSIssueCauseTyped —— X-R5-NEW-06
// （tunnel_tls.go classifyTunnelTLSIssueCause）。离线只认哨兵，不扫
// "不在线" 子串；证书错误文案含 "不在线" 仍归证书失败（""，回执走通用
// "证书下发失败"），不得误标为节点离线。
func TestXR5P3ClassifyTunnelTLSIssueCauseTyped(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "offline sentinel", err: ws.ErrNodeOffline, want: "节点离线"},
		{name: "wrapped offline sentinel", err: fmt.Errorf("下发节点 7 的隧道证书失败: %w", ws.ErrNodeOffline), want: "节点离线"},
		{name: "plain offline literal", err: errors.New("节点不在线"), want: ""},
		{name: "cert error mentioning offline", err: errors.New("节点 7 拒绝隧道证书下发：证书验证失败，节点不在线时无法续签"), want: ""},
		{name: "cert issue error mentioning offline", err: fmt.Errorf("签发节点 7 的隧道证书失败：证书已过期（节点不在线期间未续签）: %w", errors.New("x509: certificate has expired")), want: ""},
		// X-R7-NEW-01：老 agent 的「未知命令」只认 agent 明确拒绝
		// （CommandRejectedError，含 distribute 的 %w 包装）；同文
		// 纯文本错误不再判版本过旧（R5 的旧断言按此口径改写）。
		{name: "old agent unknown command", err: &ws.CommandRejectedError{Message: "未知命令类型: TunnelTLSIssue"}, want: "agent 版本过旧"},
		{name: "wrapped old agent unknown command", err: fmt.Errorf("下发节点 7 的隧道证书失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: TunnelTLSIssue"}), want: "agent 版本过旧"},
		{name: "plain unknown command text is not a rejection", err: errors.New("节点 7 拒绝隧道证书下发：未知命令类型: TunnelTLSIssue"), want: ""},
		{name: "unclassified cert failure", err: errors.New("节点 7 拒绝隧道证书下发：证书指纹不匹配"), want: ""},
		{name: "nil", err: nil, want: ""},
	}
	for _, tc := range cases {
		if got := classifyTunnelTLSIssueCause(tc.err); got != tc.want {
			t.Fatalf("classifyTunnelTLSIssueCause(%v) = %q, want %q (%s)", tc.err, got, tc.want, tc.name)
		}
	}
}
