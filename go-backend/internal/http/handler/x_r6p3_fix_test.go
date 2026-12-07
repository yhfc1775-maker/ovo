package handler

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"go-backend/internal/ws"
)

// X lane — ovo 2.1.42 第六轮复审修复（X-R6-NEW-02）：
// 「未知命令」文案判定 6 处同族残留改走类型化判定——只认 agent 拒绝
// （ws.CommandRejectedError）原文里的回执文本，不再裸扫任意错误文本。
// 每处配正向（agent 拒绝原文 + %w 包装拒绝）与负向（同文 plain 错误
// 不得误判）两组断言；旧字面本身硬编码现行 agent 回执文案（"未知命令
// 类型: <命令>"，见 go-gost/x/socket/websocket_reporter.go:2168），
// agent 一改回执文案，正向断言即报警。
// tunnel_tls.go:221 的同款臂（X-R7-NEW-01）已按同一口径改走类型化，
// 见 x_r7p3_fix_test.go；其保留理由（R5 核实）被 R7 实测推翻。

// TestXR6P3RoutePointUnknownCommandTyped —— X-R6-NEW-02，node_route.go。
func TestXR6P3RoutePointUnknownCommandTyped(t *testing.T) {
	target := latencyTarget{Name: "电信", Host: "ct.example.com", Port: 80}
	wantOld := "节点 agent 版本过旧，升级后可检测回程"
	// (1) agent 拒绝原文 → 版本过旧。
	if got := routePointFrom(target, nil, &ws.CommandRejectedError{Message: "未知命令类型: Traceroute"}); got.Error != wantOld {
		t.Fatalf("routePointFrom(CommandRejected 未知命令) = %q, want %q", got.Error, wantOld)
	}
	// (2) %w 包装的 agent 拒绝（带面板前缀）→ 版本过旧。
	if got := routePointFrom(target, nil, fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: Traceroute"})); got.Error != wantOld {
		t.Fatalf("routePointFrom(%%w-wrapped CommandRejected 未知命令) = %q, want %q", got.Error, wantOld)
	}
	// (3) 同文 plain 错误 → 不是 agent verdict，不得判版本过旧。
	if got := routePointFrom(target, nil, errors.New("未知命令类型: Traceroute")); got.Error == wantOld {
		t.Fatalf("routePointFrom(plain 未知命令) = %q, must not map to version-old", got.Error)
	}
	// (4) 离线哨兵 → 不得判版本过旧。
	if got := routePointFrom(target, nil, ws.ErrNodeOffline); got.Error == wantOld {
		t.Fatalf("routePointFrom(offline sentinel) = %q, must not map to version-old", got.Error)
	}
}

// TestXR6P3SwapCommandMessageTyped —— X-R6-NEW-02，node_swap.go。
func TestXR6P3SwapCommandMessageTyped(t *testing.T) {
	wantOld := "节点 agent 版本过旧，不支持一键设置 Swap，请先升级节点 Agent"
	if got := nodeSwapCommandMessage(&ws.CommandRejectedError{Message: "未知命令类型: SwapSet"}); got != wantOld {
		t.Fatalf("nodeSwapCommandMessage(CommandRejected 未知命令) = %q, want %q", got, wantOld)
	}
	if got := nodeSwapCommandMessage(fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: SwapSet"})); got != wantOld {
		t.Fatalf("nodeSwapCommandMessage(%%w-wrapped CommandRejected 未知命令) = %q, want %q", got, wantOld)
	}
	if got := nodeSwapCommandMessage(errors.New("未知命令类型: SwapSet")); got != "未知命令类型: SwapSet" {
		t.Fatalf("nodeSwapCommandMessage(plain 未知命令) = %q, want passthrough of the original text", got)
	}
	if got := nodeSwapCommandMessage(&ws.CommandRejectedError{Message: "磁盘空间不足：设置 2 GB Swap 需要至少 2148 MB 磁盘剩余"}); got != "磁盘空间不足：设置 2 GB Swap 需要至少 2148 MB 磁盘剩余" {
		t.Fatalf("nodeSwapCommandMessage(CommandRejected other) = %q, want passthrough", got)
	}
	if got := nodeSwapCommandMessage(ws.ErrNodeOffline); got != "节点不在线" {
		t.Fatalf("nodeSwapCommandMessage(offline sentinel) = %q, want passthrough", got)
	}
}

