package handler

import (
	"errors"
	"strings"
	"testing"
)

// D-02（P1）容器形态节点升级/回退被 agent 拒绝时，面板的 code -2
// 回执必须直接给出完整替代路径（含在线节点确认轮换一步），不要
// 只说“无法通过面板升级/回退”。agent 的拒绝是按设计的终局（容器
// 内换不了镜像），面板只改写回执、不改 agent；以 agent 的定型拒
// 绝对话为识别信号。
func TestContainerFormRejectionMessage(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantOK     bool
		wantSubstr []string
	}{
		{
			name: "upgrade rejection names full alternative path",
			err:  errors.New("容器形态节点无法通过面板升级：请在面板的节点安装弹窗重新获取 Docker/Compose 安装命令并在节点上重跑，即可完成升级"),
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
			name: "rollback rejection names full alternative path",
			err:  errors.New("容器形态节点无法通过面板回退：请在面板的节点安装弹窗重新获取目标版本的 Docker/Compose 安装命令并在节点上重跑"),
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
			err:    errors.New("升级失败: 连接超时"),
			wantOK: false,
		},
		{
			name:   "nil error is not rewritten",
			err:    nil,
			wantOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := containerFormRejectionMessage(tc.err)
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
