package handler

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/repo"
)

// R3-P2-5：删节点守卫改走原始行——节点下一个坏行（密钥丢失）不得
// 堵死整节点删除，坏行随节点级联清掉；跨节点引用清单仍须点名
// 链向坏行的引用方；正常节点与不存在节点的删除行为不变。

// TestR3P2P5DeleteNodeWithBadInboundSucceeds 是反面主测：坏行所在
// 节点可删，坏行随节点清掉，链向坏行的他节点引用方仍被点名，
// 引用方本身留存。
func TestR3P2P5DeleteNodeWithBadInboundSucceeds(t *testing.T) {
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	badNodeID := raw.NodeID

	// 他节点引用方链向坏行（当前密钥 B 下落库，本身健康）。
	front := seedRelayTargetNode(t, r, "r3p2-5-front", "198.51.100.31")
	frontKernel := seedChainKernel(t, r, front, kernel.TypeXray)
	ref := seedChainInbound(t, r, frontKernel, "r3p2-5-ref", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24433,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, badID)

	res := httptest.NewRecorder()
	h.nodeDelete(res, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": badNodeID}))
	var env nodeDeleteEnvelope
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode node delete response: %v body=%s", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("node delete with a bad inbound must succeed, body=%s", res.Body.String())
	}
	if env.Data.BrokenReferrerCount != 1 || len(env.Data.BrokenReferrers) != 1 ||
		env.Data.BrokenReferrers[0] != "r3p2-5-ref（r3p2-5-front）" {
		t.Fatalf("delete must still name the cross-node referrer of the bad row, got %+v", env.Data)
	}
	if node, _ := h.repo.GetNodeByID(badNodeID); node != nil {
		t.Fatalf("node must be deleted")
	}
	if row, _ := h.repo.GetNodeInboundRaw(badID); row != nil {
		t.Fatalf("bad inbound must be cascade-deleted with the node")
	}
	if row, _ := h.repo.GetNodeInboundRaw(ref.ID); row == nil {
		t.Fatalf("cross-node referrer must survive the node delete")
	}
	if _, err := r.ListNodeInbounds(); err != nil {
		t.Fatalf("list must recover after the bad row is gone: %v", err)
	}
}

// TestR3P2P5DeleteNodeWithBadInboundGuardSeesRawRows 是守卫层对照：
// collectNodeDeleteGuard 在坏行在时不得报错，且受影响集须含链向
// 坏行的引用方（Raw 修复前 inboundIDsAffectedByNodeDeleteIx 的
// 解密版查询失败会被静默吞掉，引用方会漏出白名单刷新集）。
func TestR3P2P5DeleteNodeWithBadInboundGuardSeesRawRows(t *testing.T) {
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	front := seedRelayTargetNode(t, r, "r3p2-5-front", "198.51.100.32")
	frontKernel := seedChainKernel(t, r, front, kernel.TypeXray)
	ref := seedChainInbound(t, r, frontKernel, "r3p2-5-ref", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24434,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, badID)

	guard, err := h.collectNodeDeleteGuard(raw.NodeID)
	if err != nil {
		t.Fatalf("collectNodeDeleteGuard with a bad inbound must not fail: %v", err)
	}
	if len(guard.brokenReferrers) != 1 || guard.brokenReferrers[0].ID != ref.ID {
		t.Fatalf("guard brokenReferrers = %+v, want the referrer #%d", guard.brokenReferrers, ref.ID)
	}
	found := false
	for _, id := range guard.affectedInboundIDs {
		if id == ref.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("guard affectedInboundIDs = %v, must include referrer #%d", guard.affectedInboundIDs, ref.ID)
	}
}

// TestR3P2P5DeleteHealthyNodeUnchanged 是正面对照：密钥完好时删节
// 点行为不变（成功、节点与入站行一起消失）。
func TestR3P2P5DeleteHealthyNodeUnchanged(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/r3p2-5-healthy.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r3p2-5-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "r3p2-5-node", "198.51.100.33")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	row := seedChainInbound(t, r, k, "r3p2-5-healthy", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24435,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)

	res := httptest.NewRecorder()
	h.nodeDelete(res, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": nodeID}))
	var env nodeDeleteEnvelope
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode node delete response: %v body=%s", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("healthy node delete must succeed, body=%s", res.Body.String())
	}
	if env.Data.BrokenReferrerCount != 0 || len(env.Data.BrokenReferrers) != 0 {
		t.Fatalf("healthy node delete must report no referrers, got %+v", env.Data)
	}
	if node, _ := h.repo.GetNodeByID(nodeID); node != nil {
		t.Fatalf("node must be deleted")
	}
	if got, _ := h.repo.GetNodeInboundRaw(row.ID); got != nil {
		t.Fatalf("healthy inbound must be deleted with the node")
	}
}

// TestR3P2P5DeleteNonexistentNodeUnchanged 锁定基线行为：删不存在
// 的节点是幂等 no-op，回 code 0（基线实测，非报错），修复不得
// 改变该口径。
func TestR3P2P5DeleteNonexistentNodeUnchanged(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/r3p2-5-nonexistent.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")

	res := httptest.NewRecorder()
	h.nodeDelete(res, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": 999999}))
	var env nodeDeleteEnvelope
	if err := json.Unmarshal(res.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode node delete response: %v body=%s", err, res.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("deleting a nonexistent node must stay a code-0 no-op, body=%s", res.Body.String())
	}
	if env.Data.BrokenReferrerCount != 0 || len(env.Data.BrokenReferrers) != 0 {
		t.Fatalf("nonexistent node delete must report no referrers, got %+v", env.Data)
	}
}
