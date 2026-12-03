package handler

import (
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// R4-P2-7：删远程来源守卫改走原始行——来源下一个坏行（密钥丢失）
// 不得堵死整源删除；有真实链式引用时守卫仍须拦住删除；无坏行
// 时行为不变。守卫只消费 SourceID 与引用边（OutboundID/分流
// 规则、名称均为明文），解密版 ListNodeInbounds 在此是多余的。

// r4p2p7SeedSourceWithBadInbound 建一个订阅源与其名下一行坏入站：
// 行以密钥 A 落库后换密钥 B，解密版全表查询必然失败，原始行可读。
func r4p2p7SeedSourceWithBadInbound(t *testing.T) (*Handler, *repo.Repository, *model.RemoteSource, int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r4p2-7-bad.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r4p2-7-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()
	src := &model.RemoteSource{Name: "r4p2-7-src", Kind: model.RemoteSourceFile, Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveRemoteSource(src); err != nil {
		t.Fatal(err)
	}
	nodeID := seedRelayTargetNode(t, r, "r4p2-7-node", "198.51.100.41")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	row := seedChainInbound(t, r, k, "r4p2-7-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24441,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	if err := r.DB().Model(&model.NodeInbound{}).Where("id = ?", row.ID).Update("source_id", src.ID).Error; err != nil {
		t.Fatal(err)
	}
	// 密钥丢失：换成另一把密钥。
	cb, err := security.NewAESCrypto("r4p2-7-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	if _, err := r.ListNodeInbounds(); err == nil {
		t.Fatal("seeded row must break the decrypting list after the key swap")
	}
	if raw, err := r.ListNodeInboundsRaw(); err != nil || len(raw) == 0 {
		t.Fatalf("raw list must still read the bad row: %v", err)
	}
	return h, r, src, row.ID
}

// r4p2p7SeedSourceWithHealthyInbound 建一个订阅源与其名下一行健康
// 入站（单密钥、无坏行），锁定无坏行时的基线行为。
func r4p2p7SeedSourceWithHealthyInbound(t *testing.T) (*Handler, *repo.Repository, *model.RemoteSource, int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r4p2-7-healthy.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r4p2-7-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()
	src := &model.RemoteSource{Name: "r4p2-7-src", Kind: model.RemoteSourceFile, Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveRemoteSource(src); err != nil {
		t.Fatal(err)
	}
	nodeID := seedRelayTargetNode(t, r, "r4p2-7-node", "198.51.100.42")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	row := seedChainInbound(t, r, k, "r4p2-7-healthy", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24442,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	if err := r.DB().Model(&model.NodeInbound{}).Where("id = ?", row.ID).Update("source_id", src.ID).Error; err != nil {
		t.Fatal(err)
	}
	return h, r, src, row.ID
}

// r4p2p7SeedReferrer 在他节点上建一行以 targetID 为出站的健康入站
// （当前密钥下落库），返回其 ID。
func r4p2p7SeedReferrer(t *testing.T, r *repo.Repository, name, ip string, port int, targetID int64) int64 {
	t.Helper()
	front := seedRelayTargetNode(t, r, name+"-node", ip)
	frontKernel := seedChainKernel(t, r, front, kernel.TypeXray)
	ref := seedChainInbound(t, r, frontKernel, name, kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: port,
		Settings:  kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, targetID)
	return ref.ID
}

// TestR4P2P7DeleteSourceWithBadInboundSucceeds 是反面主测：坏行在
// 时无引用的来源仍能删除，坏行随源清掉，解密版列表随之恢复。
func TestR4P2P7DeleteSourceWithBadInboundSucceeds(t *testing.T) {
	h, r, src, badID := r4p2p7SeedSourceWithBadInbound(t)

	out := r3b9Call(t, h.remoteSourceDelete, `{"id":`+jsonID(src.ID)+`,"keepNodes":false}`)
	if out.Code != 0 {
		t.Fatalf("source delete with a bad inbound must succeed, got %+v", out)
	}
	if got, _ := r.GetRemoteSource(src.ID); got != nil {
		t.Fatalf("source must be deleted")
	}
	if row, _ := r.GetNodeInboundRaw(badID); row != nil {
		t.Fatalf("bad inbound must be deleted with the source")
	}
	if _, err := r.ListNodeInbounds(); err != nil {
		t.Fatalf("list must recover after the bad row is gone: %v", err)
	}
}

// TestR4P2P7DeleteSourceWithBadInboundStillBlockedWhenReferenced 是
// 安全语义对照：坏行本身被健康入站链向时，守卫仍须拦住删除，
// 源与两行都留存，且报错点名引用关系而非通用错。
func TestR4P2P7DeleteSourceWithBadInboundStillBlockedWhenReferenced(t *testing.T) {
	h, r, src, badID := r4p2p7SeedSourceWithBadInbound(t)
	refID := r4p2p7SeedReferrer(t, r, "r4p2-7-ref", "198.51.100.43", 24443, badID)

	out := r3b9Call(t, h.remoteSourceDelete, `{"id":`+jsonID(src.ID)+`,"keepNodes":false}`)
	if out.Code == 0 {
		t.Fatalf("source delete must be blocked while its bad inbound is referenced, got %+v", out)
	}
	if !strings.Contains(out.Msg, "正被") || strings.Contains(out.Msg, "Internal error") {
		t.Fatalf("block message must name the referrer, got %+v", out)
	}
	if got, _ := r.GetRemoteSource(src.ID); got == nil {
		t.Fatalf("source must survive a blocked delete")
	}
	if row, _ := r.GetNodeInboundRaw(badID); row == nil {
		t.Fatalf("referenced bad inbound must survive a blocked delete")
	}
	if row, _ := r.GetNodeInboundRaw(refID); row == nil {
		t.Fatalf("referrer must survive a blocked delete")
	}
}

// TestR4P2P7DeleteSourceHealthyReferencedStillBlocked 是无坏行时
// 的守卫对照：健康行被引用时删除仍被拦住，行为与修复前一致。
func TestR4P2P7DeleteSourceHealthyReferencedStillBlocked(t *testing.T) {
	h, r, src, rowID := r4p2p7SeedSourceWithHealthyInbound(t)
	refID := r4p2p7SeedReferrer(t, r, "r4p2-7-ref", "198.51.100.44", 24444, rowID)

	out := r3b9Call(t, h.remoteSourceDelete, `{"id":`+jsonID(src.ID)+`,"keepNodes":false}`)
	if out.Code == 0 {
		t.Fatalf("source delete must be blocked while its healthy inbound is referenced, got %+v", out)
	}
	if !strings.Contains(out.Msg, "正被") || strings.Contains(out.Msg, "Internal error") {
		t.Fatalf("block message must name the referrer, got %+v", out)
	}
	if got, _ := r.GetRemoteSource(src.ID); got == nil {
		t.Fatalf("source must survive a blocked delete")
	}
	if row, _ := r.GetNodeInboundRaw(rowID); row == nil {
		t.Fatalf("referenced inbound must survive a blocked delete")
	}
	if row, _ := r.GetNodeInboundRaw(refID); row == nil {
		t.Fatalf("referrer must survive a blocked delete")
	}
}

// TestR4P2P7DeleteSourceHealthyUnchanged 是无坏行时的删除对照：
// 无引用的健康来源删除成功，源与行一起消失。
func TestR4P2P7DeleteSourceHealthyUnchanged(t *testing.T) {
	h, r, src, rowID := r4p2p7SeedSourceWithHealthyInbound(t)

	out := r3b9Call(t, h.remoteSourceDelete, `{"id":`+jsonID(src.ID)+`,"keepNodes":false}`)
	if out.Code != 0 {
		t.Fatalf("healthy source delete must succeed, got %+v", out)
	}
	if got, _ := r.GetRemoteSource(src.ID); got != nil {
		t.Fatalf("source must be deleted")
	}
	if row, _ := r.GetNodeInboundRaw(rowID); row != nil {
		t.Fatalf("healthy inbound must be deleted with the source")
	}
}
