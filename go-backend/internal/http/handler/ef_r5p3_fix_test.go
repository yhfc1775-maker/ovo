package handler

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
	"go-backend/internal/ws"
)

// EF 2.1.42 第五轮复审修复（EF-R5-NEW-01/02）：
//   - NEW-01：nft 暂停/恢复离线时回执是 SSH 原文——三处 nft 分支
//     （单条暂停、单条恢复、批量 nft 组）须与 gost/realm 分支同口径，
//     不可达错误转译成人话，非不可达错误仍原样硬返。
//   - NEW-02：引擎切换分支丢弃非跳过警告——switchTunnelEngine 须
//     回传 warnings，tunnelUpdate 引擎切换分支无条件并入回执。

// TestEFR5P3ForwardPauseNftOfflineWording —— EF-R5-NEW-01（单条暂停）。
// nft 节点离线时点暂停：回执须是“转发未暂停、仍在运行；节点重连后
// 请重试”的人话，不得含 SSH 原文。
func TestEFR5P3ForwardPauseNftOfflineWording(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	forward := seedNftForwardForDelete(t, h, fixture)
	h.nftablesManager = newSerializedNftManager(&fakeNftablesManager{reconcileErr: errFakeSSHDown})

	req := newAuthenticatedJSONRequest(t, map[string]any{"id": forward.ID})
	res := httptest.NewRecorder()
	h.forwardPause(res, req)

	code, msg := decodePendingEnvelopeCode(t, res)
	if code == 0 {
		t.Fatalf("pause on an offline nft node must fail, got code 0 (body=%s)", res.Body.String())
	}
	if !strings.Contains(msg, "转发未暂停、仍在运行；节点重连后请重试") {
		t.Fatalf("nft pause offline receipt must say the forward was not paused and to retry after reconnect, got msg=%q", msg)
	}
	if strings.Contains(msg, "unable to connect") || strings.Contains(msg, "ssh:") {
		t.Fatalf("nft pause offline receipt must not leak raw SSH text, got msg=%q", msg)
	}
	// DB 状态本身正确：数据面失败则 DB 不前进，仍 active。
	fr, _ := h.repo.GetForwardRecord(forward.ID)
	if fr == nil || fr.Status != model.ForwardStatusActive {
		t.Fatalf("DB must stay active on offline nft pause, got %+v", fr)
	}
}

// TestEFR5P3ForwardResumeNftOfflineWordingByStatus —— EF-R5-NEW-01
// （单条恢复，按 status 分两句，与 gost/realm 分支 EF-R4-NEW-08
// 同口径）。已暂停的转发须含“仍处于暂停”，从未暂停的不得谎称暂停；
// 两句都不得含 SSH 原文。
func TestEFR5P3ForwardResumeNftOfflineWordingByStatus(t *testing.T) {
	resumeMsg := func(t *testing.T, paused bool) string {
		t.Helper()
		fixture := setupNftablesHandler(t)
		h := fixture.handler
		forward := seedNftForwardForDelete(t, h, fixture)
		manager := h.nftablesManager.Unwrap().(*fakeNftablesManager)
		if paused {
			pauseReq := newAuthenticatedJSONRequest(t, map[string]any{"id": forward.ID})
			h.forwardPause(httptest.NewRecorder(), pauseReq)
			if fr, _ := h.repo.GetForwardRecord(forward.ID); fr == nil || fr.Status != model.ForwardStatusPaused {
				t.Fatalf("setup: forward must be paused before resume, got %+v", fr)
			}
		}
		manager.reconcileErr = errFakeSSHDown
		res := httptest.NewRecorder()
		h.forwardResume(res, newAuthenticatedJSONRequest(t, map[string]any{"id": forward.ID}))
		code, msg := decodePendingEnvelopeCode(t, res)
		if code == 0 {
			t.Fatalf("resume on an offline nft node must fail, got code 0 (body=%s)", res.Body.String())
		}
		return msg
	}
	if msg := resumeMsg(t, true); !strings.Contains(msg, "转发未恢复、仍处于暂停；节点重连后请重试") {
		t.Fatalf("nft resume offline receipt for a paused forward must say it stays paused, got msg=%q", msg)
	} else if strings.Contains(msg, "unable to connect") || strings.Contains(msg, "ssh:") {
		t.Fatalf("nft resume offline receipt must not leak raw SSH text, got msg=%q", msg)
	}
	if msg := resumeMsg(t, false); strings.Contains(msg, "暂停") {
		t.Fatalf("nft resume offline receipt for a never-paused forward must not claim it is paused, got msg=%q", msg)
	} else if !strings.Contains(msg, "转发未恢复；节点重连后请重试") {
		t.Fatalf("nft resume offline receipt for a never-paused forward must say it was not restored, got msg=%q", msg)
	} else if strings.Contains(msg, "unable to connect") || strings.Contains(msg, "ssh:") {
		t.Fatalf("nft resume offline receipt must not leak raw SSH text, got msg=%q", msg)
	}
}

