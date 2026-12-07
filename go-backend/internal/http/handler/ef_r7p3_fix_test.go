package handler

import (
	"bytes"
	"errors"
	"log"
	"strings"
	"testing"

	"go-backend/internal/ws"
)

// EF 2.1.42 第七轮复审修复（EF-R7-NEW-01/02/03）：
//   - NEW-01：NEW-04 的行号引用在本轮提交后已漂移（realm.go:584/
//     :634 → :610/:660，NEW-03 helper 插入的 26 行顶走）——6 处
//     测试注释行号同步更新（见 ef_r5p3_fix_test.go 与
//     ef_r6p3_fix_test.go），只改注释、不改代码行为。
//   - NEW-02：NEW-01 合并的 engineWarnings 有一条非定型变体——
//     control_plane.go 连接限制器下发失败警告含 "%v" 原文，切换
//     硬失败回执可能夹带一段 agent 技术错误原文。已定型为固定文案
//     （原始错误只记日志、不进回执）。
//   - NEW-03：realm 非切换分支仓储错子路径丢警告——
//     respondInternalIfRepoError / respondInternalError 回通用 500
//     时已攒的 realmWarnings / realmLimitWarnings 未并入（按设计
//     不得拼进回执），现记日志留档。

// TestEFR7P3EngineSwitchHardFailLimiterWarningIsShaped ——
// EF-R7-NEW-02（切换硬失败路径）。realm→gost 切换中 gost 侧连接
// 限制器下发失败（带 agent 原文的错误）与服务同步硬失败并存时，
// 回执须含定型文案“连接限制器下发失败”，不得夹带原始错误原文
// “agent rejected limiter config”。
func TestEFR7P3EngineSwitchHardFailLimiterWarningIsShaped(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 7, 0)
	// 连接限制器腿报真实失败（警告、不跳过），gost 服务腿报真实硬失败。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if commandType == "AddCLimiters" {
			return ws.CommandResult{}, errors.New("agent rejected limiter config")
		}
		if commandType == "UpdateService" || commandType == "AddService" {
			return ws.CommandResult{}, errors.New("agent rejected service config")
		}
		return ws.CommandResult{}, nil
	}

	code, msg, _, body := tunnelUpdateRawReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "gost",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	// 本轮排期的 30 秒重试定时器在单测内无须再跑，清掉。
	a.h.clearNodeLocalRuntimeRetry(1)
	if code == 0 {
		t.Fatalf("engine-switch with a hard gost failure must fail, got code 0 (body=%s)", body)
	}
	if !strings.Contains(msg, "引擎已切换，但数据面同步失败") {
		t.Fatalf("engine-switch hard-failure receipt must say the data-plane sync failed, got msg=%q (body=%s)", msg, body)
	}
	if !strings.Contains(msg, "连接限制器下发失败") {
		t.Fatalf("engine-switch hard-failure receipt must still carry the shaped limiter warning, got msg=%q (body=%s)", msg, body)
	}
	if strings.Contains(msg, "agent rejected limiter config") {
		t.Fatalf("engine-switch receipt must not leak the raw limiter error, got msg=%q (body=%s)", msg, body)
	}
	if strings.Contains(msg, "agent rejected service config") {
		t.Fatalf("engine-switch receipt must not leak the raw service error, got msg=%q (body=%s)", msg, body)
	}
}

// TestEFR7P3RealmRepoErrorLogsAccumulatedWarnings ——
// EF-R7-NEW-03（realm 非切换分支仓储错子路径）。节点 1 的
// KernelApply 回执超时（确认待定警告已攒下），节点 2 再遇仓储错
// 时，回执按设计泛化为通用 Internal error（code -2，不得夹带
// 仓储原文与警告文本），但已攒的警告须记日志留档。
//
// 仓储错构造：单测库 node_kernel 表上挂 BEFORE INSERT 触发器，
// 只挡 node_id=2 的插入——节点 2 的 ensureRealmKernel 建行失败
// 即 markRepoError 的仓储错；节点 1 的建行与下发不受影响。
func TestEFR7P3RealmRepoErrorLogsAccumulatedWarnings(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: "drop", 2: "ack"})
	fwd := seedEFRealmForward(t, a, 0, 0)
	shortenKernelApplyTimeouts(t)
	if err := a.h.repo.DB().Exec(`CREATE TRIGGER ef_r7p3_block_node2_kernel BEFORE INSERT ON node_kernel FOR EACH ROW WHEN NEW.node_id = 2 BEGIN SELECT RAISE(ABORT, 'ef-r7p3 simulated storage failure'); END;`).Error; err != nil {
		t.Fatalf("create node_kernel trigger: %v", err)
	}
	t.Cleanup(func() {
		_ = a.h.repo.DB().Exec(`DROP TRIGGER IF EXISTS ef_r7p3_block_node2_kernel`).Error
	})
	var logBuf bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(saved) })

	// 入口集 {1} -> {1,2}：syncRealmNodes 先攒节点 1 的确认待定
	// 警告、再在节点 2 遇仓储错返回。
	code, msg, _, body := tunnelUpdateRawReceipt(t, a.h, map[string]interface{}{
		"id":     fwd.TunnelID,
		"engine": "realm",
		"inNodeId": []map[string]interface{}{
			{"nodeId": 1, "protocol": "tls"},
			{"nodeId": 2, "protocol": "tls"},
		},
	})
	if code != -2 {
		t.Fatalf("realm sync with a repo error must return generic code -2, got code=%d msg=%q (body=%s)", code, msg, body)
	}
	if msg != "Internal error" {
		t.Fatalf("realm repo-error receipt must be the generic Internal error, got msg=%q (body=%s)", msg, body)
	}
	if strings.Contains(msg, "正在确认") {
		t.Fatalf("realm repo-error receipt must not carry the accumulated warnings, got msg=%q (body=%s)", msg, body)
	}
	if strings.Contains(msg, "ef-r7p3 simulated storage failure") {
		t.Fatalf("realm repo-error receipt must not leak the storage error text, got msg=%q (body=%s)", msg, body)
	}
	if logged := logBuf.String(); !strings.Contains(logged, "正在确认") || !strings.Contains(logged, "dropped warnings") {
		t.Fatalf("realm repo-error path must log the accumulated warnings, got log=%q", logged)
	}
}
