package handler

import (
	"encoding/json"
	"errors"
	"fmt"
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

// EF 2.1.42 第六轮复审修复（EF-R6-NEW-01/02/03/04）：
//   - NEW-01：引擎切换硬失败分支丢弃 engineWarnings——
//     switchTunnelEngine 已把警告与硬失败一并回传，tunnelUpdate
//     的 err 分支只拼了跳过集，确认待定/限速下发失败等警告被丢掉。
//   - NEW-02：realm 非切换分支硬失败丢弃 realmWarnings——
//     同函数内 gost 分支先无条件并入 fwdWarnings 再判 err，realm
//     分支直接以 rse.msg 回执，先行节点的确认待定警告随之丢掉。
//   - NEW-03：切到 realm 时限速/最大连接数失效无提示——
//     forwardHasIneffectiveLimits 检查只存在于 syncRealmForward
//     与 nft 分支，tunnelUpdate 的两条 realm 路径只调
//     syncRealmNodes，从不查该谓词，带限速的隧道切到 realm 后限制
//     悄悄失效、回执仍报“已保存”。
//   - NEW-04：R5 报告“只有 gost→realm 能触发确认待定”不准确，
//     且 switchTunnelEngine 的 fromRealm 分支（realm→gost）内
//     syncRealmNodes 调用点的确认待定路径无测试覆盖——已有 realm 内核行
//     时 realm→gost 同样下发 KernelApply（零端点仍渲染），超时
//     同样产生确认待定警告；直调 switchTunnelEngine 的提交测试
//     此前全部丢弃 warnings 返回值。

// tunnelUpdateRawReceipt runs tunnelUpdate and decodes the envelope
// without asserting success, so hard-failure receipts (NEW-01/02)
// can be asserted on their error message too.
func tunnelUpdateRawReceipt(t *testing.T, h *Handler, payload map[string]interface{}) (int, string, []string, string) {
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
	var warnings []string
	if raw, ok := env.Data["warnings"].([]interface{}); ok {
		for _, w := range raw {
			if s, ok := w.(string); ok {
				warnings = append(warnings, s)
			}
		}
	}
	return env.Code, env.Msg, warnings, res.Body.String()
}

// shortenKernelApplyTimeouts shrinks the KernelApply receipt budgets
// so a dropped receipt surfaces as confirm-pending in milliseconds
// instead of wall-clock seconds (same approach as the R4/R5 tests).
func shortenKernelApplyTimeouts(t *testing.T) {
	t.Helper()
	oldCmdTimeout, oldApplyTimeout := kernelCommandTimeout, kernelApplyTimeout
	kernelCommandTimeout = 300 * time.Millisecond
	kernelApplyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { kernelCommandTimeout, kernelApplyTimeout = oldCmdTimeout, oldApplyTimeout })
}

