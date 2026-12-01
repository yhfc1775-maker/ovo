package handler

import (
	"database/sql"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	runtimenft "go-backend/internal/runtime/nftables"
	"go-backend/internal/store/model"
)

// C-1 家族（C-1~C-5）回归：共用门、待清理台账、逐条容错、配额点名。

// seedTunnelWithTypeForNftables 是 seedTunnelForNftables 的 type/多入口版：
// 建指定 type 的隧道并按序挂入口节点（chain_type "1"）。
func seedTunnelWithTypeForNftables(t *testing.T, h *Handler, name string, tunnelType int, entryNodeIDs []int64) int64 {
	t.Helper()
	now := time.Now().UnixMilli()
	tx := h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	tunnelID, err := h.repo.CreateTunnelTx(tx, name, 1, tunnelType, 1, now, 1, nil, 1, "", "", 0)
	if err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create tunnel: %v", err)
	}
	for i, nodeID := range entryNodeIDs {
		if err := h.repo.CreateChainTunnelTx(tx, tunnelID, "1", nodeID, sql.NullInt64{}, "", i+1, "tls", ""); err != nil {
			_ = tx.Rollback().Error
			t.Fatalf("create chain tunnel: %v", err)
		}
	}
	if err := tx.Commit().Error; err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("commit tx: %v", err)
	}
	return tunnelID
}

// seedAgentNodeForNftables 在 fixture 里再建一个 agent 模式节点（多入口用）。
func seedAgentNodeForNftables(t *testing.T, h *Handler, name, serverIP string) int64 {
	t.Helper()
	now := time.Now().UnixMilli()
	id, err := h.repo.CreateNode(name, "secret", serverIP, nil, nil, "1000-65535", nil, nil, nil, nil, nil, 0, 0, 0, now, 1, "", "", 1, nil, "agent")
	if err != nil {
		t.Fatalf("create node: %v", err)
	}
	return id
}

// C-1：validateNftablesForwardRequest 的 type/入口数两支委托给共用门——
// 混合态拒绝文案与创建/更新/导入面同一口径，合法 Type 1 单入口放行。
func TestC1ValidateNftablesForwardRequestUsesSharedGate(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	if err := h.validateNftablesForwardRequest(&tunnelRecord{Type: 2}, "203.0.113.9:8080", []int64{fixture.nodeID}, ""); err == nil || !strings.Contains(err.Error(), "直连") {
		t.Fatalf("Type 2 with nft entry must be rejected as non-direct, got %v", err)
	}
	if err := h.validateNftablesForwardRequest(&tunnelRecord{Type: 1}, "203.0.113.9:8080", []int64{fixture.nodeID, 99}, ""); err == nil || !strings.Contains(err.Error(), "单入口") {
		t.Fatalf("multi-entry must be rejected as non-single, got %v", err)
	}
	if err := h.validateNftablesForwardRequest(&tunnelRecord{Type: 1}, "203.0.113.9:8080", []int64{fixture.nodeID}, ""); err != nil {
		t.Fatalf("Type 1 single nft entry must pass, got %v", err)
	}
}

