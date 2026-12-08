package handler

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
)

// EF 2.1.42 第八轮复审核查项跟进（R8 未验项：syncRealmNodes 在删除类
// 函数的调用点丢弃 warnings 返回值）：
//   - deleteForwardServicesOnNodeBatchWithTimeout /
//     deleteNodeByIDAfterGuardsOutcome / deleteTunnelByIDWithOutcome
//     三处：warnings 丢弃无用户可见影响（重连按 DB 重渲染自收敛、
//     删除漏斗的既定口径是日志点名而非进回执），本轮维持现状。
//   - forwardForceDelete 的 realm 分支：离线节点上被删转发仍在服务、
//     直至重连重渲染，回执却是裸 OKEmpty——与本函数既有的 C1-01
//     「节点侧清理被跳过/失败时回执必须带警告」合同相撞（gost/nft
//     分支离线时均已置 cleanupSkipped 进警告）。本测试钉住：realm
//     离线跳过须并入 cleanupSkipped，走既有 C1-01 警告通道；确认待定
//     不是跳过，不并入。

// TestEFR8P3ForwardForceDeleteRealmOfflineSkipWarns ——
// realm 隧道 + 入口节点离线：强制删除转发后，回执须是 code 0 +
// “清理未确认”警告，不得是裸 OKEmpty。
func TestEFR8P3ForwardForceDeleteRealmOfflineSkipWarns(t *testing.T) {
	a := newOfflineRedeployAgent(t)
	fwd := seedEFRealmForward(t, a, 0, 0)
	// 内核行须先存在：删库后 syncRealmNodes 渲染零端点，
	// ensureRealmKernel(nodeID, false) 只在有既有行时才返回行、
	// 继而下发 KernelApply、离线失败记入跳过集；无行时直接跳过、
	// 本测试要的警告根本不会产生（同 R6 NEW-04 的机理）。
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}

	res := httptest.NewRecorder()
	a.h.forwardForceDelete(res, newAuthenticatedJSONRequest(t, map[string]any{"id": fwd.ID}))
	var env struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode force-delete response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("force-delete must succeed (code 0), got code=%d msg=%q (body=%s)", env.Code, env.Msg, res.Body.String())
	}
	if !strings.Contains(env.Warning, "清理未确认") {
		t.Fatalf("realm offline skip must warn that node-side cleanup is unconfirmed, got warning=%q (body=%s)", env.Warning, res.Body.String())
	}
	// DB 行已删：警告不影响删除本身落库。
	if fr, _ := a.h.repo.GetForwardRecord(fwd.ID); fr != nil {
		t.Fatalf("forward row must be deleted, got %+v", fr)
	}
}

// TestEFR8P3ForwardForceDeleteRealmOnlineNodeNoWarning —— 反向守卫：
// 节点在线、KernelApply 正常回执时，强制删除仍是裸 OK，不得误报
// “清理未确认”警告。
func TestEFR8P3ForwardForceDeleteRealmOnlineNodeNoWarning(t *testing.T) {
	a := newKernelApplyScriptedAgent(t, map[int64]string{1: ""})
	fwd := seedEFRealmForward(t, a, 0, 0)
	if _, err := a.h.ensureRealmKernel(1, true); err != nil {
		t.Fatalf("setup realm kernel row: %v", err)
	}

	res := httptest.NewRecorder()
	a.h.forwardForceDelete(res, newAuthenticatedJSONRequest(t, map[string]any{"id": fwd.ID}))
	var env struct {
		Code    int    `json:"code"`
		Msg     string `json:"msg"`
		Warning string `json:"warning"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode force-delete response: %v (%s)", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("force-delete must succeed (code 0), got code=%d msg=%q (body=%s)", env.Code, env.Msg, res.Body.String())
	}
	if env.Warning != "" {
		t.Fatalf("online realm node must not warn, got warning=%q (body=%s)", env.Warning, res.Body.String())
	}
}
