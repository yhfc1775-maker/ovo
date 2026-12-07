package handler

import (
	"errors"
	"fmt"
	"testing"

	"go-backend/internal/ws"
)

// X lane — ovo 2.1.42 第七轮复审修复（X-R7-NEW-01）：
// tunnel_tls.go classifyTunnelTLSIssueCause 的「未知命令」臂是
// X-R6-NEW-02 同族的第 7 处裸文案扫描，本轮漏网。其保留理由
// （经 distributeNodeTunnelTLS 的 !Success 分支以纯文本回传，链
// 上无类型化信号可判）被实测推翻：生产路径 sendTunnelTLSCommand
// → sendNodeCommand → sendNodeCommandWithTimeout → wsServer.
// SendCommand → SendCommandContext 把任何 !Success 回执定型为
// *ws.CommandRejectedError，distribute 再以 %w 包装，所以
// agentRejectedMessage（errors.As）完全可以解出拒绝原文；
// !Success 纯文本分支在生产上对 agent 拒绝不可达，只在注入式
// 测试发送方（tunnelTLSCommandSender 缝）下才走得到。本修复与
// 另外 6 处同构：只认拒绝原文内的「未知命令」，其余错误文本即
// 使含子串也不误判；拒绝原文子串仍是链上唯一信号（agent 侧无
// 类型化回执码），属已知局限，不在本项做 agent 侧改动。

// TestXR7P3ClassifyTunnelTLSIssueCauseTyped —— X-R7-NEW-01，
// tunnel_tls.go classifyTunnelTLSIssueCause。
func TestXR7P3ClassifyTunnelTLSIssueCauseTyped(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{name: "rejected unknown command", err: &ws.CommandRejectedError{Message: "未知命令类型: TunnelTLSIssue"}, want: "agent 版本过旧"},
		{name: "wrapped rejected unknown command", err: fmt.Errorf("下发节点 7 的隧道证书失败: %w", &ws.CommandRejectedError{Message: "未知命令类型: TunnelTLSIssue"}), want: "agent 版本过旧"},
		{name: "plain unknown command text is not a rejection", err: errors.New("节点 7 拒绝隧道证书下发：未知命令类型: TunnelTLSIssue"), want: ""},
		{name: "plain non-agent text containing the substring", err: errors.New("证书验证失败：未知命令，请检查配置"), want: ""},
		{name: "rejected other message", err: &ws.CommandRejectedError{Message: "证书指纹不匹配"}, want: ""},
		{name: "offline sentinel", err: ws.ErrNodeOffline, want: "节点离线"},
		{name: "wrapped offline sentinel", err: fmt.Errorf("下发节点 7 的隧道证书失败: %w", ws.ErrNodeOffline), want: "节点离线"},
		{name: "nil", err: nil, want: ""},
	}
	for _, tc := range cases {
		if got := classifyTunnelTLSIssueCause(tc.err); got != tc.want {
			t.Fatalf("classifyTunnelTLSIssueCause(%v) = %q, want %q (%s)", tc.err, got, tc.want, tc.name)
		}
	}
}

// TestXR7P3DistributeOldAgentRejectionCause —— X-R7-NEW-01，端到端：
// 老 agent 的类型化拒绝经 distributeNodeTunnelTLS 的 %w 包装后，
// ensure 仍须把原因判为「agent 版本过旧」；同文纯文本错误不得
// 误判（回执走通用「证书下发失败」）。
func TestXR7P3DistributeOldAgentRejectionCause(t *testing.T) {
	h := openTunnelTLSHandler(t)
	fake := &fakeTunnelTLSSender{issueErr: &ws.CommandRejectedError{Message: "未知命令类型: TunnelTLSIssue"}}
	h.tunnelTLSCommandSender = fake.send
	if ready, cause := h.ensureNodeTunnelTLSReadyDetailed(7); ready || cause != "agent 版本过旧" {
		t.Fatalf("ensureNodeTunnelTLSReadyDetailed(typed rejection) = (%v, %q), want (false, \"agent 版本过旧\")", ready, cause)
	}

	h2 := openTunnelTLSHandler(t)
	fake2 := &fakeTunnelTLSSender{issueErr: errors.New("节点 7 拒绝隧道证书下发：未知命令类型: TunnelTLSIssue")}
	h2.tunnelTLSCommandSender = fake2.send
	if ready, cause := h2.ensureNodeTunnelTLSReadyDetailed(7); ready || cause != "" {
		t.Fatalf("ensureNodeTunnelTLSReadyDetailed(plain same-text error) = (%v, %q), want (false, \"\")", ready, cause)
	}
}
