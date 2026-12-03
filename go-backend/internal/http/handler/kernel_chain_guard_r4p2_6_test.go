package handler

import (
	"strings"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/store/repo"
)

// R4-P2-6：卸载守卫 kernelChainGuard 改走原始行——核内一行坏
// （密钥解不开）不得堵死整内核卸载；守卫只消费行 ID / 名称与
// 链式引用关系，安全语义不变：有真实引用时仍拦住卸载。

// TestR4P2P6KernelGuardWithBadInboundNoReferrer 是反面主测：核
// 内只有坏行、无外部引用时，守卫不得报错、不得拦住卸载（修复
// 前解密版查询失败，走通用出口报 Internal error）。
func TestR4P2P6KernelGuardWithBadInboundNoReferrer(t *testing.T) {
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	// 对照：解密版取行确实失败，证明本用例真的踩中了坏行。
	if _, err := r.ListNodeInboundsByKernel(raw.KernelID); err == nil {
		t.Fatal("decrypting list must fail on the bad row, or this test proves nothing")
	}
	names, msg, gerr := h.kernelChainGuard(raw.KernelID)
	if gerr != nil {
		t.Fatalf("kernelChainGuard with a bad inbound must not fail: %v", gerr)
	}
	if msg != "" || len(names) != 0 {
		t.Fatalf("guard with no referrer must be empty, got names=%v msg=%q", names, msg)
	}
}

// TestR4P2P6KernelGuardWithBadInboundStillBlocksReferrer 是安全
// 对照：坏行被他节点入站链向时，守卫仍须拦住卸载并点名引用方
// （原始行只改取行口径，不放行真实引用）。
func TestR4P2P6KernelGuardWithBadInboundStillBlocksReferrer(t *testing.T) {
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	front := seedRelayTargetNode(t, r, "r4p2-6-front", "198.51.100.41")
	frontKernel := seedChainKernel(t, r, front, kernel.TypeXray)
	seedChainInbound(t, r, frontKernel, "r4p2-6-ref", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24436,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, badID)

	names, msg, gerr := h.kernelChainGuard(raw.KernelID)
	if gerr != nil {
		t.Fatalf("kernelChainGuard with a bad inbound must not fail: %v", gerr)
	}
	if msg == "" || !strings.Contains(msg, "r4p2-6-ref") {
		t.Fatalf("guard must still block the uninstall and name the referrer, got msg=%q names=%v", msg, names)
	}
	found := false
	for _, name := range names {
		if name == "r4p2-6-ref（r4p2-6-front）" {
			found = true
		}
	}
	if !found {
		t.Fatalf("guard names must include the referrer, got %v", names)
	}
}

// TestR4P2P6KernelGuardHealthyUnchanged 是正面对照：无坏行时
// 守卫行为不变——无引用放行、有引用拦住并点名。
func TestR4P2P6KernelGuardHealthyUnchanged(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/r4p2-6-healthy.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")

	front := seedRelayTargetNode(t, r, "r4p2-6-front", "198.51.100.42")
	landing := seedRelayTargetNode(t, r, "r4p2-6-landing", "203.0.113.42")
	frontKernel := seedChainKernel(t, r, front, kernel.TypeXray)
	landingKernel := seedChainKernel(t, r, landing, kernel.TypeXray)
	target := seedChainInbound(t, r, landingKernel, "r4p2-6-target", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24437,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)

	// 无引用：放行。
	if names, msg, gerr := h.kernelChainGuard(landingKernel.ID); gerr != nil || msg != "" || len(names) != 0 {
		t.Fatalf("healthy guard with no referrer must be empty, got names=%v msg=%q err=%v", names, msg, gerr)
	}

	// 有引用：拦住并点名。
	seedChainInbound(t, r, frontKernel, "r4p2-6-ref", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24438,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, target.ID)
	names, msg, gerr := h.kernelChainGuard(landingKernel.ID)
	if gerr != nil {
		t.Fatalf("healthy guard must not fail: %v", gerr)
	}
	if msg == "" || !strings.Contains(msg, "r4p2-6-ref") || len(names) != 1 ||
		names[0] != "r4p2-6-ref（r4p2-6-front）" {
		t.Fatalf("healthy guard must block and name the referrer, got names=%v msg=%q", names, msg)
	}
}
