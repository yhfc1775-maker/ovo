package handler

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/ws"
)

// EF-NEW-12 契约测试：文案子串匹配族（EF-a lane 9 处）的定型文案
// 与类型化判型。改动点：
//   - mutations.go tunnelDiagnose "不完整" -> errors.Is(errTunnelConfigIncomplete)
//   - tunnel_delete_resolution.go 批量预览 "不存在" -> errors.Is(errTunnelNotFound)
//   - tunnel_delete_resolution.go replace 目标四支 -> 哨兵 errors.Is
//   - upgrade.go containerFormRejectionMessage -> agent 明确拒绝 +
//     单一共享前缀 + 调用方 kind（见 upgrade_container_reject_test.go）
//   - upgrade.go isRetryableError -> 复用 control_plane.go 共享判型
//
// 哨兵 Error() 文本被钉死：用户可见回执文案一改，测试即失败——
// 文案是契约的一部分，改文案必须同步改测试，而不是悄悄改行为。

func TestEFNEW12SentinelMessagesPinned(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"tunnel not found", errTunnelNotFound, "隧道不存在"},
		{"tunnel config incomplete", errTunnelConfigIncomplete, "隧道配置不完整"},
		{"delete target same", errTunnelDeleteTargetSame, "目标隧道不能与当前隧道相同"},
		{"delete target not found", errTunnelDeleteTargetNotFound, "目标隧道不存在"},
		{"delete target disabled", errTunnelDeleteTargetDisabled, "目标隧道已禁用"},
		{"template deleted", errTemplateDeleted, "模板已被删除"},
		{"container form marker", errors.New(containerFormRejectionMarker), "容器形态节点无法通过面板"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.err.Error(); got != tc.want {
				t.Fatalf("sentinel message = %q, want %q (user-visible copy is contract; change the test together with the copy)", got, tc.want)
			}
		})
	}
	// 共享前缀须同时是两条 agent 收据的开头（go-gost
	// websocket_reporter.go handleUpgradeAgent / handleRollbackAgent）。
	for _, receipt := range []string{
		"容器形态节点无法通过面板升级：请在面板的节点安装弹窗重新获取 Docker/Compose 安装命令并在节点上重跑，即可完成升级",
		"容器形态节点无法通过面板回退：请在面板的节点安装弹窗重新获取目标版本的 Docker/Compose 安装命令并在节点上重跑",
	} {
		if !strings.HasPrefix(receipt, containerFormRejectionMarker) {
			t.Fatalf("agent receipt %q must start with marker %q", receipt, containerFormRejectionMarker)
		}
	}
}

// seedBareTunnelEFNEW12 建一条无任何链路行的隧道（配置不完整态）。
func seedBareTunnelEFNEW12(t *testing.T, h *Handler, name string) int64 {
	t.Helper()
	now := time.Now().UnixMilli()
	tx := h.repo.BeginTx()
	if tx == nil || tx.Error != nil {
		t.Fatalf("begin tx: %v", tx.Error)
	}
	tunnelID, err := h.repo.CreateTunnelTx(tx, name, 1, 1, 1, now, 1, nil, 1, "", "", 0)
	if err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("create tunnel: %v", err)
	}
	if err := tx.Commit().Error; err != nil {
		_ = tx.Rollback().Error
		t.Fatalf("commit tx: %v", err)
	}
	return tunnelID
}

func disableTunnelEFNEW12(t *testing.T, h *Handler, tunnelID int64) {
	t.Helper()
	if err := h.repo.DB().Exec("UPDATE tunnel SET status=0 WHERE id=?", tunnelID).Error; err != nil {
		t.Fatalf("disable tunnel: %v", err)
	}
}

