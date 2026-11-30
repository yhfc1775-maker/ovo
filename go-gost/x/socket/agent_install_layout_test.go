package socket

import (
	"strings"
	"testing"
)

// FLMX-35-GATE 的 agent 侧：agent 在 WS 握手时自报安装布局，面
// 板落库后才能识别 flmx 布局节点、在其版本低于修复版时拒绝面
// 板升级。布局取自本进程自己的二进制路径（resolveAgentBinaryPath），
// 非布局安装（scratch/手工运行）不报，面板读作未知。

func TestAgentInstallLayoutName(t *testing.T) {
	orig := uninstallBinaryPath
	t.Cleanup(func() { uninstallBinaryPath = orig })
	cases := map[string]string{
		"/etc/ovo_agent/ovo_agent":   "ovo_agent",
		"/etc/flmx_agent/flmx_agent": "flmx_agent",
		"/etc/flux_agent/flux_agent": "flux_agent",
		// 布局名取自目录本身，不查任何名单：未来安装名同样上报。
		"/etc/ovo_agent2/ovo_agent2": "ovo_agent2",
		// 非布局路径：不报（面板读作未知，永不按 flmx 处理）。
		"/root/scratch/ovo_agent":           "",
		"/root/scratch/ovo_agent/ovo_agent": "",
		"/opt/other/ovo_agent":              "",
		"/etc/ovo_agent/flux_agent":         "",
		"/opt/other/tool":                   "",
	}
	for exe, want := range cases {
		uninstallBinaryPath = func() (string, error) { return exe, nil }
		if got := agentInstallLayoutName(); got != want {
			t.Fatalf("agentInstallLayoutName with exe %q = %q, want %q", exe, got, want)
		}
	}
}

func TestBuildWebSocketCandidatesReportsLayout(t *testing.T) {
	orig := uninstallBinaryPath
	t.Cleanup(func() { uninstallBinaryPath = orig })

	uninstallBinaryPath = func() (string, error) { return "/etc/flmx_agent/flmx_agent", nil }
	urls := buildWebSocketCandidates("panel.example.com:443", "secret", "2.1.38 (linux/amd64)", 0, 0, 0, "")
	if len(urls) != 1 || !strings.Contains(urls[0], "layout=flmx_agent") {
		t.Fatalf("flmx layout must be reported in the handshake URL, got %q", urls)
	}

	// 非布局安装：不带 layout 参数。
	uninstallBinaryPath = func() (string, error) { return "/root/scratch/ovo_agent", nil }
	urls = buildWebSocketCandidates("panel.example.com:443", "secret", "2.1.38 (linux/amd64)", 0, 0, 0, "")
	if len(urls) != 1 || strings.Contains(urls[0], "layout=") {
		t.Fatalf("non-layout install must not report a layout, got %q", urls)
	}
}
