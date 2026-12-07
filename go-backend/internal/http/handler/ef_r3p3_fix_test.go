package handler

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

// EF 2.1.42 第三轮复审修复（EF-NEW-01~05）：
//   - EF-NEW-01：controlRealmForward 离线判定改走类型化跳过集，
//     不再扫 warnings 文案。
//   - EF-NEW-02：失败重推在重试窗口内撞上离线时不得读作成功、
//     不得清孤儿标记与重试排队；redeployTunnelAndForwards 返回
//     跳过集，retryFailedRedeploys 以 (recovered, pending) 回执。
//   - EF-NEW-03：批量重推与隧道更新的用户面回执把跳过报 pending
//     + 警告，并排期 30 秒重试。
//   - EF-NEW-04：nft 分支离线走 pending/自动 reconcile，不再硬失败。
//   - EF-NEW-05：限速腿非离线硬返时保留已收集的跳过集与警告。

// seedEFR3P3RealmForwards seeds two running realm-engine forwards on
// node 1 (separate tunnels). Two are needed: controlRealmForward
// renders the node's REMAINING forwards when pausing/deleting one
// (the target is override-excluded), so a lone forward renders an
// empty endpoint set and never touches the offline node at all.
func seedEFR3P3RealmForwards(t *testing.T, a *cleanupAgent) (first, second *forwardRecord) {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	mk := func(name string, port int) *forwardRecord {
		t.Helper()
		tunnelID := seedTunnelForNftables(t, a.h, "ef-r3p3-realm-tunnel-"+name, 1)
		if err := a.h.repo.DB().Exec(`UPDATE tunnel SET engine = 'realm' WHERE id = ?`, tunnelID).Error; err != nil {
			t.Fatalf("mark tunnel realm: %v", err)
		}
		forwardID, err := a.h.repo.CreateForwardTx(
			1, "admin", "ef-r3p3-realm-forward-"+name, tunnelID, "203.0.113.9:9001", "fifo", now, 1,
			[]int64{1}, port, "", nil, 0, 0, nil, 0, 0, 0,
		)
		if err != nil {
			t.Fatalf("create forward: %v", err)
		}
		forward, err := a.h.getForwardRecord(forwardID)
		if err != nil {
			t.Fatalf("get forward: %v", err)
		}
		return forward
	}
	return mk("a", 22010), mk("b", 22011)
}

// seedEFR3P3GostForward seeds one plain gost forward on node 1 like
// seedR19F03Forward, but assumes the admin user already exists (the
// shared seeders each create it, so two seeds on one handler would
// collide on "用户名已存在").
func seedEFR3P3GostForward(t *testing.T, a *cleanupAgent) *forwardRecord {
	t.Helper()
	now := time.Now().UnixMilli()
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r3p3-gost-tunnel", 1)
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r3p3-gost-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1}, 22020, "", nil, 0, 0, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	forward, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	return forward
}

// TestEFR3P3RealmForwardOfflineUsesTypedSkip —— EF-NEW-01。
// realm 转发入口离线时，暂停/删除/恢复都必须大声失败（暂停报定型
// 文案，删除/恢复报类型化 nodeOfflineError），且判定走跳过集、
// 不扫 warnings 文案。本测试是行为刻画：当前生产代码里离线警告与
// 跳过集是原子同出的，文案扫描与类型化判定在可达状态上无行为差；
// 修复的价值是去文案依赖——改后 realm.go 内不再有对 warnings 的
// “不在线”文本扫描（grep 核查），文案一改不再误判。
func TestEFR3P3RealmForwardOfflineUsesTypedSkip(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd, _ := seedEFR3P3RealmForwards(t, a)

	if err := a.h.controlRealmForward(fwd, "PauseService"); err == nil || !strings.Contains(err.Error(), "realm 暂停未下发") {
		t.Fatalf("controlRealmForward(PauseService, offline node) = %v, want the loud pause-not-delivered error", err)
	}
	for _, cmd := range []string{"DeleteService", "ResumeService"} {
		err := a.h.controlRealmForward(fwd, cmd)
		if err == nil {
			t.Fatalf("controlRealmForward(%s, offline node) = nil, want typed nodeOfflineError", cmd)
		}
		if !IsNodeOfflineError(err) {
			t.Fatalf("controlRealmForward(%s, offline node) = %v (%T), want *nodeOfflineError", cmd, err, err)
		}
	}

	// 在线反向守卫：同一操作在在线节点上不得误判离线。
	b := newCleanupAgent(t)
	onlineFwd, _ := seedEFR3P3RealmForwards(t, b)
	if err := b.h.controlRealmForward(onlineFwd, "PauseService"); err != nil {
		t.Fatalf("controlRealmForward(PauseService, online node) = %v, want nil", err)
	}
}

