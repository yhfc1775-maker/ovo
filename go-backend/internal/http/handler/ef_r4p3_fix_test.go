package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

// EF 2.1.42 第四轮复审修复（EF-R4-NEW-02/03/06/07/08/09）：
//   - NEW-02：tunnelUpdate 两分支丢弃 scheduleSkippedNodeRetries
//     返回值——重试耗尽时回执仍暗示会自动重试，须按批量面口径报
//     “需人工处理”。
//   - NEW-03：tunnelUpdate 两分支非跳过警告仍丢弃——无跳过但有
//     确认待定（realm）或限速下发失败（gost）警告时，警告须进回执。
//   - NEW-06：redeployLocalNodeRuntime 首轮 backstop 的
//     stale-pending——隧道循环与转发循环之间节点恢复时，转发循环
//     已实测成功，隧道循环记的 skippedTunnelIDs 须按实测清零。
//   - NEW-07：30s 定时器触发时节点仍离线则静默空转——须记一行
//     日志并按既有 10 次上限续排，不无限续排。
//   - NEW-08：forwardResume 恢复失败文案无条件断言“仍处于暂停”
//     ——按转发当前 status 选文案，未暂停的转发不得谎称暂停。
//   - NEW-09：syncForwardServicesWithWarnings 内连接限制器
//     下发循环之后、sendNodeCommand 之前的那处 getNodeRecord
//     调用点失败仍 return nil, nil, err，丢已收集的跳过集与警告。

