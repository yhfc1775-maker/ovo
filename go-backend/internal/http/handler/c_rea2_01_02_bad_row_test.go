package handler

import (
	"bytes"
	"fmt"
	"log"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// C-REA2-01（复审 2，P2）：下发渲染的伴生源头启用门只消费
// CompanionOf/Enabled（明文列），却用严格版同节点读——节点上某核
// 一行入站密钥坏掉，该节点其他健康内核的配置也推不下去。
// C-REA2-02（复审 2，P3）：内核版本门只消费版本门明文字段，却用
// 严格版同核读——坏行在时换版直接 500。
// 本文件钉住修复后的行为：两处切原始行后坏行不再堵死任何一面；
// JSON 损坏的行在版本门里跳过并在日志里点名。
// C-REA1-04（复审 1，P3，同族 sweep 带入）：计量清理只消费
// ID/NodeID/CompanionOf，却用严格版 ListCompanionInbounds——一行
// 坏伴生行让整轮清理 return；切原始行后清理不再被坏行堵死。

// cRea201Fixture 是两核一节点：主核 A 有一行坏密钥入站（Reality
// 私钥在密钥 A 下落库后换密钥 B），伴生核 B 健康、带一行伴生入站
// （源头是主核上的好行）。
type cRea201Fixture struct {
	h        *Handler
	r        *repo.Repository
	nodeID   int64
	kernelA  *model.NodeKernel
	kernelB  *model.NodeKernel
	badID    int64
	originID int64
	goodID   int64
	compID   int64
}

func cRea201Setup(t *testing.T) *cRea201Fixture {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/c-rea2-01.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("c-rea2-01-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "crea201-node", "198.51.100.51")
	kA := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	// 坏行：Reality 私钥在密钥 A 下落库。
	bad := seedChainInbound(t, r, kA, "crea201-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "bad.example.com"},
	}, 0)
	// 密钥丢失：换成另一把密钥，坏行的 reality 私钥再也解不开。
	cb, err := security.NewAESCrypto("c-rea2-01-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	// 好源头（密钥 B 下落库）。
	origin := seedChainInbound(t, r, kA, "crea201-origin", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "origin.example.com"},
	}, 0)
	kB := seedChainKernel(t, r, nodeID, kernel.TypeSingbox)
	good := seedChainInbound(t, r, kB, "crea201-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8444,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	comp := seedChainInbound(t, r, kB, "crea201-comp", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8445,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	comp.CompanionOf = origin.ID
	comp.UpdatedTime = time.Now().UnixMilli()
	if err := r.SaveNodeInbound(comp); err != nil {
		t.Fatal(err)
	}
	// 前置条件：严格版同节点读必须真的失败，原始行必须全在。
	if _, err := r.ListNodeInboundsByNode(nodeID); err == nil {
		t.Fatal("seeded row must break the decrypting list after the key swap")
	}
	raw, err := r.ListNodeInboundsByNodeRaw(nodeID)
	if err != nil || len(raw) != 4 {
		t.Fatalf("raw list must return all rows, got %d err=%v", len(raw), err)
	}
	return &cRea201Fixture{h: h, r: r, nodeID: nodeID, kernelA: kA, kernelB: kB,
		badID: bad.ID, originID: origin.ID, goodID: good.ID, compID: comp.ID}
}

// cRea201PayloadPorts 从 KernelApply 载荷的 config.json 里取渲染出的
// sing-box 入站监听端口集。
func cRea201PayloadPorts(t *testing.T, payload map[string]interface{}) map[int]bool {
	t.Helper()
	cfg := payloadConfigJSON(t, payload)
	list, _ := cfg["inbounds"].([]interface{})
	out := map[int]bool{}
	for _, item := range list {
		m, _ := item.(map[string]interface{})
		if p, ok := m["listen_port"].(float64); ok {
			out[int(p)] = true
		}
	}
	return out
}

func TestCRea201CompanionGateBadRowDoesNotBlock(t *testing.T) {
	fx := cRea201Setup(t)

	// 伴生核下发：主核有坏行也不得堵死；伴生行源头启用，须渲染。
	payload, _, err := fx.h.buildKernelApplyPayload(fx.kernelB)
	if err != nil {
		t.Fatalf("companion kernel apply must not fail on another kernel's bad row: %v", err)
	}
	ports := cRea201PayloadPorts(t, payload)
	if !ports[8444] || !ports[8445] {
		t.Fatalf("payload must carry the good inbound and the companion (origin enabled), got ports %v", ports)
	}

	// 源头停用后重推：伴生行须被启用门拦下，好行不受影响。
	if err := fx.r.DB().Model(&model.NodeInbound{}).Where("id = ?", fx.originID).Update("enabled", 0).Error; err != nil {
		t.Fatal(err)
	}
	payload, _, err = fx.h.buildKernelApplyPayload(fx.kernelB)
	if err != nil {
		t.Fatalf("companion kernel apply must not fail after the origin is disabled: %v", err)
	}
	ports = cRea201PayloadPorts(t, payload)
	if !ports[8444] || ports[8445] {
		t.Fatalf("disabled origin must gate out the companion only, got ports %v", ports)
	}
}

func TestCRea202VersionGateBadRowDoesNotBlock(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-rea2-02.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("c-rea2-02-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "crea202-node", "198.51.100.52")
	k := seedChainKernel(t, r, nodeID, kernel.TypeSingbox)
	// 坏行：Reality 私钥在密钥 A 下落库。
	bad := seedChainInbound(t, r, k, "crea202-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "bad.example.com"},
	}, 0)
	// 密钥丢失：换成另一把密钥，坏行的 reality 私钥再也解不开。
	cb, err := security.NewAESCrypto("c-rea2-02-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	good := seedChainInbound(t, r, k, "crea202-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	// 前置条件：严格版同核读必须真的失败。
	if _, err := r.ListNodeInboundsByKernel(k.ID); err == nil {
		t.Fatal("seeded row must break the decrypting list after the key swap")
	}
	// 达标版本换版：坏行在也不得 500。
	if err := h.checkKernelVersionGates(k.ID, kernel.TypeSingbox, "1.14.4"); err != nil {
		t.Fatalf("version gate must not fail on a bad row: %v", err)
	}
	// 正例防过修：真不达标的门仍须拦（AnyTLS 在 sing-box 1.11 上）。
	anytls := seedChainInbound(t, r, k, "crea202-anytls", kernel.Inbound{
		Protocol: kernel.ProtocolAnyTLS, Port: 8444,
		Security: kernel.Security{Type: kernel.SecurityTLS, SNI: "www.bing.com", CertMode: kernel.CertModeSelf},
		Settings: kernel.Settings{Password: "anytls-secret"},
	}, 0)
	if err := h.checkKernelVersionGates(k.ID, kernel.TypeSingbox, "1.11"); err == nil {
		t.Fatal("version gate must still reject AnyTLS on sing-box 1.11")
	} else if !strings.Contains(err.Error(), "crea202-anytls") || !strings.Contains(err.Error(), "AnyTLS 需要 sing-box 1.12 及以上") {
		t.Fatalf("gate refusal must name the inbound and the gate, got %q", err.Error())
	}
	_ = bad
	_ = good
	_ = anytls
}

// TestCRea202VersionGateCorruptRowSkippedAndNamed 钉住跳过口径：存量
// JSON 损坏的行（连 inboundFromModel 都过不了）在版本门里跳过并在
// 日志里点名，好行不受影响，换版不失败。
func TestCRea202VersionGateCorruptRowSkippedAndNamed(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-rea2-02-corrupt.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "crea202-corrupt-node", "198.51.100.53")
	k := seedChainKernel(t, r, nodeID, kernel.TypeSingbox)
	good := seedChainInbound(t, r, k, "crea202-corrupt-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	corrupt := seedChainInbound(t, r, k, "crea202-corrupt-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8444,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	// 直接写坏 security JSON（不走加密写面，与密钥无关）。
	if err := r.DB().Model(&model.NodeInbound{}).Where("id = ?", corrupt.ID).Update("security", "{broken").Error; err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(saved) })

	if err := h.checkKernelVersionGates(k.ID, kernel.TypeSingbox, "1.14.4"); err != nil {
		t.Fatalf("version gate must not fail on a corrupt row: %v", err)
	}
	if !strings.Contains(buf.String(), fmt.Sprintf("inbound %d", corrupt.ID)) {
		t.Fatalf("skipped row must be named in the log, got %q", buf.String())
	}
	_ = good
}