// TestXR6P3FriendlyMuxCommandErrorTyped —— X-R6-NEW-02，kernel_mux.go。
func TestXR6P3FriendlyMuxCommandErrorTyped(t *testing.T) {
	wantOld := "节点 Agent 版本过旧，暂不支持 443 端口复用，请先在服务器管理页升级节点"
	if got := friendlyMuxCommandError(&ws.CommandRejectedError{Message: "未知命令类型: KernelMuxApply"}); got == nil || got.Error() != wantOld {
		t.Fatalf("friendlyMuxCommandError(CommandRejected 未知命令: KernelMuxApply) = %v, want %q", got, wantOld)
	}
	if got := friendlyMuxCommandError(fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: KernelMuxApply"})); got == nil || got.Error() != wantOld {
		t.Fatalf("friendlyMuxCommandError(%%w-wrapped CommandRejected) = %v, want %q", got, wantOld)
	}
	plain := errors.New("未知命令类型: KernelMuxApply")
	if got := friendlyMuxCommandError(plain); got != plain {
		t.Fatalf("friendlyMuxCommandError(plain both-substring text) = %v, want the original error untouched", got)
	}
	otherCmd := &ws.CommandRejectedError{Message: "未知命令类型: KernelApply"}
	if got := friendlyMuxCommandError(otherCmd); got == nil || got.Error() != otherCmd.Message {
		t.Fatalf("friendlyMuxCommandError(CommandRejected 未知命令: KernelApply) = %v, want passthrough: the command-name pin must not match another command", got)
	}
	if got := friendlyMuxCommandError(ws.ErrNodeOffline); got != ws.ErrNodeOffline {
		t.Fatalf("friendlyMuxCommandError(offline sentinel) = %v, want passthrough", got)
	}
	if got := friendlyMuxCommandError(nil); got != nil {
		t.Fatalf("friendlyMuxCommandError(nil) = %v, want nil", got)
	}
}

// TestXR6P3TuneCommandMessageTyped —— X-R6-NEW-02，node_tune.go。
func TestXR6P3TuneCommandMessageTyped(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		action string
		want   string
	}{
		{name: "probe rejected", err: &ws.CommandRejectedError{Message: "未知命令类型: TuneProbe"}, action: "probe", want: "节点 agent 较旧，不支持线路探针，请先升级节点 Agent"},
		{name: "face rejected", err: &ws.CommandRejectedError{Message: "未知命令类型: Tune"}, action: "apply-bbr", want: "节点 agent 版本过旧，不支持新版调优，请先升级节点 Agent"},
		{name: "wrapped face rejected", err: fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: Tune"}), action: "apply-ipv4", want: "节点 agent 版本过旧，不支持新版调优，请先升级节点 Agent"},
		{name: "status rejected", err: &ws.CommandRejectedError{Message: "未知命令类型: TuneStatus"}, action: "status", want: "节点 agent 版本过旧，不支持调优，请先升级节点"},
		{name: "plain unknown command", err: errors.New("未知命令类型: Tune"), action: "apply-bbr", want: "未知命令类型: Tune"},
		{name: "rejected other", err: &ws.CommandRejectedError{Message: "调优失败：sysctl 写入被拒绝"}, action: "probe", want: "调优失败：sysctl 写入被拒绝"},
		{name: "offline sentinel", err: ws.ErrNodeOffline, action: "apply-bbr", want: "节点不在线"},
	}
	for _, tc := range cases {
		if got := nodeTuneCommandMessage(tc.err, tc.action); got != tc.want {
			t.Fatalf("nodeTuneCommandMessage(%v, %q) = %q, want %q (%s)", tc.err, tc.action, got, tc.want, tc.name)
		}
	}
}

// TestXR6P3RestartPushDeterministicFailureErr —— X-R6-NEW-02，node_restart.go。
func TestXR6P3RestartPushDeterministicFailureErr(t *testing.T) {
	if !restartPushDeterministicFailureErr(&ws.CommandRejectedError{Message: "未知命令类型: SetRestartSchedule"}) {
		t.Fatal("rejected unknown command must be deterministic")
	}
	if !restartPushDeterministicFailureErr(&ws.CommandRejectedError{Message: "节点无 systemd，定时重启无法持久化（容器形态不支持）"}) {
		t.Fatal("rejected no-systemd must be deterministic")
	}
	if !restartPushDeterministicFailureErr(fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: SetRestartSchedule"})) {
		t.Fatal("%w-wrapped rejected unknown command must be deterministic")
	}
	for _, err := range []error{
		errors.New("未知命令类型: SetRestartSchedule"),
		errors.New("节点无 systemd，定时重启无法持久化（容器形态不支持）"),
		ws.ErrNodeOffline,
		ws.ErrNodeResponseTimeout,
		&ws.CommandRejectedError{Message: "systemd timer 写入失败"},
		nil,
	} {
		if restartPushDeterministicFailureErr(err) {
			t.Fatalf("restartPushDeterministicFailureErr(%v) = true, want false: only an agent rejection's verbatim reply counts", err)
		}
	}
}