// TestEFR3P3RetryFailedRedeployOfflineSkipIsPending —— EF-NEW-02
// 端到端（隧道重试分支）。首轮真实失败（agent 明确拒绝）进
// tunnelFailed，重试窗口内节点变离线：重试不得读作成功——重推须
// 报 errRedeployPending、不得发 DeleteCLimiters（失势清理）、不得
// 清孤儿标记、30 秒重试须排期且 pending 不计失败。
//
// 竞态的构造方式：nodeCommandSender 按服务命令计数翻转——第 1、2
// 次（首轮 UpdateService 及其 AddService 回退）报真实失败，第 3
// 次起报离线，精确复现“先真实错误、后变离线”落在 1s/2s/4s 重
// 试窗内的交错。真实墙钟并发无法在单测里稳定复现，但本交错是
// 该竞态的全部决定性顺序；重试环本身是串行的（sleep 后逐项重推），
// 不存在本缝之外的第二种交错。
func TestEFR3P3RetryFailedRedeployOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedR19F03Forward(t, a, 0, 0)
	tunnelID := fwd.TunnelID

	// 孤儿标记先行置位：跳过时不得清（旧口径误清）。
	now := time.Now().UnixMilli()
	if err := a.h.repo.UpsertConfig(repo.RMShareOrphanTunnelsKey, fmt.Sprintf("[%d,999]", tunnelID), now); err != nil {
		t.Fatalf("seed orphan flag: %v", err)
	}

	type sentCmd struct {
		nodeID int64
		cmd    string
	}
	var mu sync.Mutex
	var sent []sentCmd
	serviceCalls := 0
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		mu.Lock()
		sent = append(sent, sentCmd{nodeID, commandType})
		if commandType == "UpdateService" || commandType == "AddService" {
			serviceCalls++
			n := serviceCalls
			mu.Unlock()
			if n <= 2 {
				// 首轮：真实失败（UpdateService + AddService 回退）。
				return ws.CommandResult{}, errors.New("agent rejected service config")
			}
			// 重试窗口内节点变离线。
			return ws.CommandResult{}, errors.New("节点不在线")
		}
		mu.Unlock()
		return ws.CommandResult{}, nil
	}
	sentTypes := func(want string) int {
		mu.Lock()
		defer mu.Unlock()
		n := 0
		for _, c := range sent {
			if c.cmd == want {
				n++
			}
		}
		return n
	}

	if err := a.h.redeployLocalNodeRuntime(1); !errors.Is(err, errRedeployPending) {
		t.Fatalf("redeployLocalNodeRuntime(race: real failure then offline) = %v, want errRedeployPending", err)
	}
	if n := sentTypes("DeleteCLimiters"); n != 0 {
		t.Fatalf("a retry that only skipped must not run stale-limiter cleanup, got %d DeleteCLimiters: %+v", n, sent)
	}
	// 孤儿标记须保留（隧道从未真正重推成功）。
	cfg, err := a.h.repo.GetConfigByName(repo.RMShareOrphanTunnelsKey)
	if err != nil || cfg == nil || !strings.Contains(cfg.Value, fmt.Sprintf("%d", tunnelID)) {
		t.Fatalf("orphan flag for tunnel %d must survive a skipped redeploy, got %+v err=%v", tunnelID, cfg, err)
	}

	// 重试载体：pending 排期 30 秒重试，且不计失败。
	a.h.retryNodeLocalRuntime(1)
	a.h.upgradeMu.Lock()
	_, queued := a.h.nodeLocalRuntimeRetryQueued[1]
	failState := a.h.nodeLocalRuntimeRetryFail[1]
	a.h.upgradeMu.Unlock()
	if !queued {
		t.Fatal("pending redeploy must schedule the 30s node-local-runtime retry")
	}
	if failState != nil && failState.failures != 0 {
		t.Fatalf("pending must not count as a retry failure, got %+v", failState)
	}
}