// TestCRea104StaleCompanionCleanupBadRowDoesNotBlock 钉住 C-REA1-04
// 同族 sweep：一行坏伴生行不得让整轮计量清理 return，好坏伴生行
// 都须被清理，源头行须保留。
func TestCRea104StaleCompanionCleanupBadRowDoesNotBlock(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c-rea1-04.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("c-rea1-04-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "crea104-node", "198.51.100.54")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	// companion_of 有唯一约束，一源只能有一行伴生——坏行与好行各挂
	// 一个源头。
	origin := seedChainInbound(t, r, k, "crea104-origin", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8443,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	origin2 := seedChainInbound(t, r, k, "crea104-origin2", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8446,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	// 坏伴生行：Reality 私钥在密钥 A 下落库。
	badComp := seedChainInbound(t, r, k, "crea104-badcomp", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Listen: "::", Port: 8444,
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityReality, SNI: "badcomp.example.com"},
	}, 0)
	badComp.CompanionOf = origin.ID
	badComp.UpdatedTime = time.Now().UnixMilli()
	if err := r.SaveNodeInbound(badComp); err != nil {
		t.Fatal(err)
	}
	// 密钥丢失：换成另一把密钥，坏伴生行的 reality 私钥再也解不开。
	cb, err := security.NewAESCrypto("c-rea1-04-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	goodComp := seedChainInbound(t, r, k, "crea104-goodcomp", kernel.Inbound{
		Protocol: kernel.ProtocolShadowsocks, Listen: "::", Port: 8445,
		Settings: kernel.Settings{Method: "aes-256-gcm", Password: "testpassword123456"},
	}, 0)
	goodComp.CompanionOf = origin2.ID
	goodComp.UpdatedTime = time.Now().UnixMilli()
	if err := r.SaveNodeInbound(goodComp); err != nil {
		t.Fatal(err)
	}
	// 前置条件：严格版伴生读必须真的失败。
	if _, err := r.ListCompanionInbounds(); err == nil {
		t.Fatal("seeded row must break the decrypting companion list after the key swap")
	}

	h.cleanupStaleCompanions()

	// 两行伴生行都须被清理（原始行读，不经解密判定存亡）。
	if got, err := r.GetNodeInboundRaw(badComp.ID); err != nil || got != nil {
		t.Fatalf("bad companion row must be removed by the cleanup, got %+v err=%v", got, err)
	}
	if got, err := r.GetNodeInboundRaw(goodComp.ID); err != nil || got != nil {
		t.Fatalf("good companion row must be removed by the cleanup, got %+v err=%v", got, err)
	}
	// 两行源头都须保留。
	if got, err := r.GetNodeInboundRaw(origin.ID); err != nil || got == nil {
		t.Fatalf("origin row must survive the cleanup, got %+v err=%v", got, err)
	}
	if got, err := r.GetNodeInboundRaw(origin2.ID); err != nil || got == nil {
		t.Fatalf("second origin row must survive the cleanup, got %+v err=%v", got, err)
	}
}
