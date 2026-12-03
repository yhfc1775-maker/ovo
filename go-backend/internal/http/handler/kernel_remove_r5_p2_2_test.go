package handler

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/store/repo"
)

// R5-P2-2：内核卸载后清理腿改走原始行——核内有坏行时，卸载
// 仍须清掉该核入站的中转（relay 行 + 托管 forward 行及节点侧
// 转发服务），否则面板显示"卸载成功"，别节点的中转转发服务
// 却悄悄留下继续占端口、拨已删入站，面板里已无记录可清。
//
// 本测试走 kernelControl remove 全流程（force，离线节点），
// 而非只测 kernelChainGuard：968 行清理腿此前无测试覆盖，
// R4-P2-6 的守卫测试测不到它。
//
// 判别点：DeleteNodeKernel 级联只清 relay 行、不清 forward 行
// （repository_kernel.go deleteInboundRowsByIDsTx），所以
// forward 行残留与否就是修复前后的分水岭——修前清理腿被坏行
// 的解密失败整段跳过，forward 行留下；修后 relay + forward
// 行都清掉。

func TestR5P2P2KernelRemoveWithBadInboundClearsRelaysAndForwards(t *testing.T) {
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	kernelID := raw.KernelID

	// 坏行对照：解密版按核取行确实失败，证明本用例真的踩中坏行。
	if _, err := r.ListNodeInboundsByKernel(kernelID); err == nil {
		t.Fatal("decrypting list must fail on the bad row, or this test proves nothing")
	}

	// 给坏行挂一只托管中转（前置节点 + 隧道 + forward + relay 行），
	// 模拟别节点上为该入站建的中转转发服务。
	seedRelayForOrigin(t, r, raw)
	rels, err := r.ListInboundRelays(badID)
	if err != nil || len(rels) != 1 {
		t.Fatalf("seeded relay must exist before remove, rels=%v err=%v", rels, err)
	}
	forwardID := rels[0].ForwardID
	if forwardID <= 0 || rels[0].Managed != 1 {
		t.Fatalf("seeded relay must be a managed forward relay, got %+v", rels[0])
	}
	if _, err := h.getForwardRecord(forwardID); err != nil {
		t.Fatalf("seeded forward must exist before remove: %v", err)
	}

	// 离线节点：KernelControl 下发必然失败，force=true 才能走到
	// 落库清理腿（与面板"强制删除"同一路径）。
	rec := httptest.NewRecorder()
	h.kernelControl(rec, newAuthenticatedJSONRequest(t, map[string]any{
		"id": kernelID, "action": "remove", "force": true,
	}))
	var env c10Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode kernel control response: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("forced kernel remove with a bad inbound must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}

	// 内核与入站本体已删。
	if k, err := h.repo.GetNodeKernel(kernelID); err != nil || k != nil {
		t.Fatalf("kernel row must be gone after remove, k=%v err=%v", k, err)
	}
	if row, err := r.GetNodeInboundRaw(badID); err != nil || row != nil {
		t.Fatalf("bad inbound row must be gone after remove, row=%v err=%v", row, err)
	}

	// 孤儿断言：relay 行与托管 forward 行都须清掉。修前清理腿
	// 被坏行拦住时 relay 行仍由级联清掉，但 forward 行会留下。
	rels, err = r.ListInboundRelays(badID)
	if err != nil || len(rels) != 0 {
		t.Fatalf("no orphan relay rows may remain after remove, rels=%v err=%v", rels, err)
	}
	if fwd, ferr := h.getForwardRecord(forwardID); ferr == nil || fwd != nil {
		t.Fatalf("no orphan forward may remain after remove, fwd=%v err=%v", fwd, ferr)
	}
}

// TestR5P2P2KernelRemoveHealthyUnchanged 是正面对照：无坏行时
// 卸载全流程行为不变——托管中转同样清干净，内核记录删除。
func TestR5P2P2KernelRemoveHealthyUnchanged(t *testing.T) {
	h, r, kernelID, originID, forwardID := r5p2p2SeedHealthyRelay(t)

	rec := httptest.NewRecorder()
	h.kernelControl(rec, newAuthenticatedJSONRequest(t, map[string]any{
		"id": kernelID, "action": "remove", "force": true,
	}))
	var env c10Envelope
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode kernel control response: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("forced kernel remove must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	if k, err := h.repo.GetNodeKernel(kernelID); err != nil || k != nil {
		t.Fatalf("kernel row must be gone after remove, k=%v err=%v", k, err)
	}
	if row, err := r.GetNodeInboundRaw(originID); err != nil || row != nil {
		t.Fatalf("origin inbound row must be gone after remove, row=%v err=%v", row, err)
	}
	if rels, err := r.ListInboundRelays(originID); err != nil || len(rels) != 0 {
		t.Fatalf("no relay rows may remain after remove, rels=%v err=%v", rels, err)
	}
	if fwd, ferr := h.getForwardRecord(forwardID); ferr == nil || fwd != nil {
		t.Fatalf("no forward may remain after remove, fwd=%v err=%v", fwd, ferr)
	}
}

// r5p2p2SeedHealthyRelay 建一只健康入站 + 托管中转，返回
// handler、仓储、内核 ID、入站 ID、forward ID。
func r5p2p2SeedHealthyRelay(t *testing.T) (*Handler, *repo.Repository, int64, int64, int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r5p2-2-healthy.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")

	nodeID := seedRelayTargetNode(t, r, "r5p2-2-node", "198.51.100.51")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	origin := seedChainInbound(t, r, k, "r5p2-2-origin", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24441,
		Settings:  kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	seedRelayForOrigin(t, r, origin)
	rels, err := r.ListInboundRelays(origin.ID)
	if err != nil || len(rels) != 1 || rels[0].ForwardID <= 0 {
		t.Fatalf("seeded relay must exist, rels=%v err=%v", rels, err)
	}
	return h, r, k.ID, origin.ID, rels[0].ForwardID
}