// TestEFR3P3RetryFailedRedeploysForwardSkipIsPending —— EF-NEW-02
// 直接单测（转发重试分支）：已在失败清单里的转发在重试时撞上离线，
// retryFailedRedeploys 须报 (recovered=false, pending=true)，且不发
// DeleteCLimiters。
func TestEFR3P3RetryFailedRedeploysForwardSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	forward := seedR19F03Forward(t, a, 0, 0)

	type sentCmd struct {
		nodeID int64
		cmd    string
	}
	var mu sync.Mutex
	var sent []sentCmd
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		mu.Lock()
		sent = append(sent, sentCmd{nodeID, commandType})
		mu.Unlock()
		return ws.CommandResult{}, errors.New("节点不在线")
	}

	recovered, pending := a.h.retryFailedRedeploys(1, map[int64]struct{}{}, []failedForward{{id: forward.ID, forward: forward, err: errors.New("boom")}})
	if recovered || !pending {
		t.Fatalf("retryFailedRedeploys(forward skipped offline) = (recovered=%v, pending=%v), want (false, true)", recovered, pending)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, c := range sent {
		if c.cmd == "DeleteCLimiters" {
			t.Fatalf("a skipped retry must not run stale-limiter cleanup, got DeleteCLimiters in %+v", sent)
		}
	}
}