// newKernelApplyScriptedAgent builds a cleanupAgent with one live mock
// agent per node in modes, mirroring newKernelApplySelectiveAgent but
// with per-node KernelApply behaviour:
//   - "drop": never answers KernelApply (send times out →
//     errApplyConfirmPending, the confirm-pending warning path).
//   - "hard": answers KernelApply with success=false and a hard,
//     non-offline message (syncRealmNodes returns a hard error while
//     keeping warnings collected from earlier nodes).
//   - anything else: ACKs KernelApply like every other command.
func newKernelApplyScriptedAgent(t *testing.T, modes map[int64]string) *cleanupAgent {
	t.Helper()
	r, err := repo.Open(fmt.Sprintf("%s/scripted-%d.db", t.TempDir(), len(modes)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	server := ws.NewServer(r, "test-jwt-secret")
	var onlineMu sync.Mutex
	onlineCount := 0
	onlineAll := make(chan struct{})
	server.SetNodeOnlineHook(func(int64) {
		onlineMu.Lock()
		defer onlineMu.Unlock()
		onlineCount++
		if onlineCount == len(modes) {
			close(onlineAll)
		}
	})
	serverDone := make(chan struct{})
	var serverDoneOnce sync.Once
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer serverDoneOnce.Do(func() { close(serverDone) })
		server.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	a := &cleanupAgent{h: &Handler{repo: r, wsServer: server}}
	for nodeID, mode := range modes {
		secret := fmt.Sprintf("ef-r6p3-node-%d", nodeID)
		name := fmt.Sprintf("relay-%d", nodeID)
		if nodeID == 1 {
			name = "relay"
		}
		if err := r.DB().Create(&model.Node{ID: nodeID, Name: name, Secret: secret, ServerIP: "127.0.0.1", Port: "30000", Status: 1}).Error; err != nil {
			t.Fatal(err)
		}
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secret, nil)
		if err != nil {
			t.Fatal(err)
		}
		crypto, err := security.NewAESCrypto(secret)
		if err != nil {
			t.Fatal(err)
		}
		readerDone := make(chan struct{})
		go func(conn *websocket.Conn, crypto *security.AESCrypto, mode string) {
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
					switch mode {
					case "drop":
						continue
					case "hard":
						if err := conn.WriteJSON(map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": false, "message": "kernel apply rejected: bad config"}); err != nil {
							return
						}
						continue
					}
				}
				if err := conn.WriteJSON(map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": true}); err != nil {
					return
				}
			}
		}(conn, crypto, mode)
		t.Cleanup(func() {
			_ = conn.Close()
			<-readerDone
			<-serverDone
		})
	}
	select {
	case <-onlineAll:
	case <-time.After(3 * time.Second):
		t.Fatal("mock nodes did not come online")
	}
	if _, err := a.h.wsServer.SendCommand(1, "CleanupTestProbe", nil, time.Second); err != nil {
		t.Fatalf("mock agent transport unavailable: %v", err)
	}
	return a
}

// TestEFR6P3TunnelUpdateEngineSwitchHardFailKeepsWarnings ——
// EF-R6-NEW-01（引擎切换硬失败路径）。realm→gost 切换中节点 1 的
// KernelApply 回执超时（确认待定警告已产生），gost 服务同步硬失败
// 时，回执错误里须同时含确认待定警告，不得只说“数据面同步失败”。
func TestEFR6P3TunnelUpdateEngineSwitchHardFailKeepsWarnings(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "drop")
	fwd := seedEFRealmForward(t, a, 0, 0)
	shortenKernelApplyTimeouts(t)
	// 内核行须先存在：进切换时 DB 引擎已是 gost、端点为零，
	// ensureRealmKernel(nodeID, false) 只在有既有行时才返回行、
	// 继而下发 KernelApply 产生确认待定警告；无行时直接跳过、
	// 本测试要的警告根本不会产生（同 NEW-04 的机理）。
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}
	// gost 服务腿报真实硬失败（非离线、非 not-found），其余命令成功。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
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
	if code == 0 {
		t.Fatalf("engine-switch with a hard gost failure must fail, got code 0 (body=%s)", body)
	}
	if !strings.Contains(msg, "引擎已切换，但数据面同步失败") {
		t.Fatalf("engine-switch hard-failure receipt must say the data-plane sync failed, got msg=%q (body=%s)", msg, body)
	}
	if !strings.Contains(msg, "正在确认") {
		t.Fatalf("engine-switch hard-failure receipt must still carry the pending-confirmation warning, got msg=%q (body=%s)", msg, body)
	}
	if strings.Contains(msg, "agent rejected") {
		t.Fatalf("engine-switch receipt must not leak the raw agent error, got msg=%q (body=%s)", msg, body)
	}
}