// C-4：一条坏转发不得毒化整节点计划——健康转发继续渲染，混合态与
// 多入口转发记入 skipped 并点名（混合态 NeedsLedger， 多入口只记名）。
func TestC4PlanBuilderSkipsMixedForward(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	agentNodeID := seedAgentNodeForNftables(t, h, "agent-node", "198.51.100.11")

	healthyTunnel := seedTunnelForNftables(t, h, "c4-healthy", fixture.nodeID)
	healthy := seedForwardForNftables(t, h, healthyTunnel, fixture.nodeID, "203.0.113.9:8080", 20000)
	mixedTunnel := seedTunnelWithTypeForNftables(t, h, "c4-mixed", 2, []int64{fixture.nodeID})
	mixed := seedForwardForNftables(t, h, mixedTunnel, fixture.nodeID, "203.0.113.10:8080", 20001)
	multiTunnel := seedTunnelWithTypeForNftables(t, h, "c4-multi", 1, []int64{fixture.nodeID, agentNodeID})
	multi := seedForwardForNftables(t, h, multiTunnel, fixture.nodeID, "203.0.113.11:8080", 20002)

	plan, _, err := h.buildNftablesNodePlan(fixture.nodeID)
	if err != nil {
		t.Fatalf("plan build must not fail on a mixed forward, got %v", err)
	}
	for _, rule := range plan.Rules {
		if rule.ForwardID == mixed.ID || rule.ForwardID == multi.ID {
			t.Fatalf("skipped forward %d must not be rendered", rule.ForwardID)
		}
	}
	foundHealthy := false
	for _, rule := range plan.Rules {
		if rule.ForwardID == healthy.ID {
			foundHealthy = true
		}
	}
	if !foundHealthy {
		t.Fatalf("healthy forward %d must be rendered, rules=%v skipped=%v", healthy.ID, plan.Rules, plan.Skipped)
	}
	byID := make(map[int64]bool)
	needsLedger := make(map[int64]bool)
	for _, s := range plan.Skipped {
		byID[s.ForwardID] = true
		needsLedger[s.ForwardID] = s.NeedsLedger
	}
	if !byID[mixed.ID] || !needsLedger[mixed.ID] {
		t.Fatalf("mixed forward %d must be skipped with NeedsLedger, skipped=%v", mixed.ID, plan.Skipped)
	}
	if !byID[multi.ID] || needsLedger[multi.ID] {
		t.Fatalf("multi-entry forward %d must be skipped without NeedsLedger, skipped=%v", multi.ID, plan.Skipped)
	}
}