func TestEFNEW12TunnelNotFoundIsTyped(t *testing.T) {
	h := setupHandlerTestRepo(t)
	if _, err := h.getTunnelRecord(999999); !errors.Is(err, errTunnelNotFound) {
		t.Fatalf("getTunnelRecord(missing) err = %v, want errors.Is errTunnelNotFound", err)
	}
	if _, err := h.getTunnelRecordRaw(999999); !errors.Is(err, errTunnelNotFound) {
		t.Fatalf("getTunnelRecordRaw(missing) err = %v, want errors.Is errTunnelNotFound", err)
	}
	if _, err := h.buildTunnelDeletePreview(999999); !errors.Is(err, errTunnelNotFound) {
		t.Fatalf("buildTunnelDeletePreview(missing) err = %v, want errors.Is errTunnelNotFound", err)
	}
	// 包一层 %w 仍须判型（T-001 补偿刷新包装同形）。
	if wrapped := fmt.Errorf("outer: %w", errTunnelNotFound); !errors.Is(wrapped, errTunnelNotFound) {
		t.Fatalf("wrapped errTunnelNotFound must satisfy errors.Is")
	}
}

func TestEFNEW12TunnelConfigIncompleteIsTyped(t *testing.T) {
	h := setupHandlerTestRepo(t)
	id := seedBareTunnelEFNEW12(t, h, "ef-new12-bare")
	if _, _, _, err := h.prepareTunnelDiagnosis(id); !errors.Is(err, errTunnelConfigIncomplete) {
		t.Fatalf("prepareTunnelDiagnosis(bare tunnel) err = %v, want errors.Is errTunnelConfigIncomplete", err)
	}
}

func TestEFNEW12TunnelDiagnoseIncomplete(t *testing.T) {
	h := setupHandlerTestRepo(t)
	id := seedBareTunnelEFNEW12(t, h, "ef-new12-diagnose")
	body, _ := json.Marshal(map[string]interface{}{"tunnelId": id})
	req := httptest.NewRequest("POST", "/tunnel/diagnose", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.tunnelDiagnose(rec, req)
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	if env.Code != -1 || env.Msg != "隧道配置不完整" {
		t.Fatalf("tunnelDiagnose(bare tunnel) = code %d msg %q, want code -1 msg %q", env.Code, env.Msg, "隧道配置不完整")
	}
}

func TestEFNEW12TunnelDeleteWithForwardsTargetErrors(t *testing.T) {
	h := setupHandlerTestRepo(t)
	src := seedBareTunnelEFNEW12(t, h, "ef-new12-src")
	target := seedBareTunnelEFNEW12(t, h, "ef-new12-target")
	disabled := seedBareTunnelEFNEW12(t, h, "ef-new12-disabled")
	disableTunnelEFNEW12(t, h, disabled)

	call := func(t *testing.T, id, targetID int64) (int, string) {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{"id": id, "action": "replace", "targetTunnelId": targetID})
		req := adminRequest(t, "POST", "/tunnel/delete-with-forwards", body)
		rec := httptest.NewRecorder()
		h.tunnelDeleteWithForwards(rec, req)
		var env struct {
			Code int    `json:"code"`
			Msg  string `json:"msg"`
		}
		if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		return env.Code, env.Msg
	}

	// :201 目标与当前隧道相同。
	if code, msg := call(t, src, src); code != -1 || msg != "目标隧道不能与当前隧道相同" {
		t.Fatalf("same target = code %d msg %q, want -1 %q", code, msg, "目标隧道不能与当前隧道相同")
	}
	// :205 目标隧道不存在。
	if code, msg := call(t, src, 999999); code != -1 || msg != "目标隧道不存在" {
		t.Fatalf("missing target = code %d msg %q, want -1 %q", code, msg, "目标隧道不存在")
	}
	// :209 目标隧道已禁用。
	if code, msg := call(t, src, disabled); code != -1 || msg != "目标隧道已禁用" {
		t.Fatalf("disabled target = code %d msg %q, want -1 %q", code, msg, "目标隧道已禁用")
	}
	// :213 源隧道不存在。
	if code, msg := call(t, 999999, target); code != -1 || msg != "隧道不存在" {
		t.Fatalf("missing source = code %d msg %q, want -1 %q", code, msg, "隧道不存在")
	}
}