// TestXR6P3RestartSchedulePushFailureMessage —— X-R6-NEW-02，node_restart.go。
func TestXR6P3RestartSchedulePushFailureMessage(t *testing.T) {
	if got := restartSchedulePushFailureMessage(&ws.CommandRejectedError{Message: "未知命令类型: SetRestartSchedule"}); got != "节点 agent 版本过旧，不支持定时重启；设置已保存，升级 agent 后将自动生效" {
		t.Fatalf("rejected unknown command message = %q, want the version-old receipt", got)
	}
	if got := restartSchedulePushFailureMessage(fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "节点无 systemd，定时重启无法持久化（容器形态不支持）"})); got != "设置已保存，但节点无法持久化定时重启（节点无 systemd，容器形态不支持）；重连不会改变结果" {
		t.Fatalf("wrapped rejected no-systemd message = %q, want the no-systemd receipt", got)
	}
	// 同文 plain 错误不得再承诺失效：保留「重连时自动补发」。
	if got := restartSchedulePushFailureMessage(errors.New("未知命令类型: SetRestartSchedule")); !strings.Contains(got, "节点重连时自动补发") {
		t.Fatalf("plain unknown command message = %q, want the reconnect-retry promise kept", got)
	}
	if got := restartSchedulePushFailureMessage(errors.New("节点无 systemd，定时重启无法持久化（容器形态不支持）")); !strings.Contains(got, "节点重连时自动补发") {
		t.Fatalf("plain no-systemd message = %q, want the reconnect-retry promise kept", got)
	}
	if got := restartSchedulePushFailureMessage(ws.ErrNodeOffline); !strings.Contains(got, "节点重连时自动补发") {
		t.Fatalf("offline sentinel message = %q, want the reconnect-retry promise kept", got)
	}
}

// TestXR6P3UninstallWrappedRejectionStillUnsupported —— X-R6-NEW-02，
// node_delete_uninstall.go：%w 包装的 agent 拒绝仍须判「不支持自动卸载」
// （拒绝原文比对，而非带前缀的整串）。
func TestXR6P3UninstallWrappedRejectionStillUnsupported(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	node := seedUninstallNode(t, r, "old-node-wrapped", "secret-old-wrapped")
	stubNodeAgentChannel(t, true, fmt.Errorf("下发失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: UninstallAgent"}))

	state, warnings := h.prepareNodeAgentUninstall(node.ID)
	if state != nodeUninstallUnsupported {
		t.Fatalf("state = %q, want unsupported", state)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "版本过旧") {
		t.Fatalf("warnings = %v, want one version-old manual-uninstall warning", warnings)
	}
}

// TestXR6P3UninstallPlainUnknownCommandTextIsNotRejection —— X-R6-NEW-02，
// node_delete_uninstall.go：同文 plain 错误不是 agent 拒绝，不得判
// 「不支持自动卸载」——下发未确认，等重连补发（与传输层文本同口径，
// 见 TestReliabilityUninstallTransportTextIsNotRejection）。
func TestXR6P3UninstallPlainUnknownCommandTextIsNotRejection(t *testing.T) {
	r := openUninstallHandlerRepo(t)
	h := New(r, "test-secret")
	node := seedUninstallNode(t, r, "plain-text-node", "secret-plain-text")
	stubNodeAgentChannel(t, true, errors.New("未知命令类型: UninstallAgent"))

	state, warnings := h.prepareNodeAgentUninstall(node.ID)
	if state != nodeUninstallIssued {
		t.Fatalf("state = %q, want issued (unconfirmed, wait for reconnect reissue)", state)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "未确认") {
		t.Fatalf("warnings = %v, want one unconfirmed warning", warnings)
	}
}