// C-3：删除混合态转发时拒绝必须同时建待清理台账行（重试环收敛），
// 回执点名已入队、不谎称节点不可达；重试成功后行与台账一并清除。
func TestC3ForwardDeleteMixedForwardQueued(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	h.nftablesManager = newSerializedNftManager(&fakeNftablesManager{})
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	mixedTunnel := seedTunnelWithTypeForNftables(t, h, "c3-mixed", 2, []int64{fixture.nodeID})
	forward := seedForwardForNftables(t, h, mixedTunnel, fixture.nodeID, "203.0.113.9:8080", 20000)

	req := newAuthenticatedJSONRequest(t, map[string]any{"id": forward.ID})
	res := httptest.NewRecorder()
	h.forwardDelete(res, req)
	code, msg := decodePendingEnvelopeCode(t, res)
	if code == 0 {
		t.Fatalf("mixed delete must not report success, body=%s", res.Body.String())
	}
	if !strings.Contains(msg, "待清理") {
		t.Fatalf("mixed delete must say queued for cleanup, got %q", msg)
	}
	if strings.Contains(msg, "节点不可达") {
		t.Fatalf("mixed delete must not mislabel the cause as node unreachable, got %q", msg)
	}
	fr, err := h.repo.GetForwardRecord(forward.ID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	if fr == nil {
		t.Fatalf("mixed forward row must stay until the retry loop converges it")
	}
	if fr.Status != model.ForwardStatusPendingDelete {
		t.Fatalf("expected status=%d, got %d", model.ForwardStatusPendingDelete, fr.Status)
	}
	pending, err := h.repo.GetNftPendingDelete(forward.ID)
	if err != nil || pending == nil {
		t.Fatalf("expected pending bookkeeping row, got %+v, err=%v", pending, err)
	}
	if pending.NodeID != fixture.nodeID {
		t.Fatalf("expected node %d, got %d", fixture.nodeID, pending.NodeID)
	}

	// 重试环收敛：规则下线后删行、清台账。
	h.retryNftPendingDeletes(time.Now().Add(2 * time.Minute))
	fr, err = h.repo.GetForwardRecord(forward.ID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	if fr != nil {
		t.Fatalf("forward not deleted after successful retry")
	}
	if pending, _ := h.repo.GetNftPendingDelete(forward.ID); pending != nil {
		t.Fatalf("pending bookkeeping residue after successful retry")
	}
}

// C-3（批量）：批量删除混合态转发同样建行、记 pending 而不是失败。
func TestC3ForwardBatchDeleteMixedForwardQueued(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	h.nftablesManager = newSerializedNftManager(&fakeNftablesManager{})
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	mixedTunnel := seedTunnelWithTypeForNftables(t, h, "c3-batch-mixed", 2, []int64{fixture.nodeID})
	forward := seedForwardForNftables(t, h, mixedTunnel, fixture.nodeID, "203.0.113.9:8080", 20000)

	req := newAuthenticatedJSONRequest(t, map[string]any{"ids": []int64{forward.ID}})
	res := httptest.NewRecorder()
	h.forwardBatchDelete(res, req)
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
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch envelope: %v (body=%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch delete must succeed at envelope level, got code=%d body=%s", env.Code, res.Body.String())
	}
	if env.Data.FailCount != 0 {
		t.Fatalf("mixed forward must not count as failure, got %+v", env.Data)
	}
	if env.Data.PendingCount != 1 || len(env.Data.Pending) != 1 || env.Data.Pending[0].ID != forward.ID {
		t.Fatalf("mixed forward must count as pending, got %+v", env.Data)
	}
	if !strings.Contains(env.Data.Pending[0].Reason, "待清理") {
		t.Fatalf("pending reason must say queued, got %q", env.Data.Pending[0].Reason)
	}
	if pending, err := h.repo.GetNftPendingDelete(forward.ID); err != nil || pending == nil {
		t.Fatalf("expected pending bookkeeping row, got %+v, err=%v", pending, err)
	}
}

// C-5：配额暂停不得静默跳过混合态转发——跳过的行进 mixedSkipped 由
// 调用方汇总点名，不进 paused；同节点一次成功 sync 会把规则已撤下的
// 混合行记入待清理台账（C-4），行不保持 active-but-ruleless。
func TestC5PauseForwardRecordsSkipsMixedNamed(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	h.nftablesManager = newSerializedNftManager(&fakeNftablesManager{})
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	healthyTunnel := seedTunnelForNftables(t, h, "c5-healthy", fixture.nodeID)
	healthy := seedForwardForNftables(t, h, healthyTunnel, fixture.nodeID, "203.0.113.9:8080", 20000)
	mixedTunnel := seedTunnelWithTypeForNftables(t, h, "c5-mixed", 2, []int64{fixture.nodeID})
	mixed := seedForwardForNftables(t, h, mixedTunnel, fixture.nodeID, "203.0.113.10:8080", 20001)

	paused, mixedSkipped := h.pauseForwardRecords([]forwardRecord{*mixed, *healthy}, time.Now().UnixMilli())
	if len(paused) != 1 || paused[0] != healthy.ID {
		t.Fatalf("paused = %v, want [%d]", paused, healthy.ID)
	}
	if len(mixedSkipped) != 1 || mixedSkipped[0] != mixed.ID {
		t.Fatalf("mixedSkipped = %v, want [%d]", mixedSkipped, mixed.ID)
	}
	hf, err := h.repo.GetForwardRecord(healthy.ID)
	if err != nil || hf == nil || hf.Status != model.ForwardStatusPaused {
		t.Fatalf("healthy forward must be paused, got %+v err=%v", hf, err)
	}
	mf, err := h.repo.GetForwardRecord(mixed.ID)
	if err != nil {
		t.Fatalf("get mixed forward: %v", err)
	}
	if mf == nil {
		t.Fatalf("mixed forward row must stay until the retry loop converges it")
	}
	if mf.Status != model.ForwardStatusPendingDelete {
		t.Fatalf("mixed forward must be queued pending-delete after its rules were dropped by the sync, got status=%d", mf.Status)
	}
	if pending, err := h.repo.GetNftPendingDelete(mixed.ID); err != nil || pending == nil {
		t.Fatalf("expected pending bookkeeping row for the mixed forward, got %+v, err=%v", pending, err)
	}
}

// C-1：tunnelCreate 经 API 建混合态隧道必须拒绝（与 tunnelUpdate 同门）。
func TestC1TunnelCreateRejectsMixedNft(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	h.nftablesManager = newSerializedNftManager(&fakeNftablesManager{})
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	agentNodeID := seedAgentNodeForNftables(t, h, "c1-agent-node", "198.51.100.12")

	// Type 2 + nft 入口。
	req := newAuthenticatedJSONRequest(t, map[string]any{
		"name": "c1-mixed-t2", "type": 2, "trafficRatio": 1,
		"inNodeId":  []map[string]any{{"nodeId": fixture.nodeID, "protocol": "tls"}},
		"outNodeId": []map[string]any{{"nodeId": agentNodeID, "protocol": "tls"}},
	})
	res := httptest.NewRecorder()
	h.tunnelCreate(res, req)
	code, msg := decodePendingEnvelopeCode(t, res)
	if code == 0 {
		t.Fatalf("Type 2 tunnel with nft entry must be rejected, body=%s", res.Body.String())
	}
	if !strings.Contains(msg, "直连") {
		t.Fatalf("rejection must name the direct-tunnel rule, got %q", msg)
	}

	// Type 1 + 双 nft/多入口。
	req = newAuthenticatedJSONRequest(t, map[string]any{
		"name": "c1-mixed-multi", "type": 1, "trafficRatio": 1,
		"inNodeId": []map[string]any{
			{"nodeId": fixture.nodeID, "protocol": "tls"},
			{"nodeId": agentNodeID, "protocol": "tls"},
		},
	})
	res = httptest.NewRecorder()
	h.tunnelCreate(res, req)
	code, msg = decodePendingEnvelopeCode(t, res)
	if code == 0 {
		t.Fatalf("multi-entry tunnel with nft entry must be rejected, body=%s", res.Body.String())
	}
	if !strings.Contains(msg, "单入口") {
		t.Fatalf("rejection must name the single-entry rule, got %q", msg)
	}

	// 对照：Type 1 单 nft 入口必须放行到后续阶段（不被本门拦截）。
	req = newAuthenticatedJSONRequest(t, map[string]any{
		"name": "c1-ok", "type": 1, "trafficRatio": 1,
		"inNodeId": []map[string]any{{"nodeId": fixture.nodeID, "protocol": "tls"}},
	})
	res = httptest.NewRecorder()
	h.tunnelCreate(res, req)
	code, msg = decodePendingEnvelopeCode(t, res)
	if code != 0 {
		// 允许后续阶段（SSH 能力 / 端口 / 运行时）失败，但不得是本门文案。
		if strings.Contains(msg, "直连") || strings.Contains(msg, "单入口") {
			t.Fatalf("Type 1 single nft entry must not be rejected by the entry gate, got %q", msg)
		}
	}
}

// P2-1：逐端口 BindIP 逃过逐条容错的残留——构建器内按端口逐条校验
// 真实 BindIP：主机名 InIP 与 BindIP/目标族混用转发记入 Skipped
// （NeedsLedger），其余健康转发继续渲染，且 ValidatePlan 不再整
// 单拒收（修复前探针：三条转发全部被渲染，随后 ValidatePlan 整
// 单拒绝点名转发 2，整节点同步毒化）。
func TestP21PlanBuilderSkipsBadBindIP(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	tunnel := seedTunnelForNftables(t, h, "p21-healthy", fixture.nodeID)
	healthy := seedForwardForNftables(t, h, tunnel, fixture.nodeID, "203.0.113.9:8080", 20010)
	now := time.Now().UnixMilli()
	hostID, err := h.repo.CreateForwardTx(1, "admin", "p21-host-bindip", tunnel, "203.0.113.9:8080", "fifo", now, 1, []int64{fixture.nodeID}, 20011, "example.com", nil, 0, 0, nil, 0, 0, 0)
	if err != nil {
		t.Fatalf("create hostname-bindip forward: %v", err)
	}
	v6ID, err := h.repo.CreateForwardTx(1, "admin", "p21-v6-bindip", tunnel, "203.0.113.9:8080", "fifo", now, 1, []int64{fixture.nodeID}, 20012, "2001:db8::1", nil, 0, 0, nil, 0, 0, 0)
	if err != nil {
		t.Fatalf("create v6-bindip forward: %v", err)
	}
	// 同条转发一好一坏两个端口：坏端口不得只跳端口、留好端口半截
	// 渲染——整条转发跳过（其待清理收敛以转发为单位）。
	partialID, err := h.repo.CreateForwardTx(1, "admin", "p21-partial-bindip", tunnel, "203.0.113.9:8080", "fifo", now, 1, []int64{fixture.nodeID}, 20013, "", nil, 0, 0, nil, 0, 0, 0)
	if err != nil {
		t.Fatalf("create partial-bindip forward: %v", err)
	}
	if err := h.repo.DB().Create(&model.ForwardPort{ForwardID: partialID, NodeID: fixture.nodeID, Port: 20014, InIP: sql.NullString{String: "example.com", Valid: true}}).Error; err != nil {
		t.Fatalf("add bad second port: %v", err)
	}

	plan, _, err := h.buildNftablesNodePlan(fixture.nodeID)
	if err != nil {
		t.Fatalf("plan build must not fail on bad BindIP forwards, got %v", err)
	}
	rendered := make(map[int64]bool)
	for _, r := range plan.Rules {
		rendered[r.ForwardID] = true
	}
	if !rendered[healthy.ID] {
		t.Fatalf("healthy forward must be rendered, rules=%v skipped=%v", plan.Rules, plan.Skipped)
	}
	for _, badID := range []int64{hostID, v6ID, partialID} {
		if rendered[badID] {
			t.Fatalf("bad-BindIP forward %d must not be rendered", badID)
		}
	}
	skipped := make(map[int64]bool)
	needsLedger := make(map[int64]bool)
	for _, s := range plan.Skipped {
		skipped[s.ForwardID] = true
		needsLedger[s.ForwardID] = s.NeedsLedger
	}
	for _, badID := range []int64{hostID, v6ID, partialID} {
		if !skipped[badID] || !needsLedger[badID] {
			t.Fatalf("bad-BindIP forward %d must be skipped with NeedsLedger, skipped=%v", badID, plan.Skipped)
		}
	}
	// 坏转发已逐条隔离：ValidatePlan 只作兜底，不得再整单拒收。
	if err := runtimenft.ValidatePlan(plan); err != nil {
		t.Fatalf("ValidatePlan must pass once bad BindIP forwards are skipped, got %v", err)
	}
}

// P2-1（sync 级）：坏 BindIP 转发不得使整节点 sync 失败——健康
// 转发规则照常下发，坏转发经 reportSkippedNftForwards 入待清理
// 台账收敛。
func TestP21SyncSkipsBadBindIPAndQueuesLedger(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	manager := &fakeNftablesManager{}
	h.nftablesManager = newSerializedNftManager(manager)
	seedNftablesSSHConfig(t, h, fixture.nodeID)
	tunnel := seedTunnelForNftables(t, h, "p21-sync", fixture.nodeID)
	healthy := seedForwardForNftables(t, h, tunnel, fixture.nodeID, "203.0.113.9:8080", 20010)
	now := time.Now().UnixMilli()
	hostID, err := h.repo.CreateForwardTx(1, "admin", "p21-sync-host", tunnel, "203.0.113.9:8080", "fifo", now, 1, []int64{fixture.nodeID}, 20011, "example.com", nil, 0, 0, nil, 0, 0, 0)
	if err != nil {
		t.Fatalf("create hostname-bindip forward: %v", err)
	}
	v6ID, err := h.repo.CreateForwardTx(1, "admin", "p21-sync-v6", tunnel, "203.0.113.9:8080", "fifo", now, 1, []int64{fixture.nodeID}, 20012, "2001:db8::1", nil, 0, 0, nil, 0, 0, 0)
	if err != nil {
		t.Fatalf("create v6-bindip forward: %v", err)
	}

	if err := h.syncNftablesNode(fixture.nodeID); err != nil {
		t.Fatalf("sync must succeed despite bad BindIP forwards, got %v", err)
	}
	rendered := make(map[int64]bool)
	for _, r := range manager.lastPlan.Rules {
		rendered[r.ForwardID] = true
	}
	if !rendered[healthy.ID] {
		t.Fatalf("healthy forward must be applied, plan=%v", manager.lastPlan.Rules)
	}
	for _, badID := range []int64{hostID, v6ID} {
		if rendered[badID] {
			t.Fatalf("bad-BindIP forward %d must not be applied", badID)
		}
		if pending, err := h.repo.GetNftPendingDelete(badID); err != nil || pending == nil {
			t.Fatalf("bad-BindIP forward %d must be queued for pending-delete, got %+v err=%v", badID, pending, err)
		}
	}
}