func TestEFNEW12TunnelDeleteTargetValidationTyped(t *testing.T) {
	h := setupHandlerTestRepo(t)
	src := seedBareTunnelEFNEW12(t, h, "ef-new12-val-src")
	disabled := seedBareTunnelEFNEW12(t, h, "ef-new12-val-disabled")
	disableTunnelEFNEW12(t, h, disabled)

	if err := validateTunnelDeleteReplaceTarget(src, src); !errors.Is(err, errTunnelDeleteTargetSame) {
		t.Fatalf("same target err = %v, want errors.Is errTunnelDeleteTargetSame", err)
	}
	if err := h.validateTunnelDeleteReplaceTargetFull(src, 999999); !errors.Is(err, errTunnelDeleteTargetNotFound) {
		t.Fatalf("missing target err = %v, want errors.Is errTunnelDeleteTargetNotFound", err)
	}
	if err := h.validateTunnelDeleteReplaceTargetFull(src, disabled); !errors.Is(err, errTunnelDeleteTargetDisabled) {
		t.Fatalf("disabled target err = %v, want errors.Is errTunnelDeleteTargetDisabled", err)
	}
	// 目标为空仍走既有 errInvalidTunnelDeleteTarget（== 判型）。
	if err := h.validateTunnelDeleteReplaceTargetFull(src, 0); err != errInvalidTunnelDeleteTarget {
		t.Fatalf("empty target err = %v, want errInvalidTunnelDeleteTarget", err)
	}
}

func TestEFNEW12BatchDeletePreviewMissingTunnel(t *testing.T) {
	h := setupHandlerTestRepo(t)
	body, _ := json.Marshal(map[string]interface{}{"ids": []int64{999999}})
	req := httptest.NewRequest("POST", "/tunnel/batch-delete-preview", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.tunnelBatchDeletePreview(rec, req)
	var env struct {
		Code int                          `json:"code"`
		Data tunnelBatchDeletePreviewData `json:"data"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&env); err != nil {
		t.Fatalf("decode envelope: %v", err)
	}
	// 批量预览逐条收集失败、不整批失败；不存在的 id 挂 failures。
	if env.Code != 0 {
		t.Fatalf("batch preview code = %d, want 0", env.Code)
	}
	if len(env.Data.Failures) != 1 {
		t.Fatalf("batch preview failures = %d, want 1", len(env.Data.Failures))
	}
}

func TestEFNEW12IsRetryableError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil is not retryable", nil, false},
		{"typed tunnel not found is terminal", errTunnelNotFound, false},
		{"wrapped typed tunnel not found is terminal", fmt.Errorf("redeploy: %w", errTunnelNotFound), false},
		{"not found text is terminal", errors.New("service not found"), false},
		{"不存在 text is terminal", errors.New("隧道不存在"), false},
		{"already exists text is terminal", errors.New("service already exists"), false},
		{"已存在 text is terminal", errors.New("服务已存在"), false},
		// 与 control_plane.go 共享判型合并后的口径：无空格
		// "alreadyexists" 亦判终局（旧 isRetryableError 只认
		// 带空格的 "already exists"，见 upgrade.go 注释）。
		{"compact alreadyexists is terminal", errors.New("AlreadyExists"), false},
		{"timeout is retryable", errors.New("connection timeout"), true},
		{"connection lost is retryable", errors.New("connection reset by peer"), true},
		{"port in use is retryable", errors.New("address already in use"), true},
		{"agent rejection text without terminal marker is retryable", &ws.CommandRejectedError{Message: "agent 正在重启，请等待重连后再升级"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isRetryableError(tc.err); got != tc.want {
				t.Fatalf("isRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestEFNEW12SharedClassifiersAreSingleSource(t *testing.T) {
	// isRetryableError 不得再自写 "not found"/"already exists"
	// 文案：共享判型 isNotFoundError / isAlreadyExistsMessage
	// 是唯一分类口径（control_plane.go），本测试钉住委托关系——
	// 共享判型改口径时 isRetryableError 同步改。
	if !isNotFoundError(errors.New("x not found")) || !isAlreadyExistsMessage("x already exists") {
		t.Fatal("shared classifiers must recognise the terminal markers")
	}
	if isRetryableError(errors.New("x not found")) || isRetryableError(errors.New("x already exists")) {
		t.Fatal("isRetryableError must delegate terminal classification to the shared classifiers")
	}
	// response 包引用：本文件 decode 用 response.R 信封结构时
	// 以 response.ErrDefault 的 code 为准，不手写 -1 以外的码。
	if response.ErrDefault("x").Code != -1 {
		t.Fatal("ErrDefault code changed; contract tests assume -1")
	}
}
