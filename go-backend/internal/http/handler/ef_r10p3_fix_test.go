package handler

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
)

// EF 2.1.42 第十轮复审跟进（EF-R10-NEW-01，P2）。
//
// 删节点级联收尾时，realmTunnelEntries 里含被删节点自身会使
// syncRealmNodes 报错中断，排在其后的存活入口节点收敛不到：
//   - realmTunnelEntries 在 deleteNodeByIDAfterGuardsOutcome 内级联删库
//     前物化（ListNodeParticipatingTunnels + tunnelEntryNodeIDs）；
//     tunnelEntryNodeIDs 取隧道全部 chain_type="1" 入口节点，被删节点
//     若为入口节点，自身就在表中，按 inx ASC, id ASC 排序。
//   - 节点记录在 DeleteNodeCascadeWithOutcome 已删除，早于收尾循环。
//   - 收尾调 syncRealmNodes(entryIDs, nil)，其按 uniqueInt64s 保序遍历，
//     首个节点即调 realmNodeEndpoints → getNodeRecord，记录已删则报
//     “节点不存在”，syncRealmNodes 立即 realmSyncFailure 返回，循环中断。
//   - 收尾用 _, skipped, _ := 丢弃返回值与错误——中断无日志、无警告，
//     全程静默；连中断前已收集的部分跳过集也被一并丢弃。
// 结果：删节点后，已删 realm 隧道的端点仍残留在排在被删节点之后的存活
// 入口节点上继续提供服务，在线节点无重连触发时迟迟不收敛。
//
// 修法选型：只在删节点收尾调用点过滤掉被删节点自身 id，不改共享函数
// syncRealmNodes。理由：
//   - 改动面最小：stale id 的唯一生产者就是本函数——物化在级联删库前，
//     消费在级联删库后；同一函数内物化→删库→消费，删后集里混入已删
//     id 是本路径独有的时序问题。
//   - 语义最干净：被删节点不是收敛对象（记录已无、agent 侧服务已由
//     上方 cleanupNodeDataPlaneWithBudget 覆盖）；其余 7 处直接调用点
//     （隧道更新、删转发漏斗、force-delete、删隧道、switchTunnelEngine
//     ×2、syncRealmForward 间接路径）都不存在“调用时节点已被本函数
//     删掉”的情形，改 syncRealmNodes 会把“节点不存在”从硬失败降级
//     为静默跳过，掩盖那些路径上真正的竞态/误删，属共享行为改动，
//     不应为这一处调用点买单。
//   - 单入口隧道（入口仅为被删节点自身）过滤后为空集，syncRealmNodes
//     直接 no-op，无存活入口可漏，不受影响。

