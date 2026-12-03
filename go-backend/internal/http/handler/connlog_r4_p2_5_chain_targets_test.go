package handler

import (
	"strings"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// R4-P2-5：connlogChainTargetInboundIDs 曾用解密版全表读
// ListNodeInbounds()——只消费 OutboundID 与分流规则 ID（全是明
// 文字段），却一行坏就整单失败：坏行在 A 节点，B 节点健康内核
// 的下发渲染也被拖垮，且失败经 markRepoError 净化成通用"内部
// 错误"。修法：该处改走原始行 ListNodeInboundsRaw，只读 ID 关
// 系，不解密。下发 fail-closed 语义不变：坏行密文仍由
// buildKernelApplyPayload 的解密读拦下，绝不下发。

// r4p2p5CrossFixture 是双节点夹具：A 节点一行入站（key A 下加密）、
// B 节点一组健康链（source → target、direct 直连）与一个只被
// A 行指向的 target2。bad=true 时换 key B，只让 A 行解不开。
type r4p2p5CrossFixture struct {
	h         *Handler
	r         *repo.Repository
	nodeA     int64
	nodeB     int64
	kernelA   *model.NodeKernel
	kernelB   *model.NodeKernel
	badID     int64
	targetID  int64
	sourceID  int64
	directID  int64
	target2ID int64
}

func r4p2p5SeedCrossNode(t *testing.T, bad bool) r4p2p5CrossFixture {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r4p2-5-cross.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r4p2-5-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")

	nodeA := seedRelayTargetNode(t, r, "r4p2-5-node-a", "198.51.100.31")
	kernelA := seedChainKernel(t, r, nodeA, kernel.TypeXray)
	// A 行先以 key A 加密落库；bad 时随后换 key B，只它解不开。
	badRow := seedChainInbound(t, r, kernelA, "r4p2-5-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24431,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	if bad {
		cb, err := security.NewAESCrypto("r4p2-5-test-key-b-9876543210fedcba")
		if err != nil {
			t.Fatal(err)
		}
		r.SetInboundSecretCrypto(cb)
	}

	nodeB := seedRelayTargetNode(t, r, "r4p2-5-node-b", "198.51.100.32")
	kernelB := seedChainKernel(t, r, nodeB, kernel.TypeXray)
	vless := func(port int) kernel.Inbound {
		return kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: port,
			Security: kernel.Security{Type: kernel.SecurityNone}}
	}
	target := seedChainInbound(t, r, kernelB, "r4p2-5-target", vless(8443), 0)
	source := seedChainInbound(t, r, kernelB, "r4p2-5-source", vless(8445), target.ID)
	direct := seedChainInbound(t, r, kernelB, "r4p2-5-direct", vless(8444), 0)
	target2 := seedChainInbound(t, r, kernelB, "r4p2-5-target2", vless(8446), 0)
	// 坏行自身的明文链向关系：target2 只被 A 行指向。OutboundID
	// 是明文列，SQL 直写即可，不碰密文。
	if err := r.DB().Exec(`UPDATE node_inbound SET outbound_id = ? WHERE id = ?`, target2.ID, badRow.ID).Error; err != nil {
		t.Fatal(err)
	}
	if bad {
		if _, err := r.GetNodeInbound(badRow.ID); err == nil {
			t.Fatal("seeded A row must be undecryptable after the key swap")
		}
	}
	return r4p2p5CrossFixture{h: h, r: r, nodeA: nodeA, nodeB: nodeB,
		kernelA: kernelA, kernelB: kernelB, badID: badRow.ID,
		targetID: target.ID, sourceID: source.ID, directID: direct.ID, target2ID: target2.ID}
}

func r4p2p5AssertChainTargets(t *testing.T, got map[int64]bool, want ...int64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("chain-target set = %v, want exactly %v", got, want)
	}
	for _, id := range want {
		if !got[id] {
			t.Fatalf("chain-target set = %v, want it to contain %d", got, id)
		}
	}
}