// newKernelApplySelectiveAgent builds a cleanupAgent whose mock agent
// ACKs every command except KernelApply. kernelApply controls that one
// command:
//   - "drop": never answers KernelApply (send times out →
//     errApplyConfirmPending, the confirm-pending warning path).
//   - "reject-offline": answers KernelApply with success=false and an
//     offline-classified message (the sync records an offline skip
//     while the WS session stays live, so realmForwardOfflineNodeIDs
//     finds no offline node and controlRealmForward takes its
//     fmt.Errorf fallback).
//
// Any other value ACKs KernelApply like the rest.
func newKernelApplySelectiveAgent(t *testing.T, kernelApply string) *cleanupAgent {
	t.Helper()
	r, err := repo.Open(fmt.Sprintf("%s/selective-%s.db", t.TempDir(), kernelApply))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	const secret = "ef-r4p3-selective-node"
	if err := r.DB().Create(&model.Node{ID: 1, Name: "relay", Secret: secret, ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	server := ws.NewServer(r, "test-jwt-secret")
	online := make(chan struct{})
	server.SetNodeOnlineHook(func(int64) { close(online) })
	serverDone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(serverDone)
		server.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	crypto, err := security.NewAESCrypto(secret)
	if err != nil {
		t.Fatal(err)
	}
	a := &cleanupAgent{h: &Handler{repo: r, wsServer: server}}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var envelope struct {
				Encrypted bool   `json:"encrypted"`
				Data      string `json:"data"`
			}
			if err := json.Unmarshal(payload, &envelope); err != nil {
				t.Errorf("decode command envelope: %v", err)
				return
			}
			if envelope.Encrypted {
				payload, err = crypto.Decrypt(envelope.Data)
				if err != nil {
					t.Errorf("decrypt command: %v", err)
					return
				}
			}
			var command cleanupAgentCommand
			if err := json.Unmarshal(payload, &command); err != nil {
				t.Errorf("decode command: %v", err)
				return
			}
			a.mu.Lock()
			a.commands = append(a.commands, command)
			a.mu.Unlock()
			if command.Type == "KernelApply" {
				switch kernelApply {
				case "drop":
					continue
				case "reject-offline":
					if err := conn.WriteJSON(map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": false, "message": "节点不在线"}); err != nil {
						return
					}
					continue
				}
			}
			if err := conn.WriteJSON(map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": true}); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-readerDone
		<-serverDone
	})
	select {
	case <-online:
	case <-time.After(3 * time.Second):
		t.Fatal("mock node did not come online")
	}
	if _, err := a.h.wsServer.SendCommand(1, "CleanupTestProbe", nil, time.Second); err != nil {
		t.Fatalf("mock agent transport unavailable: %v", err)
	}
	return a
}

// seedEFR4P3GostTwoNode seeds a plain gost forward on node 1 and adds
// node 2 (DB row only) so a tunnelUpdate can move the entry set
// {1} -> {1,2} and reach the gost forward-sync loop.
func seedEFR4P3GostTwoNode(t *testing.T, a *cleanupAgent, maxConn int) *forwardRecord {
	t.Helper()
	if err := a.h.repo.DB().Create(&model.Node{ID: 2, Name: "second", Secret: "ef-r4p3-second-node", ServerIP: "127.0.0.1", Port: "30001", Status: 1}).Error; err != nil {
		t.Fatalf("create node 2: %v", err)
	}
	return seedR19F03Forward(t, a, maxConn, 0)
}

// tunnelUpdateReceipt runs tunnelUpdate and decodes the envelope
// (msg + data.warnings) for receipt assertions.
func tunnelUpdateReceipt(t *testing.T, h *Handler, payload map[string]interface{}) (string, []string, string) {
	t.Helper()
	res := httptest.NewRecorder()
	h.tunnelUpdate(res, newAuthenticatedJSONRequest(t, payload))
	var env struct {
		Code int                    `json:"code"`
		Msg  string                 `json:"msg"`
		Data map[string]interface{} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode tunnel update response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("tunnelUpdate code = %d, want 0 (body=%s)", env.Code, res.Body.String())
	}
	var warnings []string
	if raw, ok := env.Data["warnings"].([]interface{}); ok {
		for _, w := range raw {
			if s, ok := w.(string); ok {
				warnings = append(warnings, s)
			}
		}
	}
	return env.Msg, warnings, res.Body.String()
}

// markEFR4P3RetryExhausted presets node 1's local-runtime retry state
// as gave-up (10 consecutive failures), i.e. the 30s carrier refuses
// any further queue for it.
func markEFR4P3RetryExhausted(t *testing.T, h *Handler, nodeID int64) {
	t.Helper()
	h.upgradeMu.Lock()
	defer h.upgradeMu.Unlock()
	if h.nodeLocalRuntimeRetryFail == nil {
		h.nodeLocalRuntimeRetryFail = make(map[int64]*nodeLocalRuntimeRetryFailState)
	}
	h.nodeLocalRuntimeRetryFail[nodeID] = &nodeLocalRuntimeRetryFailState{failures: nodeLocalRuntimeRetryMaxFailures, gaveUp: true}
}

// TestEFR4P3TunnelUpdateRealmRetryExhaustedNeedsManual ——
// EF-R4-NEW-02（realm 分支）。节点重试已耗尽时改 realm 隧道，
// 回执不得再暗示“待节点上线后下发/自动重试”，必须点名需人工处理。
func TestEFR4P3TunnelUpdateRealmRetryExhaustedNeedsManual(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)
	markEFR4P3RetryExhausted(t, a.h, 1)

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "需人工处理") {
		t.Fatalf("exhausted-retry tunnelUpdate receipt must say needs-manual-attention, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
	if strings.Contains(joined, "已排期自动重试") {
		t.Fatalf("exhausted-retry tunnelUpdate receipt must not promise a queued retry, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR4P3TunnelUpdateGostRetryExhaustedNeedsManual ——
// EF-R4-NEW-02（gost 分支）。入口离线、重试已耗尽时改隧道入口集，
// 回执同样须点名需人工处理，不得暗示自动重试。
func TestEFR4P3TunnelUpdateGostRetryExhaustedNeedsManual(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR4P3GostTwoNode(t, a, 0)
	markEFR4P3RetryExhausted(t, a.h, 1)
	// 全离线：转发循环的两个入口都跳过。
	// EF-R4P3 集成：假发送方须报 WS 哨兵 ws.ErrNodeOffline，而非
	// errors.New("节点不在线")——生产真实发送方在会话缺失时由
	// ws.SendCommandContext 在写出前即返回该哨兵（server.go），
	// X-R4-NEW-02 起离线判型只认哨兵；普通同文错误不再判离线。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		return ws.CommandResult{}, ws.ErrNodeOffline
	}

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id": fwd.TunnelID,
		"inNodeId": []map[string]interface{}{
			{"nodeId": 1, "protocol": "tls"},
			{"nodeId": 2, "protocol": "tls"},
		},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "需人工处理") {
		t.Fatalf("exhausted-retry tunnelUpdate receipt must say needs-manual-attention, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
	if strings.Contains(joined, "已排期自动重试") {
		t.Fatalf("exhausted-retry tunnelUpdate receipt must not promise a queued retry, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR4P3TunnelUpdateRealmConfirmPendingWarns —— EF-R4-NEW-03
// （realm 分支）。无跳过但有确认待定警告（KernelApply 回执超时，
// 命令已发出、下次 poll 收敛）时，回执须含该警告，不得丢弃。
func TestEFR4P3TunnelUpdateRealmConfirmPendingWarns(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "drop")
	fwd := seedEFRealmForward(t, a, 0, 0)
	// 回执超时预算收短：KernelApply 本是 20s/5m，单测不等墙钟。
	oldCmdTimeout, oldApplyTimeout := kernelCommandTimeout, kernelApplyTimeout
	kernelCommandTimeout = 300 * time.Millisecond
	kernelApplyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { kernelCommandTimeout, kernelApplyTimeout = oldCmdTimeout, oldApplyTimeout })

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "正在确认") {
		t.Fatalf("confirm-pending tunnelUpdate receipt must carry the pending-confirmation warning, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
	if strings.Contains(joined, "不在线") {
		t.Fatalf("confirm-pending is not an offline skip, receipt must not say offline, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR4P3TunnelUpdateGostNonSkipWarningSurvives —— EF-R4-NEW-03
// （gost 分支）。无跳过但有限速下发失败警告（连接限制器下发失败，
// 非致命、服务本身已落地）时，回执须含该警告，不得丢弃。
func TestEFR4P3TunnelUpdateGostNonSkipWarningSurvives(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFR4P3GostTwoNode(t, a, 7)
	// 连接限制器腿报真实失败（警告、不跳过），其余命令成功。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if commandType == "AddCLimiters" {
			return ws.CommandResult{}, errors.New("agent rejected limiter config")
		}
		return ws.CommandResult{}, nil
	}

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id": fwd.TunnelID,
		"inNodeId": []map[string]interface{}{
			{"nodeId": 1, "protocol": "tls"},
			{"nodeId": 2, "protocol": "tls"},
		},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "连接限制器下发失败") {
		t.Fatalf("non-skip limiter warning must survive in the tunnelUpdate receipt, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR4P3RedeployStalePendingClearedOnRecovery —— EF-R4-NEW-06。
// 隧道循环离线、转发循环在线的交错：节点在两轮之间恢复，转发循环
// 成功重推（含失势 limiter 清理）后，重推不得再报 errRedeployPending。
//
// 交错的构造方式：nodeCommandSender 按服务命令计数翻转——第 1、2
// 次（隧道循环的 UpdateService + AddService 回退）报离线，第 3
// 次起报成功，精确复现“先离线、后恢复”落在两轮之间的顺序；
// 重推环本身是串行的，不存在本缝之外的第二种交错。
func TestEFR4P3RedeployStalePendingClearedOnRecovery(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	seedR19F03Forward(t, a, 0, 0)

	var mu sync.Mutex
	serviceCalls := 0
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		mu.Lock()
		defer mu.Unlock()
		if commandType == "UpdateService" || commandType == "AddService" {
			serviceCalls++
			if serviceCalls <= 2 {
				return ws.CommandResult{}, errors.New("节点不在线")
			}
			return ws.CommandResult{}, nil
		}
		return ws.CommandResult{}, nil
	}

	if err := a.h.redeployLocalNodeRuntime(1); err != nil {
		t.Fatalf("redeployLocalNodeRuntime(node recovered between passes) = %v, want nil (stale pending must clear)", err)
	}
	mu.Lock()
	n := serviceCalls
	mu.Unlock()
	if n < 3 {
		t.Fatalf("expected the forward pass to re-push after recovery (≥3 service calls), got %d", n)
	}
}

// TestEFR4P3RetryTimerOfflineLogsAndReschedules —— EF-R4-NEW-07。
// 30s 定时器触发时节点仍离线（DB status=0，面板重启复位态）：
// 须记一行日志并按既有上限续排（失败计数 +1、重新入队），不得
// 静默空转。直接驱动 retryNodeLocalRuntime（定时器回调的唯一
// 入口），不依赖真实 30 秒墙钟。
func TestEFR4P3RetryTimerOfflineLogsAndReschedules(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	if err := a.h.repo.DB().Exec(`UPDATE node SET status = 0 WHERE id = 1`).Error; err != nil {
		t.Fatalf("mark node offline in db: %v", err)
	}
	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	a.h.retryNodeLocalRuntime(1)

	if got := buf.String(); !strings.Contains(got, "节点仍不在线") {
		t.Fatalf("timer firing on a still-offline node must log it, got log: %q", got)
	}
	a.h.upgradeMu.Lock()
	failState := a.h.nodeLocalRuntimeRetryFail[1]
	_, queued := a.h.nodeLocalRuntimeRetryQueued[1]
	a.h.upgradeMu.Unlock()
	if failState == nil || failState.failures != 1 {
		t.Fatalf("offline timer fire must count one retry failure, got %+v", failState)
	}
	if !queued {
		t.Fatal("offline timer fire must re-queue the retry instead of silently dropping it")
	}
	// 清掉本轮排期的真定时器（30 秒后触发会再记失败续排）。
	a.h.clearNodeLocalRuntimeRetry(1)
}

// TestEFR4P3RetryTimerOfflineStopsAtCap —— EF-R4-NEW-07 上限侧。
// 离线触发累计到第 10 次失败时转需人工：记 needs_manual_redeploy
// 日志，不再续排。
func TestEFR4P3RetryTimerOfflineStopsAtCap(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	if err := a.h.repo.DB().Exec(`UPDATE node SET status = 0 WHERE id = 1`).Error; err != nil {
		t.Fatalf("mark node offline in db: %v", err)
	}
	a.h.upgradeMu.Lock()
	if a.h.nodeLocalRuntimeRetryFail == nil {
		a.h.nodeLocalRuntimeRetryFail = make(map[int64]*nodeLocalRuntimeRetryFailState)
	}
	a.h.nodeLocalRuntimeRetryFail[1] = &nodeLocalRuntimeRetryFailState{failures: nodeLocalRuntimeRetryMaxFailures - 1}
	a.h.upgradeMu.Unlock()
	var buf bytes.Buffer
	oldOut := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(oldOut) })

	a.h.retryNodeLocalRuntime(1)

	if got := buf.String(); !strings.Contains(got, "needs_manual_redeploy") {
		t.Fatalf("10th offline timer fire must log needs_manual_redeploy, got log: %q", got)
	}
	a.h.upgradeMu.Lock()
	failState := a.h.nodeLocalRuntimeRetryFail[1]
	_, queued := a.h.nodeLocalRuntimeRetryQueued[1]
	a.h.upgradeMu.Unlock()
	if failState == nil || failState.failures != nodeLocalRuntimeRetryMaxFailures || !failState.gaveUp {
		t.Fatalf("10th offline timer fire must exhaust the streak, got %+v", failState)
	}
	if queued {
		t.Fatal("exhausted node must not be re-queued")
	}
}

// TestEFR4P3ForwardResumeOfflineWordingByStatus —— EF-R4-NEW-08
// （单条恢复，translateNodeOfflineError 的 resume 尾缀）。离线
// 恢复失败时：从未暂停的转发回执不得含“暂停”断言；已暂停的转发
// 回执仍须含“仍处于暂停”。
func TestEFR4P3ForwardResumeOfflineWordingByStatus(t *testing.T) {
	resumeMsg := func(t *testing.T, paused bool) string {
		t.Helper()
		a := newOfflineRedeployAgent(t)
		fwd := seedEFRealmForward(t, a, 0, 0)
		if paused {
			if err := a.h.repo.UpdateForwardStatus(fwd.ID, model.ForwardStatusPaused, time.Now().UnixMilli()); err != nil {
				t.Fatalf("pause forward: %v", err)
			}
		}
		res := httptest.NewRecorder()
		a.h.forwardResume(res, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": fwd.ID}))
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode resume response: %v (%s)", err, res.Body.String())
		}
		if env.Code == 0 {
			t.Fatalf("resume on an offline node must fail, got code 0 (body=%s)", res.Body.String())
		}
		return env.Msg
	}
	if msg := resumeMsg(t, false); strings.Contains(msg, "暂停") {
		t.Fatalf("resume failure for a never-paused forward must not claim it is paused, got msg=%q", msg)
	}
	if msg := resumeMsg(t, true); !strings.Contains(msg, "仍处于暂停") {
		t.Fatalf("resume failure for a paused forward must still say it stays paused, got msg=%q", msg)
	}
}

// TestEFR4P3ControlRealmForwardResumeWordingByStatus ——
// EF-R4-NEW-08（controlRealmForward 内删除/恢复分支的 resume
// 回退分支：按 forward.Status 选“保持暂停”/“未恢复”文案）。
// 同步跳过但 live 会话检查为空（会话在、KernelApply 却报离线错）
// 时走本分支：
// 从未暂停的转发不得说“保持暂停”，已暂停的仍说“保持暂停”。
func TestEFR4P3ControlRealmForwardResumeWordingByStatus(t *testing.T) {
	run := func(t *testing.T, paused bool) error {
		t.Helper()
		a := newKernelApplySelectiveAgent(t, "reject-offline")
		fwd, _ := seedEFR3P3RealmForwards(t, a)
		if paused {
			if err := a.h.repo.UpdateForwardStatus(fwd.ID, model.ForwardStatusPaused, time.Now().UnixMilli()); err != nil {
				t.Fatalf("pause forward: %v", err)
			}
			var err error
			fwd, err = a.h.getForwardRecord(fwd.ID)
			if err != nil {
				t.Fatalf("re-read forward: %v", err)
			}
		}
		return a.h.controlRealmForward(fwd, "ResumeService")
	}
	err := run(t, false)
	if err == nil {
		t.Fatal("controlRealmForward(ResumeService, live session but offline KernelApply) = nil, want the fallback error")
	}
	if strings.Contains(err.Error(), "暂停") {
		t.Fatalf("resume fallback for a never-paused forward must not claim it stays paused, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), "未恢复") {
		t.Fatalf("resume fallback for a never-paused forward must say it was not restored, got %q", err.Error())
	}
	err = run(t, true)
	if err == nil {
		t.Fatal("controlRealmForward(ResumeService, paused) = nil, want the fallback error")
	}
	if !strings.Contains(err.Error(), "转发保持暂停状态") {
		t.Fatalf("resume fallback for a paused forward must still say it stays paused, got %q", err.Error())
	}
}

// TestEFR4P3ForwardBatchResumeOfflineWordingByStatus ——
// EF-R4-NEW-08（批量恢复面，forwardBatchResume 复用
// batchForwardPauseResume 的 resume 动作）。与单条恢复同口径：
// 未暂停转发的失败原因不得含“暂停”断言，已暂停的仍含“仍处于暂停”。
func TestEFR4P3ForwardBatchResumeOfflineWordingByStatus(t *testing.T) {
	batchReason := func(t *testing.T, paused bool) string {
		t.Helper()
		a := newOfflineRedeployAgent(t)
		fwd := seedEFRealmForward(t, a, 0, 0)
		if paused {
			if err := a.h.repo.UpdateForwardStatus(fwd.ID, model.ForwardStatusPaused, time.Now().UnixMilli()); err != nil {
				t.Fatalf("pause forward: %v", err)
			}
		}
		res := httptest.NewRecorder()
		a.h.forwardBatchResume(res, newAuthenticatedJSONRequest(t, map[string]interface{}{"ids": []int64{fwd.ID}}))
		var env struct {
			Code int `json:"code"`
			Data struct {
				SuccessCount int `json:"successCount"`
				FailCount    int `json:"failCount"`
				Failures     []struct {
					Reason string `json:"reason"`
				} `json:"failures"`
			} `json:"data"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode batch resume response: %v (%s)", err, res.Body.String())
		}
		if env.Data.FailCount != 1 || len(env.Data.Failures) != 1 {
			t.Fatalf("batch resume on an offline node must fail exactly once, got %+v (body=%s)", env.Data, res.Body.String())
		}
		return env.Data.Failures[0].Reason
	}
	if reason := batchReason(t, false); strings.Contains(reason, "暂停") {
		t.Fatalf("batch resume failure for a never-paused forward must not claim it is paused, got reason=%q", reason)
	}
	if reason := batchReason(t, true); !strings.Contains(reason, "仍处于暂停") {
		t.Fatalf("batch resume failure for a paused forward must still say it stays paused, got reason=%q", reason)
	}
}

// TestEFR4P3GetNodeRecordFailureKeepsSkipped —— EF-R4-NEW-09。
// 两入口转发：节点 1（离线）在总速腿跳过，后一端口取节点行失败
// （节点 2 的行已删）时，整单仍是硬失败，但跳过集与警告不得丢。
func TestEFR4P3GetNodeRecordFailureKeepsSkipped(t *testing.T) {
	a := newTwoNodeSameNameAgent(t)
	now := time.Now().UnixMilli()
	if _, err := a.h.repo.CreateUser("admin", "hash", 0, now+86400000, 1, 1, 100, 1, 0, now); err != nil {
		t.Fatalf("create user: %v", err)
	}
	if err := a.h.repo.DB().Exec(`
		INSERT INTO speed_limit(id, name, speed, created_time, status)
		VALUES(5, 'ef-r4p3-total', 100, 1, 1)
	`).Error; err != nil {
		t.Fatalf("insert speed_limit: %v", err)
	}
	tunnelID := seedTunnelForNftables(t, a.h, "ef-r4p3-getnode-tunnel", 1)
	// 注意：故意不给节点 2 建 chain 行——隧道入口只剩节点 1，
	// tunnelUsesNftables 才不会在端口循环之前就因节点 2 的行缺失
	// 而失败；转发端口仍覆盖节点 1、2（CreateForwardTx 的端口集
	// 与入口集是独立的表），连接限制器下发循环之后、sendNodeCommand
	// 之前的那处 getNodeRecord 调用失败才能在
	// 节点 1 已跳过之后发生。
	forwardID, err := a.h.repo.CreateForwardTx(
		1, "admin", "ef-r4p3-getnode-forward", tunnelID, "203.0.113.9:9001", "fifo", now, 1,
		[]int64{1, 2}, 22000, "", 5, 0, 0, nil, 0, 0, 0,
	)
	if err != nil {
		t.Fatalf("create forward: %v", err)
	}
	fwd, err := a.h.getForwardRecord(forwardID)
	if err != nil {
		t.Fatalf("get forward: %v", err)
	}
	// 后一端口的节点行消失（删库竞态/仓储错）。
	if err := a.h.repo.DB().Exec(`DELETE FROM node WHERE id = 2`).Error; err != nil {
		t.Fatalf("delete node 2: %v", err)
	}

	// 节点 1（离线）报离线错、节点 2（在线）的命令均成功。
	// EF-R4P3 集成：假发送方须报 WS 哨兵 ws.ErrNodeOffline（见
	// 本文件 tunnelUpdate gost 测试处的注：生产真实发送方在会话
	// 缺失时返回该哨兵，X-R4-NEW-02 起离线判型只认哨兵）。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if nodeID == 1 {
			return ws.CommandResult{}, ws.ErrNodeOffline
		}
		return ws.CommandResult{}, nil
	}
	warnings, skipped, err := a.h.syncForwardServicesWithWarnings(fwd, "UpdateService", true)
	if err == nil {
		t.Fatal("syncForwardServicesWithWarnings must still hard-fail when node 2's record cannot be read")
	}
	if len(skipped) != 1 || skipped[0] != 1 {
		t.Fatalf("skippedOfflineNodeIDs = %v, want [1] (node 1's skip must survive the getNodeRecord failure)", skipped)
	}
	if joined := strings.Join(warnings, "\n"); !strings.Contains(joined, offlineSkipWarningMarker) {
		t.Fatalf("offline-skip warning for node 1 must survive the hard return, got warnings: %v", warnings)
	}
}