// TestEFR6P3TunnelUpdateRealmHardFailKeepsWarnings —— EF-R6-NEW-02
// （realm 非切换分支硬失败路径）。节点 1 的 KernelApply 回执超时
// （确认待定警告已攒下），节点 2 的 KernelApply 硬失败时，回执错
// 误里须同时含确认待定警告，与 gost 分支先并入警告再判 err 同口径。
func TestEFR6P3TunnelUpdateRealmHardFailKeepsWarnings(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: "drop", 2: "hard"})
	fwd := seedEFRealmForward(t, a, 0, 0)
	shortenKernelApplyTimeouts(t)

	// 入口集 {1} -> {1,2}：节点 2 随入口端口同步拿到 realm 端点，
	// syncRealmNodes 按节点顺序先攒节点 1 的确认待定警告、再在
	// 节点 2 遇硬失败返回。
	code, msg, _, body := tunnelUpdateRawReceipt(t, a.h, map[string]interface{}{
		"id":     fwd.TunnelID,
		"engine": "realm",
		"inNodeId": []map[string]interface{}{
			{"nodeId": 1, "protocol": "tls"},
			{"nodeId": 2, "protocol": "tls"},
		},
	})
	if code == 0 {
		t.Fatalf("realm sync with a hard node failure must fail, got code 0 (body=%s)", body)
	}
	if !strings.Contains(msg, "realm 下发失败") {
		t.Fatalf("realm hard-failure receipt must say the realm push failed, got msg=%q (body=%s)", msg, body)
	}
	if !strings.Contains(msg, "正在确认") {
		t.Fatalf("realm hard-failure receipt must still carry the pending-confirmation warning, got msg=%q (body=%s)", msg, body)
	}
}