// (a) 跨节点主测：坏行在 A 节点，B 节点健康内核的链式归属查询
// 仍须返回正确 ID 关系——这是 P2-7 单测缺失的用例。本测只断言
// connlogChainTargetInboundIDs 本身；B 核端到端下发另有下游全
// 表解密读（见本函数末尾注释），不在本处修的范围内。
func TestR4P2P5BadRowOnOtherNodeChainTargetsStillResolve(t *testing.T) {
	f := r4p2p5SeedCrossNode(t, true)

	// 对照：解密版全表读仍被同一坏行堵死——若它不报错，本测就
	// 测不到这个 bug。
	if _, err := f.r.ListNodeInbounds(); err == nil {
		t.Fatal("control: decrypted full-table read must fail while the bad row exists, otherwise this test cannot prove the fix")
	}

	ids, err := f.h.connlogChainTargetInboundIDs()
	if err != nil {
		t.Fatalf("chain-target lookup must survive a bad row on another node, got %v", err)
	}
	// target 经 B 的健康 source 指向，target2 只经 A 的坏行指向
	// （其 OutboundID 是明文，原始行照常可读）——两者都在集内。
	r4p2p5AssertChainTargets(t, ids, f.targetID, f.target2ID)

	// 注意（不在本处修的范围，报给上游定夺）：本函数修好后，B 核
	// 端到端下发仍会在下游另一处全表解密读停下——
	// rawActiveUsersByInbound（subscription.go:437）同样用解密版
	// ListNodeInbounds()，而每库都有的默认活跃分享订阅"我的订
	// 阅"（SourceAll=1）会触发它；它只消费 ID/CompanionOf/
	// SourceID（subInboundIDs），与本处同属"只吃 ID 关系却走解
	// 密全表读"的机制族，但是另一个调用点，需另行定夺，不在本
	// 修复员"只修这一处"的范围内改动。故此处不断言 B 核端到端
	// 下发成功，只断言本函数的 ID 关系查询本身已不再被坏行拖垮。
}

// r4p2p5SeedSameNode 是同节点夹具：坏行与健康链（source →
// target、direct）同核同节点。
func r4p2p5SeedSameNode(t *testing.T) (h *Handler, r *repo.Repository, k *model.NodeKernel, badID, targetID int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r4p2-5-same.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r4p2-5-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h = New(r, "unit-test-secret")

	nodeID := seedRelayTargetNode(t, r, "r4p2-5-node-same", "198.51.100.33")
	k = seedChainKernel(t, r, nodeID, kernel.TypeXray)
	badRow := seedChainInbound(t, r, k, "r4p2-5-bad-same", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24432,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	cb, err := security.NewAESCrypto("r4p2-5-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	vless := func(port int) kernel.Inbound {
		return kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: port,
			Security: kernel.Security{Type: kernel.SecurityNone}}
	}
	target := seedChainInbound(t, r, k, "r4p2-5-target-same", vless(8443), 0)
	seedChainInbound(t, r, k, "r4p2-5-source-same", vless(8445), target.ID)
	seedChainInbound(t, r, k, "r4p2-5-direct-same", vless(8444), 0)
	if _, err := r.GetNodeInbound(badRow.ID); err == nil {
		t.Fatal("seeded row must be undecryptable after the key swap")
	}
	return h, r, k, badRow.ID, target.ID
}

// (b) 同节点回归：坏行与健康链同节点时，链式归属查询同样不被
// 坏行拖垮；但本核下发仍 fail-closed（坏行密文绝不推出去），
// 回执仍按 R3-P2-7 口径点名密钥问题——只修查询面，不改下发语义。
func TestR4P2P5BadRowOnSameNodeChainTargetsStillResolve(t *testing.T) {
	h, _, k, _, targetID := r4p2p5SeedSameNode(t)

	ids, err := h.connlogChainTargetInboundIDs()
	if err != nil {
		t.Fatalf("chain-target lookup must survive a bad row on the same node, got %v", err)
	}
	r4p2p5AssertChainTargets(t, ids, targetID)

	if _, _, err := h.buildKernelApplyPayload(k); err == nil {
		t.Fatal("same-node kernel push with a bad row must still fail closed")
	} else if !strings.Contains(err.Error(), "密钥") || !strings.Contains(err.Error(), "坏行表") {
		t.Fatalf("same-node push failure must still name the key problem, got %v", err)
	}
}

// (c) 无坏行对照：行为不变——同一夹具不换密钥时，链式归属集
// 与修前完全一致（target 经健康 source 指向，target2 经健康
// A 行指向）。
func TestR4P2P5HealthyChainTargetsUnchanged(t *testing.T) {
	f := r4p2p5SeedCrossNode(t, false)

	if _, err := f.r.ListNodeInbounds(); err != nil {
		t.Fatalf("healthy fixture must decrypt cleanly, got %v", err)
	}
	ids, err := f.h.connlogChainTargetInboundIDs()
	if err != nil {
		t.Fatal(err)
	}
	r4p2p5AssertChainTargets(t, ids, f.targetID, f.target2ID)
}