// batchNftPauseResumeReason runs forwardBatchPause/forwardBatchResume on
// one nft forward with the fake manager down and returns the single
// failure reason.
func batchNftPauseResumeReason(t *testing.T, action string, paused bool) string {
	t.Helper()
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	forward := seedNftForwardForDelete(t, h, fixture)
	manager := h.nftablesManager.Unwrap().(*fakeNftablesManager)
	if paused {
		pauseReq := newAuthenticatedJSONRequest(t, map[string]any{"id": forward.ID})
		h.forwardPause(httptest.NewRecorder(), pauseReq)
	}
	manager.reconcileErr = errFakeSSHDown
	res := httptest.NewRecorder()
	payload := map[string]interface{}{"ids": []int64{forward.ID}}
	if action == "pause" {
		h.forwardBatchPause(res, newAuthenticatedJSONRequest(t, payload))
	} else {
		h.forwardBatchResume(res, newAuthenticatedJSONRequest(t, payload))
	}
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
		t.Fatalf("decode batch %s response: %v (%s)", action, err, res.Body.String())
	}
	if env.Data.FailCount != 1 || len(env.Data.Failures) != 1 {
		t.Fatalf("batch %s on an offline nft node must fail exactly once, got %+v (body=%s)", action, env.Data, res.Body.String())
	}
	return env.Data.Failures[0].Reason
}

// TestEFR5P3ForwardBatchNftOfflineWording —— EF-R5-NEW-01（批量 nft
// 组）。批量暂停/恢复离线时，每条失败原因同样须是人话，不得含 SSH 原文；
// 恢复仍按 status 分两句。
func TestEFR5P3ForwardBatchNftOfflineWording(t *testing.T) {
	if reason := batchNftPauseResumeReason(t, "pause", false); !strings.Contains(reason, "转发未暂停、仍在运行；节点重连后请重试") {
		t.Fatalf("batch nft pause offline reason must say the forward was not paused, got reason=%q", reason)
	} else if strings.Contains(reason, "unable to connect") || strings.Contains(reason, "ssh:") {
		t.Fatalf("batch nft pause offline reason must not leak raw SSH text, got reason=%q", reason)
	}
	if reason := batchNftPauseResumeReason(t, "resume", true); !strings.Contains(reason, "转发未恢复、仍处于暂停；节点重连后请重试") {
		t.Fatalf("batch nft resume offline reason for a paused forward must say it stays paused, got reason=%q", reason)
	} else if strings.Contains(reason, "unable to connect") || strings.Contains(reason, "ssh:") {
		t.Fatalf("batch nft resume offline reason must not leak raw SSH text, got reason=%q", reason)
	}
	if reason := batchNftPauseResumeReason(t, "resume", false); strings.Contains(reason, "暂停") {
		t.Fatalf("batch nft resume offline reason for a never-paused forward must not claim it is paused, got reason=%q", reason)
	} else if !strings.Contains(reason, "转发未恢复；节点重连后请重试") {
		t.Fatalf("batch nft resume offline reason for a never-paused forward must say it was not restored, got reason=%q", reason)
	} else if strings.Contains(reason, "unable to connect") || strings.Contains(reason, "ssh:") {
		t.Fatalf("batch nft resume offline reason must not leak raw SSH text, got reason=%q", reason)
	}
}

