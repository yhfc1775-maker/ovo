package handler

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"go-backend/internal/ws"
)

// AUDIT-R7 (R5R7-001): 限速 fail-open 回归测试。
// 节点离线时创建带限速的转发，旧行为是告警后继续（转发永久无速限），
// 修复后应直接失败（fail-closed）。
//
// EF-P3-01 废止了该 fail-closed 口径：限速腿离线改走与下发循环腿
// 同口径的 pending（记入类型化跳过集、30 秒重试/重连重推补下发），
// 硬失败文案"限速无法下发"不再由生产代码发出；端到端口径见
// TestEFR2OfflineLimiterLegIsPending（ef_r2_fix_test.go）。
// 本文件只保留 isNodeOfflineOrTimeoutError 的识别逻辑覆盖。
func TestLimiterOfflineFailClosed(t *testing.T) {
	// X-R4-NEW-02：离线判型走 WS 哨兵 errors.Is(err, ws.ErrNodeOffline)，
	// 不再扫 "节点不在线" 文案——哨兵字面一改，文案扫描会把离线误判
	// 成硬失败。旧字面文本（无哨兵）须明确判为非离线（负例）。
	offlineErrs := []error{
		ws.ErrNodeOffline,
		fmt.Errorf("下发失败: %w", ws.ErrNodeOffline),
		&testOfflineError{msg: "connection timeout"},
		&testOfflineError{msg: "等待节点响应超时"},
	}
	for _, err := range offlineErrs {
		if !isNodeOfflineOrTimeoutError(err) {
			t.Errorf("isNodeOfflineOrTimeoutError(%v) = false, want true", err)
		}
	}

	// 验证非离线错误不被误判。
	otherErrs := []error{
		&testOfflineError{msg: "some other error"},
		&testOfflineError{msg: "node offline"}, // 英文无 timeout 哨兵，不识别
		errors.New("节点不在线"),                    // X-R4-NEW-02 负例：旧字面文本、无哨兵，不再判离线
		errors.New("错误：节点不在线，请重试"),             // 同上
	}
	for _, err := range otherErrs {
		if isNodeOfflineOrTimeoutError(err) {
			t.Errorf("isNodeOfflineOrTimeoutError(%v) = true, want false (非离线错误不应误判)", err)
		}
	}
}

// testOfflineError 模拟离线错误。
type testOfflineError struct {
	msg string
}

func (e *testOfflineError) Error() string { return e.msg }

// EF-P3-01：限速腿离线不再发硬失败文案，改走离线跳过警告——
// 文案钉选见 TestEFR2OfflineLimiterLegIsPending（真实离线节点
// 端到端）。此处只钉警告文案仍含离线跳过 marker，不含旧硬失败文案。
func TestLimiterOfflineErrorMessage(t *testing.T) {
	// 模拟新口径的警告文案格式。
	nodeName := "测试节点"
	warning := "节点 " + nodeName + " " + offlineSkipWarningMarker
	if !strings.Contains(warning, "不在线") || !strings.Contains(warning, offlineSkipWarningMarker) {
		t.Errorf("警告文案应包含'不在线'与离线跳过标记，got: %s", warning)
	}
	if strings.Contains(warning, "限速无法下发") {
		t.Errorf("EF-P3-01 起限速腿离线不再发硬失败文案，got: %s", warning)
	}
}
