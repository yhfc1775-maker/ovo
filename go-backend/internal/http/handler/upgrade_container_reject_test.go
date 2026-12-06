package handler

import (
	"errors"
	"strings"
	"testing"

	"go-backend/internal/ws"
)

// D-02（P1）容器形态节点升级/回退被 agent 拒绝时，面板的 code -2
// 回执必须直接给出完整替代路径（含在线节点确认轮换一步），不要
// 只说“无法通过面板升级/回退”。agent 的拒绝是按设计的终局（容器
// 内换不了镜像），面板只改写回执、不改 agent。
//
// EF-NEW-12：识别信号收敛为“agent 明确拒绝（*ws.CommandRejectedError）
// + 单一共享前缀”，kind（升级/回退）由调用方传，不再靠两条全句文案
// 各自判型。仍靠文案的残留见 upgrade.go containerFormRejectionMessage
// 注释：WS 回执无错误码、面板无容器形态字段。
func TestContainerFormRejectionMessage(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		kind       string
		wantOK     bool
		wantSubstr []string
	}{
		{
			name:   "upgrade rejection names full alternative path",
			err:    &ws.CommandRejectedError{Message: "容器形态节点无法通过面板升级：请在面板的节点安装弹窗重新获取 Docker/Compose 安装命令并在节点上重跑，即可完成升级"},
			kind:   containerFormKindUpgrade,
			wantOK: true,
			wantSubstr: []string{
				"容器形态节点无法通过面板升级",
				"节点安装弹窗",
				"重新获取",
				"重跑",
				"重新签发密钥",
				"轮换",
			},
		},
		{
			name:   "rollback rejection names full alternative path",
			err:    &ws.CommandRejectedError{Message: "容器形态节点无法通过面板回退：请在面板的节点安装弹窗重新获取目标版本的 Docker/Compose 安装命令并在节点上重跑"},
			kind:   containerFormKindRollback,
			wantOK: true,
			wantSubstr: []string{
				"容器形态节点无法通过面板回退",
				"节点安装弹窗",
				"重新获取",
				"重跑",
				"重新签发密钥",
				"轮换",
			},
		},
		{
			name:   "generic upgrade failure is not rewritten",
			err:    &ws.CommandRejectedError{Message: "升级失败: 连接超时"},
			kind:   containerFormKindUpgrade,
			wantOK: false,
		},
		{
			name:   "nil error is not rewritten",
			err:    nil,
			kind:   containerFormKindUpgrade,
			wantOK: false,
		},
		{
			// EF-NEW-12 类型门：同样文本但不是 agent 明确拒绝
			// （如传输错误）时不得改写——容器拒绝只可能来自
			// agent 回执。
			name:   "plain error with container text is not rewritten",
			err:    errors.New("容器形态节点无法通过面板升级：请在面板的节点安装弹窗重新获取 Docker/Compose 安装命令并在节点上重跑，即可完成升级"),
			kind:   containerFormKindUpgrade,
			wantOK: false,
		},
		{
			// EF-NEW-12：kind 由调用方定、文案不再决定 kind——
			// 同一条收据文本配回退 kind 时出回退指引（生产中
			// 两入口各传自己的 kind，不会出现错配；此处只钉
			// 住“选哪版指引看 kind，不看文案里的升级/回退二字”）。
			name:   "kind selects guidance, not receipt wording",
			err:    &ws.CommandRejectedError{Message: "容器形态节点无法通过面板升级：请在面板的节点安装弹窗重新获取 Docker/Compose 安装命令并在节点上重跑，即可完成升级"},
			kind:   containerFormKindRollback,
			wantOK: true,
			wantSubstr: []string{
				"容器形态节点无法通过面板回退",
			},
		},
		{
			name:   "unknown kind is not rewritten",
			err:    &ws.CommandRejectedError{Message: "容器形态节点无法通过面板升级：请在面板的节点安装弹窗重新获取 Docker/Compose 安装命令并在节点上重跑，即可完成升级"},
			kind:   "未知",
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := containerFormRejectionMessage(tc.err, tc.kind)
			if ok != tc.wantOK {
				t.Fatalf("containerFormRejectionMessage(%v) ok=%v, want %v", tc.err, ok, tc.wantOK)
			}
			for _, sub := range tc.wantSubstr {
				if !strings.Contains(got, sub) {
					t.Fatalf("enriched message must contain %q, got %q", sub, got)
				}
			}
			//  enriched 回执不得只说“无法通过面板升级/回退”而不给路径。
			if ok && !strings.Contains(got, "安装弹窗") {
				t.Fatalf("enriched message must name the install-modal path, got %q", got)
			}
		})
	}
}