// TestEFR5P3ForwardPauseNftHardErrorStaysRaw —— EF-R5-NEW-01 反向守卫。
// 非不可达错误（节点在线但 nft 规则本身非法）仍原样硬返，不得谎报成离线。
func TestEFR5P3ForwardPauseNftHardErrorStaysRaw(t *testing.T) {
	fixture := setupNftablesHandler(t)
	h := fixture.handler
	forward := seedNftForwardForDelete(t, h, fixture)
	h.nftablesManager = newSerializedNftManager(&fakeNftablesManager{reconcileErr: errors.New("nft: rule validation failed: bad port")})

	req := newAuthenticatedJSONRequest(t, map[string]any{"id": forward.ID})
	res := httptest.NewRecorder()
	h.forwardPause(res, req)

	code, msg := decodePendingEnvelopeCode(t, res)
	if code == 0 {
		t.Fatalf("pause with a hard nft error must fail, got code 0 (body=%s)", res.Body.String())
	}
	if !strings.Contains(msg, "rule validation failed") {
		t.Fatalf("non-unreachable nft error must pass through verbatim, got msg=%q", msg)
	}
	if strings.Contains(msg, "节点离线") {
		t.Fatalf("a hard nft error must not be misreported as offline, got msg=%q", msg)
	}
}

// TestEFR5P3TunnelUpdateEngineSwitchRealmConfirmPendingWarns ——
// EF-R5-NEW-02（gost→realm 切换，确认待定警告）。KernelApply 回执
// 超时（命令已发出、正在确认生效状态）时，切换回执须含该警告，
// 不得只说“已保存”。
//
// 方向说明：本用例走 gost→realm——tunnelUpdate 在调
// switchTunnelEngine 之前已把 DB 引擎切到新值，进切换时隧道已是
// realm，realm 下发真实发生，确认待定警告由此产生。
//
// 勘误（EF-R6-NEW-04）：R5 曾称 realm→gost 方向“渲染零端点，
// syncRealmNodes 根本不会下发 KernelApply，也就无确认待定可报”
// ——后半句不准确。零端点时 ensureRealmKernel(nodeID, false) 只在
// 无 realm 内核行时返回 nil；隧道原先是 realm、内核行已存在时仍
// 返回既有行，syncRealmNodes 照常下发空配置，回执超时同样产生
// 确认待定警告（switchTunnelEngine 的 fromRealm 分支内、即 realm→gost
// 方向的 syncRealmNodes 调用点）。即确认待定不是 gost→realm 方向
// 独有，两个方向均由 ef_r6p3_fix_test.go 的直调测试钉住（直调时
// 须先把 DB 引擎切到新值，复现 tunnelUpdate 先切库的顺序，否则
// 两方向都渲染不到端点）。本用例覆盖 tunnelUpdate 可达的
// switchTunnelEngine gost→realm 分支的 syncRealmNodes 调用点。
func TestEFR5P3TunnelUpdateEngineSwitchRealmConfirmPendingWarns(t *testing.T) {
	a := newKernelApplySelectiveAgent(t, "drop")
	fwd := seedR19F03Forward(t, a, 0, 0)
	// 回执超时预算收短：KernelApply 本是 20s/5m，单测不等墙钟
	// （与 TestEFR4P3TunnelUpdateRealmConfirmPendingWarns 同口径）。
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
		t.Fatalf("engine-switch receipt must carry the pending-confirmation warning, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}

// TestEFR5P3TunnelUpdateEngineSwitchLimiterWarningSurvives ——
// EF-R5-NEW-02（realm→gost 切换，限速下发失败警告）。切换中 gost
// 侧连接限制器下发失败（非跳过、服务本身已落地）时，回执须含该警告。
func TestEFR5P3TunnelUpdateEngineSwitchLimiterWarningSurvives(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 7, 0)
	// 连接限制器腿报真实失败（警告、不跳过），其余命令成功。
	a.h.nodeCommandSender = func(nodeID int64, commandType string, data interface{}, _, _ bool) (ws.CommandResult, error) {
		if commandType == "AddCLimiters" {
			return ws.CommandResult{}, errors.New("agent rejected limiter config")
		}
		return ws.CommandResult{}, nil
	}

	msg, warnings, body := tunnelUpdateReceipt(t, a.h, map[string]interface{}{
		"id":       fwd.TunnelID,
		"engine":   "gost",
		"inNodeId": []map[string]interface{}{{"nodeId": 1, "protocol": "tls"}},
	})
	// 本轮排期的 30 秒重试定时器在单测内无须再跑，清掉。
	a.h.clearNodeLocalRuntimeRetry(1)
	joined := msg + "\n" + strings.Join(warnings, "\n")
	if !strings.Contains(joined, "连接限制器下发失败") {
		t.Fatalf("engine-switch receipt must carry the limiter warning, got msg=%q warnings=%v (body=%s)", msg, warnings, body)
	}
}