// seedEFR10RealmForwardTwoEntries 为站点搭双入口场景：realm 隧道 T 的
// 入口节点为 [1, 2]（节点 1 chain inx=1，节点 2 chain inx=2），一条
// 转发挂在两节点端口上。删节点 1 后，收尾 entryIDs 本为 [1, 2]——旧
// 代码在节点 1 处 getNodeRecord 报“节点不存在”即中断，节点 2 收敛
// 不到；修后须跳过已删的节点 1、照常收敛节点 2。
// createNode2=false 时不建节点 2 行（在线 harness 已由
// newKernelApplyScriptedAgent 建好两节点 live agent）。
func seedEFR10RealmForwardTwoEntries(t *testing.T, a *cleanupAgent, createNode2 bool) *forwardRecord {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if createNode2 {
		if err := a.h.repo.DB().Create(&model.Node{ID: 2, Name: "relay-2", Secret: "ef-r10-node-2-secret", ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
			t.Fatalf("create node 2: %v", err)
		}
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r10-realm-tunnel", 1)
	// 节点 2 再占一条 chain_type="1" 入口行（inx=2，排在节点 1 之后）：
	// 它是存活入口，删节点 1 后收敛必须触及它。
	tx := a.h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	if err := a.h.repo.CreateChainTunnelTx(tx, tunnelID, "1", 2, sql.NullInt64{}, "", 2, "tls", ""); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create entry chain hop for node 2: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("commit tx: %v", err)
	}
	if entryIDs, err := a.h.tunnelEntryNodeIDs(tunnelID); err != nil || len(entryIDs) != 2 || entryIDs[0] != 1 || entryIDs[1] != 2 {
		t.Fatalf("tunnel entry nodes = %v (err %v), want [1 2]: deleted node must sort before the surviving entry", entryIDs, err)
	}
	if err := a.h.repo.DB().Exec(`UPDATE tunnel SET engine = 'realm' WHERE id = ?`, tunnelID).Error; err != nil {
		t.Fatalf("mark tunnel realm: %v", err)
	}
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r10-realm-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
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

// TestEFR10P3DeleteNodeCascadeRealmSurvivingEntryConverges ——
// EF-R10-NEW-01（在线正向）：入口 [1, 2] 的 realm 隧道，删节点 1 后，
// 存活入口节点 2 必须照常收到 KernelApply 收敛（其 realm 内核行
// applied_hash 被成功下发改写）；删除本身仍成功、隧道进级联删除
// 清单、节点 2 记录保留。
//
// 种子关键点：节点 1 的 KernelApply 设为硬失败（"hard"）。删节点流程
// 里级联前的转发清理（controlRealmForward → syncRealmForward →
// syncRealmNodes([1, 2])）按节点顺序先触节点 1、遇硬失败即返回，
// 节点 2 在级联前根本没被渲染到——收尾 syncRealmNodes 是节点 2 唯一
// 的收敛机会。旧代码在收尾的节点 1 处 getNodeRecord 报“节点不存在”
// 即中断，节点 2 的 applied_hash 恒为空；修后跳过已删的节点 1、
// 照常收敛节点 2。
// （若节点 1 在线正常，级联前清理已把节点 2 渲染过，收尾只是冗余
// 重渲染，测不出本缺陷——故本测试不用全在线种子。）
func TestEFR10P3DeleteNodeCascadeRealmSurvivingEntryConverges(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: "hard", 2: ""})
	seedEFR10RealmForwardTwoEntries(t, a, false)
	// 内核行须先存在于入口节点 2：删后零端点时
	// ensureRealmKernel(2, false) 有既有行才返回行、继而下发
	// KernelApply；无行时直接跳过、本测试要的收敛根本不会产生
	// （同 R9 NEW-01 的机理）。
	if _, err := a.h.ensureRealmKernel(2, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	if k, err := a.h.repo.GetNodeKernelByType(2, kernel.TypeRealm); err != nil || k == nil || k.AppliedHash != "" {
		t.Fatalf("node 2 kernel row must exist with empty applied_hash before delete, got %+v err=%v", k, err)
	}
	_, _, outcome, err := a.h.deleteNodeByIDAfterGuardsOutcome(1, &nodeDeleteGuard{})
	if err != nil {
		t.Fatalf("deleteNodeByIDAfterGuardsOutcome: %v", err)
	}
	if outcome == nil || len(outcome.deletedTunnels) == 0 {
		t.Fatalf("cascade must report the deleted realm tunnel, outcome=%+v", outcome)
	}
	if n, _ := a.h.repo.GetNodeRecord(1); n != nil {
		t.Fatalf("node record survived delete: %+v", n)
	}
	if n, _ := a.h.repo.GetNodeRecord(2); n == nil {
		t.Fatalf("surviving entry node 2 must not be deleted")
	}
	// 收敛的直接证据：节点 2 的 realm 内核行被成功下发过。
	// （旧代码在节点 1 处即中断，节点 2 的 applied_hash 恒为空——
	// 级联前清理因节点 1 硬失败而没走到节点 2，收尾是唯一机会。）
	k, err := a.h.repo.GetNodeKernelByType(2, kernel.TypeRealm)
	if err != nil || k == nil {
		t.Fatalf("node 2 realm kernel row missing after delete: %+v %v", k, err)
	}
	if k.AppliedHash == "" {
		t.Fatalf("surviving entry node 2 was never converged: applied_hash still empty after deleting node 1 (KernelApply commands seen: %d)", len(a.commandsOfType("KernelApply")))
	}
}

// TestEFR10P3DeleteNodeCascadeRealmSurvivingEntryOfflineSkipLogs ——
// EF-R10-NEW-01（离线正向）：入口 [1, 2] 的 realm 隧道，存活入口
// 节点 2 离线时，删节点 1 后收敛跳过须记日志点名隧道与跳过的入口
// 节点 2；旧代码在节点 1 处即中断、连跳过集都丢弃，本日志根本不
// 会出现。删除本身仍成功、隧道进级联删除清单。
func TestEFR10P3DeleteNodeCascadeRealmSurvivingEntryOfflineSkipLogs(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR10RealmForwardTwoEntries(t, a, true)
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
		t.Fatalf("offline surviving entry skip must be logged, logs:\n%s", logs)
	}
	if !strings.Contains(logs, fmt.Sprintf("tunnel_id=%d", fwd.TunnelID)) {
		t.Fatalf("cascade skip log must name the tunnel, logs:\n%s", logs)
	}
	if !strings.Contains(logs, "skipped_nodes=[2]") {
		t.Fatalf("cascade skip log must name surviving entry node 2 as skipped, logs:\n%s", logs)
	}
	if n, _ := a.h.repo.GetNodeRecord(1); n != nil {
		t.Fatalf("node record survived delete: %+v", n)
	}
	if n, _ := a.h.repo.GetNodeRecord(2); n == nil {
		t.Fatalf("surviving entry node 2 must not be deleted")
	}
}

// TestEFR10P3DeleteNodeCascadeRealmSingleEntryUnaffected ——
// EF-R10-NEW-01（反向守卫）：单入口隧道（入口仅为被删节点自身）无
// 存活入口可漏——删节点必须成功、隧道进级联删除清单；过滤后入口
// 集为空，收尾 syncRealmNodes 直接 no-op，不得因此报错或中断删除。
func TestEFR10P3DeleteNodeCascadeRealmSingleEntryUnaffected(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: ""})
	fwd := seedEFRealmForward(t, a, 0, 0)
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	buf := ndelCaptureLog(t)
	_, _, outcome, err := a.h.deleteNodeByIDAfterGuardsOutcome(1, &nodeDeleteGuard{})
	if err != nil {
		t.Fatalf("deleteNodeByIDAfterGuardsOutcome(single-entry realm tunnel): %v", err)
	}
	if outcome == nil || len(outcome.deletedTunnels) == 0 {
		t.Fatalf("cascade must report the deleted realm tunnel, outcome=%+v", outcome)
	}
	if tr, _ := a.h.repo.GetTunnelRecord(fwd.TunnelID); tr != nil {
		t.Fatalf("tunnel row must be deleted, got %+v", tr)
	}
	if n, _ := a.h.repo.GetNodeRecord(1); n != nil {
		t.Fatalf("node record survived delete: %+v", n)
	}
	if logs := buf.String(); strings.Contains(logs, "realm tunnel convergence skipped offline") {
		t.Fatalf("single-entry delete must not log a convergence skip (no surviving entry), logs:\n%s", logs)
	}
}