// TestEFR3P3BatchRedeployOfflineSkipIsPending —— EF-NEW-03。
// 批量重推离线隧道（realm 与 gost 各一）：回执不得计 success，须计
// pending + 警告 + 30 秒重试排期。
func TestEFR3P3BatchRedeployOfflineSkipIsPending(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	realmFwd := seedEFRealmForward(t, a, 0, 0)
	gostFwd := seedEFR3P3GostForward(t, a)

	res := httptest.NewRecorder()
	a.h.tunnelBatchRedeploy(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"ids": []int64{realmFwd.TunnelID, gostFwd.TunnelID},
	}))
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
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
		t.Fatalf("decode batch redeploy response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch redeploy receipt code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	if env.Data.SuccessCount != 0 || env.Data.FailCount != 0 || env.Data.PendingCount != 2 {
		t.Fatalf("success/fail/pending = %d/%d/%d, want 0/0/2 (body=%s)", env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
	if len(env.Data.Pending) != 2 {
		t.Fatalf("pending entries = %+v, want 2 (body=%s)", env.Data.Pending, res.Body.String())
	}
	joined := strings.Join(env.Data.Warnings, "\n")
	for _, want := range []string{"不在线", "已跳过下发", "已排期自动重试"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("batch receipt warnings must say %q, got %q (body=%s)", want, joined, res.Body.String())
		}
	}
	for _, p := range env.Data.Pending {
		if !strings.Contains(p.Reason, "不在线") || !strings.Contains(p.Reason, "已排期自动重试") {
			t.Fatalf("pending reason must name the offline skip and the queued retry, got %q", p.Reason)
		}
	}
	a.h.upgradeMu.Lock()
	_, queued := a.h.nodeLocalRuntimeRetryQueued[1]
	a.h.upgradeMu.Unlock()
	if !queued {
		t.Fatal("batch pending must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestEFR3P3BatchRedeployOnlineStillSucceeds —— EF-NEW-03 反向守卫。
// 在线节点批量重推仍计 success、pending 为 0。
func TestEFR3P3BatchRedeployOnlineStillSucceeds(t *testing.T) {
	a := newCleanupAgent(t)
	fwd := seedR19F03Forward(t, a, 0, 0)

	res := httptest.NewRecorder()
	a.h.tunnelBatchRedeploy(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"ids": []int64{fwd.TunnelID},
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
		t.Fatalf("decode batch redeploy response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 || env.Data.SuccessCount != 1 || env.Data.FailCount != 0 || env.Data.PendingCount != 0 {
		t.Fatalf("online batch redeploy = code %d success/fail/pending %d/%d/%d, want 0 1/0/0 (body=%s)",
			env.Code, env.Data.SuccessCount, env.Data.FailCount, env.Data.PendingCount, res.Body.String())
	}
}

// TestEFR3P3TunnelUpdateRealmOfflineSkipWarnsAndRetries —— EF-NEW-03
// （tunnelUpdate realm 分支）。改 realm 隧道而入口离线时，回执仍是
// code 0“已保存”，但必须带离线警告（不是悄悄成功），且跳过节点
// 排期 30 秒重试。
func TestEFR3P3TunnelUpdateRealmOfflineSkipWarnsAndRetries(t *testing.T) {
	// 离线脚手架自带节点 1 的行（tunnelUpdate 的链解析要读节点行，
	// 只建转发不建节点会报“节点不存在”）。
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)
	h := a.h

	res := httptest.NewRecorder()
	h.tunnelUpdate(res, newAuthenticatedJSONRequest(t, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	}))
	var env struct {
		Code int                    `json:"code"`
		Msg  string                 `json:"msg"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode tunnel update response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("tunnelUpdate(realm, offline node) code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	warnings, _ := env.Data["warnings"].([]interface{})
	var joined strings.Builder
	joined.WriteString(env.Msg)
	for _, w := range warnings {
		if s, ok := w.(string); ok {
			joined.WriteString("\n")
			joined.WriteString(s)
		}
	}
	if !strings.Contains(joined.String(), "不在线") {
		t.Fatalf("tunnelUpdate receipt must warn about the offline skip, got msg=%q warnings=%v (body=%s)", env.Msg, warnings, res.Body.String())
	}
	h.upgradeMu.Lock()
	_, queued := h.nodeLocalRuntimeRetryQueued[1]
	h.upgradeMu.Unlock()
	if !queued {
		t.Fatal("tunnelUpdate realm skip must schedule the 30s node-local-runtime retry for node 1")
	}
}

// TestEFR3P3NftOfflineSkipIsPending —— EF-NEW-04。
// nft 转发入口离线（SSH 拨号被拒）：同步须走 pending（跳过集 +
// 警告、不返硬错），重推报 errRedeployPending 且不计失败；
// nft apply 失败标记须置位（恢复后采集循环触发自动 reconcile）。
func TestEFR3P3NftOfflineSkipIsPending(t *testing.T) {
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

	tunnelID := seedTunnelForNftables(t, h, "ef-r3p3-nft-tunnel", fixture.nodeID)
	fwd := seedForwardForNftables(t, h, tunnelID, fixture.nodeID, "203.0.113.9:9001", 22000)

	warnings, skipped, err := h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
	if err != nil {
		t.Fatalf("syncForwardServicesWithWarnings(nft, offline node) = %v, want nil error with a pending skip", err)
	}
	if len(skipped) != 1 || skipped[0] != fixture.nodeID {
		t.Fatalf("skippedOfflineNodeIDs = %v, want [%d]", skipped, fixture.nodeID)
	}
	if joined := strings.Join(warnings, "\n"); !strings.Contains(joined, offlineSkipWarningMarker) {
		t.Fatalf("nft offline-skip warning must carry the skip marker, got warnings: %v", warnings)
	}
	if !h.nftApplyFailed[fixture.nodeID] {
		t.Fatal("nft apply-failed flag must be set so the collect loop triggers auto reconcile on recovery")
	}

	// 端到端：重推报 pending，不报失败、不计失败、不误报需人工重推。
	if err := h.redeployLocalNodeRuntime(fixture.nodeID); !errors.Is(err, errRedeployPending) {
		t.Fatalf("redeployLocalNodeRuntime(nft, offline node) = %v, want errRedeployPending", err)
	}
	h.retryNodeLocalRuntime(fixture.nodeID)
	h.upgradeMu.Lock()
	_, queued := h.nodeLocalRuntimeRetryQueued[fixture.nodeID]
	failState := h.nodeLocalRuntimeRetryFail[fixture.nodeID]
	h.upgradeMu.Unlock()
	if !queued {
		t.Fatal("pending nft redeploy must schedule the 30s node-local-runtime retry")
	}
	if failState != nil && failState.failures != 0 {
		t.Fatalf("pending must not count as a retry failure, got %+v", failState)
	}
}

// seedNftablesSSHConfigWithHost seeds an SSH config pointing at the
// given host/port (seedNftablesSSHConfig hardcodes TEST-NET, whose
// dial may hang; a closed loopback port fails fast with "connection
// refused", which is what the offline classifier matches).
func seedNftablesSSHConfigWithHost(t *testing.T, h *Handler, nodeID int64, host string, port int) {
	t.Helper()
	if err := h.repo.UpsertNodeSSHConfig(nodeID, repo.NftSSHConfigInput{
		Host:     host,
		Port:     port,
		Username: "root",
		AuthType: "password",
		Password: "secret",
		SudoMode: "none",
	}, time.Now().UnixMilli()); err != nil {
		t.Fatalf("upsert ssh config: %v", err)
	}
}

// TestEFR3P3LimiterLegHardErrorKeepsSkipped —— EF-NEW-05。
// 两入口转发：节点 1（离线）在总速腿跳过，节点 2（在线）在总速腿
// 真失败。整单仍是硬失败，但跳过集与警告不得丢。
func TestEFR3P3LimiterLegHardErrorKeepsSkipped(t *testing.T) {
	a := newTwoNodeSameNameAgent(t)
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := a.h.repo.DB().Exec(`
		INSERT INTO speed_limit(id, name, speed, created_time, status)
		VALUES(5, 'ef-r3p3-total', 100, 1, 1)
	`).Error; err != nil {
		t.Fatalf("insert speed_limit: %v", err)
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r3p3-limiter-tunnel", 1)
	tx := a.h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	if err := a.h.repo.CreateChainTunnelTx(tx, tunnelID, "1", 2, sql.NullInt64{}, "", 2, "tls", ""); err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create chain tunnel for node 2: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r3p3-limiter-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1, 2}, 22000, "", 5, 0, 0, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	fwd, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}

	// 节点 1（离线）报离线错、节点 2（在线）的限速腿报真实硬错。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if nodeID == 1 {
			return ws.CommandResult{}, errors.New("节点不在线")
		}
		return ws.CommandResult{}, errors.New("agent rejected limiter config")
	}
	warnings, skipped, err := a.h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
	if err == nil {
		t.Fatal("syncForwardServicesWithWarnings must still hard-fail when node 2's limiter leg really fails")
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("skippedOfflineNodeIDs = %v, want [1] (node 1's skip must survive node 2's hard failure)", skipped)
	}
	if joined := strings.Join(warnings, "\n"); !strings.Contains(joined, offlineSkipWarningMarker) {
		t.Fatalf("offline-skip warning for node 1 must survive the hard return, got warnings: %v", warnings)
	}
}
