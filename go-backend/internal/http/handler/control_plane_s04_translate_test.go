package handler

import (
	"errors"
	"strings"
	"testing"
)

// EF-N3：nodeOfflineError 进用户回执前必须转译成人话——节点名、不含
// 内部编号 S-04、不含裸数据库 ID，并说明记录已保留与后续动作。
// 转译只发生在回执点：nodeOfflineError.Error() 本身与类型判定
// (IsNodeOfflineError) 不动；转译后的值是终端文案，不得再流入类型判定。
func TestEFN3TranslateNodeOfflineError(t *testing.T) {
	h, r := setupUpgradeVerifyHandler(t)
	insertUpgradeVerifyNode(t, r, 7, "hk-node", "2.1.39")
	insertUpgradeVerifyNode(t, r, 8, "jp-node", "2.1.39")

	offErr := &nodeOfflineError{nodeIDs: []int64{7, 8}}

	// 原定义不动：内部文仍含 S-04 与裸 ID（日志/类型判定用）。
	if got := offErr.Error(); !strings.Contains(got, "S-04") || !strings.Contains(got, "[7 8]") {
		t.Fatalf("nodeOfflineError.Error() changed: %q", got)
	}

	cases := []struct {
		action nodeOfflineAction
		want   []string
	}{
		{nodeOfflineDelete, []string{"hk-node", "jp-node", "转发记录已保留", "仍在运行", "请重新删除", "强制删除"}},
		{nodeOfflinePause, []string{"hk-node", "jp-node", "转发未暂停", "仍在运行", "请重试"}},
		{nodeOfflineResume, []string{"hk-node", "jp-node", "转发未恢复", "仍处于暂停", "请重试"}},
	}
	for _, tc := range cases {
		got := h.translateNodeOfflineError(offErr, tc.action).Error()
		if strings.Contains(got, "S-04") {
			t.Errorf("action %d: translated text still carries S-04: %q", tc.action, got)
		}
		if strings.Contains(got, "[7 8]") || strings.Contains(got, " 7 ") {
			t.Errorf("action %d: translated text still carries bare IDs: %q", tc.action, got)
		}
		for _, want := range tc.want {
			if !strings.Contains(got, want) {
				t.Errorf("action %d: translated text %q missing %q", tc.action, got, want)
			}
		}
		// 转译值是终端文案：不再被认作 nodeOfflineError。
		if IsNodeOfflineError(h.translateNodeOfflineError(offErr, tc.action)) {
			t.Errorf("action %d: translated error must not classify as nodeOfflineError", tc.action)
		}
	}

	// 查无此节点时 nodeLabel 回退为「节点 <id>」，仍不吐裸 [id] 列表。
	got := h.translateNodeOfflineError(&nodeOfflineError{nodeIDs: []int64{99}}, nodeOfflineDelete).Error()
	if !strings.Contains(got, "节点 99") || strings.Contains(got, "[99]") || strings.Contains(got, "S-04") {
		t.Fatalf("unknown-node fallback wrong: %q", got)
	}

	// 非离线错误原样通过。
	if got := h.translateNodeOfflineError(errors.New("boom"), nodeOfflineDelete).Error(); got != "boom" {
		t.Fatalf("non-offline error must pass through unchanged, got %q", got)
	}
}