// TestEFR6P3TunnelUpdateEngineSwitchToRealmWarnsIneffectiveLimits ——
// EF-R6-NEW-03（切换分支）。带 MaxConn 的隧道切到 realm 时，限速与
// 连接数限制在 realm 下不生效，回执须以警告提示，不得悄悄报“已保存”。
func TestEFR6P3TunnelUpdateEngineSwitchToRealmWarnsIneffectiveLimits(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "ack")
	fwd := seedR19F03Forward(t, a, 7, 0)

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "realm 引擎不支持限速和连接数限制，这些设置不生效") {
		t.Fatalf("switching a limited tunnel to realm must warn that the limits do not apply, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR6P3TunnelUpdateRealmKeepsIneffectiveLimitWarning ——
// EF-R6-NEW-03（realm 非切换分支）。已是 realm 的隧道带 MaxConn
// 改动时，同样须提示限速与连接数限制不生效。
func TestEFR6P3TunnelUpdateRealmKeepsIneffectiveLimitWarning(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "ack")
	fwd := seedEFRealmForward(t, a, 7, 0)

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "realm 引擎不支持限速和连接数限制，这些设置不生效") {
		t.Fatalf("realm tunnel update with limits must warn that the limits do not apply, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR6P3TunnelUpdateEngineSwitchToRealmNoLimitsNoWarning ——
// EF-R6-NEW-03 反向守卫。无限速、无连接数限制的隧道切到 realm 时
// 不得误报限速失效。
func TestEFR6P3TunnelUpdateEngineSwitchToRealmNoLimitsNoWarning(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "ack")
	fwd := seedR19F03Forward(t, a, 0, 0)

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if strings.Contains(joined, "不支持限速") {
		t.Fatalf("switching an unlimited tunnel to realm must not warn about limits, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR6P3SwitchTunnelEngineRealmToGostConfirmPendingWarns ——
// EF-R6-NEW-04（直调 switchTunnelEngine，realm→gost）。隧道原先是
// realm、内核行已存在时：DB 引擎已切 gost 令 ListRealmForwardsByNode
// 渲染零端点，但 ensureRealmKernel 仍返回既有行，syncRealmNodes
// 照常下发空配置；KernelApply 回执超时 → warnings 须含确认待定。
// 本测试捕获 warnings 返回值钉住 switchTunnelEngine 的 fromRealm
// 分支（realm→gost）内 syncRealmNodes 调用点的警告通道——此前
// 全部直调测试都以 `_` 丢弃了它。
func TestEFR6P3SwitchTunnelEngineRealmToGostConfirmPendingWarns(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "drop")
	fwd := seedEFRealmForward(t, a, 0, 0)
	shortenKernelApplyTimeouts(t)
	// 先走一次 realm 同步落下内核行（端点非空、create=true），
	// 随后把 DB 引擎切到 gost，复现 tunnelUpdate 先切库再调
	// switchTunnelEngine 的顺序。
	if warnings, _, err := a.h.syncRealmNodes([]int64{1}, nil); err != nil {
		t.Fatalf("setup realm sync: %v", err)
	} else if joined := strings.Join(warnings, "\n"); !strings.Contains(joined, "正在确认") {
		t.Fatalf("setup realm sync must produce the pending-confirmation warning, got warnings=%v", warnings)
	}
	if err := a.h.repo.DB().Exec(`UPDATE tunnel SET engine = 'gost' WHERE id = ?`, fwd.TunnelID).Error; err != nil {
		t.Fatalf("mark tunnel gost: %v", err)
	}

	skipped, warnings, err := a.h.switchTunnelEngine(fwd.TunnelID, true, []int64{1}, []int64{1})
	if err != nil {
		t.Fatalf("switchTunnelEngine(realm->gost) = %v, want nil error with a pending-confirmation warning", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("switchTunnelEngine(realm->gost) skipped = %v, want none (confirm-pending is not a skip)", skipped)
	}
	if joined := strings.Join(warnings, "\n"); !strings.Contains(joined, "正在确认") {
		t.Fatalf("switchTunnelEngine(realm->gost) warnings must carry the pending-confirmation warning, got warnings=%v", warnings)
	}
}

// TestEFR6P3SwitchTunnelEngineGostToRealmConfirmPendingWarns ——
// EF-R6-NEW-04（直调 switchTunnelEngine，gost→realm）。gost→realm
// 分支的 syncRealmNodes 调用点的确认待定警告此前只有 tunnelUpdate 级测试覆盖；本测试直调并
// 捕获 warnings 返回值，与 realm→gost 方向成对钉住。
func TestEFR6P3SwitchTunnelEngineGostToRealmConfirmPendingWarns(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "drop")
	fwd := seedR19F03Forward(t, a, 0, 0)
	shortenKernelApplyTimeouts(t)
	// 直调须先把 DB 引擎切到 realm，复现 tunnelUpdate 先切库再调
	// switchTunnelEngine 的顺序：否则 ListRealmForwardsByNode 按
	// engine='realm' 过滤出零端点、ensureRealmKernel(create=false)
	// 又无既有行，syncRealmNodes 根本不会下发 KernelApply（这正是
	// R5 注释“直调两方向都可能下发”需要的前提）。
	if err := a.h.repo.DB().Exec(`UPDATE tunnel SET engine = 'realm' WHERE id = ?`, fwd.TunnelID).Error; err != nil {
		t.Fatalf("mark tunnel realm: %v", err)
	}

	skipped, warnings, err := a.h.switchTunnelEngine(fwd.TunnelID, false, []int64{1}, []int64{1})
	if err != nil {
		t.Fatalf("switchTunnelEngine(gost->realm) = %v, want nil error with a pending-confirmation warning", err)
	}
	if len(skipped) != 0 {
		t.Fatalf("switchTunnelEngine(gost->realm) skipped = %v, want none (confirm-pending is not a skip)", skipped)
	}
	if joined := strings.Join(warnings, "\n"); !strings.Contains(joined, "正在确认") {
		t.Fatalf("switchTunnelEngine(gost->realm) warnings must carry the pending-confirmation warning, got warnings=%v", warnings)
	}
}

// TestEFR6P3TunnelUpdateEngineSwitchRealmToGostConfirmPendingWarns ——
// EF-R6-NEW-04（tunnelUpdate 级，realm→gost）。第一次 realm 更新
// 落下内核行，第二次切到 gost 时 DB 已是 gost、端点为零但内核行
// 仍在：fromRealm 分支（realm→gost）内 syncRealmNodes 调用点的
// 确认待定警告须经切换分支进回执，不得只说“已保存”。
func TestEFR6P3TunnelUpdateEngineSwitchRealmToGostConfirmPendingWarns(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "drop")
	fwd := seedEFRealmForward(t, a, 0, 0)
	shortenKernelApplyTimeouts(t)

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "realm",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	if joined := msg + "\n" + strings.Join(warnings, "\n"); !strings.Contains(joined, "正在确认") {
		t.Fatalf("setup realm tunnelUpdate must carry the pending-confirmation warning, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}

	msg, warnings, body = tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "gost",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "正在确认") {
		t.Fatalf("realm->gost engine-switch receipt must carry the pending-confirmation warning, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}
