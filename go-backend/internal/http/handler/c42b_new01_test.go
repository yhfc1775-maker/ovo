package handler

import (
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// C42B-NEW-01：导入 VLESS-ENC 节点的 Extra 损坏（截断 JSON）时，
// importedProxy 静默返回 nil，inboundRowHasENC 经 Settings 回落恒判
// false，版本门在换版扫描、保存期链式校验、下发渲染三处齐放行。
// 以下三面必须全部 fail-closed：损坏的 Extra 是"未知"，不是"非加密"。

func seedC42BDamagedImportedVLESS(t *testing.T, r *repo.Repository, name, host string) *model.NodeInbound {
	t.Helper()
	row := model.NodeInbound{Name: name, Protocol: kernel.ProtocolVLESS, Listen: host, Port: 443,
		ShareHost: host, Extra: `{"type": "vless", "encryption": `, Enabled: 1,
		CreatedTime: time.Now().UnixMilli(), UpdatedTime: time.Now().UnixMilli()}
	if err := r.CreateNodeInbound(&row); err != nil {
		t.Fatal(err)
	}
	return &row
}

// seedC42BPlainImportedSS 是旧格式导入行（Extra 为空、无 proxy 形态）：
// 不是损坏，不得被 fail-closed 误伤。
func seedC42BPlainImportedSS(t *testing.T, r *repo.Repository, name, host string) *model.NodeInbound {
	t.Helper()
	row := model.NodeInbound{Name: name, Protocol: kernel.ProtocolShadowsocks, Listen: host, Port: 443,
		ShareHost: host, Extra: "", Enabled: 1,
		CreatedTime: time.Now().UnixMilli(), UpdatedTime: time.Now().UnixMilli()}
	if err := r.CreateNodeInbound(&row); err != nil {
		t.Fatal(err)
	}
	return &row
}

// ① 换版面：经损坏 Extra 的导入 VLESS 节点出站的内核，降级装
// Xray 25.5.0 被拒；损坏判定本身与版本无关（25.9.5 扫描面不拦，
// 因为该面只拦旧版——损坏行在保存/下发面另有 chainEndpoint 拦）。
func TestC42BDamagedImportedENCVersionGateScan(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c42b-scan.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	front := seedRelayTargetNode(t, r, "c42b-front", "198.51.100.41")
	frontXray := seedB8Kernel(t, r, front, kernel.TypeXray, "25.9.5")
	damaged := seedC42BDamagedImportedVLESS(t, r, "c42b-imported-dmg", "198.51.100.99")
	seedChainInbound(t, r, frontXray, "c42b-entry", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 24443,
		Security: kernel.Security{Type: kernel.SecurityNone}}, damaged.ID)

	if !h.inboundRowHasENC(damaged) {
		t.Fatal("damaged-Extra imported VLESS row must read as ENC (fail-closed), got false")
	}
	if err := h.checkKernelVersionGates(frontXray.ID, kernel.TypeXray, "25.5.0"); err == nil || !strings.Contains(err.Error(), "25.9.5") {
		t.Fatalf("gate scan must refuse downgrade to 25.5.0 via damaged ENC target, got %v", err)
	}
	if err := h.checkKernelVersionGates(frontXray.ID, kernel.TypeXray, "25.9.5"); err != nil {
		t.Fatalf("gate scan must accept the chain on 25.9.5: %v", err)
	}

	// 旧格式导入行（Extra 为空）不判 ENC，换版不被误伤。
	plain := seedC42BPlainImportedSS(t, r, "c42b-imported-plain", "198.51.100.98")
	if h.inboundRowHasENC(plain) {
		t.Fatal("empty-Extra imported SS row must not read as ENC")
	}
	if importedProxyDamaged(plain) {
		t.Fatal("empty Extra is the legitimate pre-proxy format, not damage")
	}
	if _, err := h.chainEndpoint(plain, front); err != nil {
		t.Fatalf("empty-Extra imported row must still resolve an endpoint: %v", err)
	}
}

// ② 保存面：把链式出站指向损坏 Extra 的导入 VLESS 节点，保存被拒，
// 且文案点名该节点、不含解析原文；该拒绝与版本无关（25.9.5 下同拒，
// 因为节点本身无法拨号，不只是版本门）。
func TestC42BDamagedImportedENCSaveRefused(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c42b-save.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	front := seedRelayTargetNode(t, r, "c42b-front", "198.51.100.42")
	frontXray := seedB8Kernel(t, r, front, kernel.TypeXray, "25.5.0")
	damaged := seedC42BDamagedImportedVLESS(t, r, "c42b-imported-dmg", "198.51.100.99")
	entry := seedChainInbound(t, r, frontXray, "c42b-entry", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 24443,
		Security: kernel.Security{Type: kernel.SecurityNone}}, 0)

	out := b6SaveUpdate(t, h, entry, func(req *inboundRequest) { req.OutboundID = damaged.ID })
	if out.Code == 0 || !strings.Contains(out.Msg, "c42b-imported-dmg") || !strings.Contains(out.Msg, "损坏") {
		t.Fatalf("save chaining to a damaged-Extra imported node must be refused naming the node, got %+v", out)
	}
	if strings.Contains(out.Msg, "encryption") || strings.Contains(out.Msg, "unexpected end") {
		t.Fatalf("refusal must not echo raw parse detail, got %q", out.Msg)
	}

	// 升到 25.9.5 后仍拒：chainEndpoint 的损坏拒绝与版本无关。
	if err := r.UpdateNodeKernelFields(frontXray.ID, map[string]interface{}{"version": "25.9.5"}); err != nil {
		t.Fatal(err)
	}
	out = b6SaveUpdate(t, h, entry, func(req *inboundRequest) { req.OutboundID = damaged.ID })
	if out.Code == 0 || !strings.Contains(out.Msg, "损坏") {
		t.Fatalf("save must still refuse the damaged target on 25.9.5, got %+v", out)
	}
}

// ③ 下发面：存量脏组合（保存期未拦住）在 buildKernelApplyPayload
// 整单拒绝，文案点名该节点、不含解析原文。
func TestC42BDamagedImportedENCApplyRefused(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/c42b-apply.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	front := seedRelayTargetNode(t, r, "c42b-front", "198.51.100.43")
	frontXray := seedB8Kernel(t, r, front, kernel.TypeXray, "25.5.0")
	damaged := seedC42BDamagedImportedVLESS(t, r, "c42b-imported-dmg", "198.51.100.99")
	// 直接落库绕过保存期校验。
	seedChainInbound(t, r, frontXray, "c42b-entry", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 24443,
		Security: kernel.Security{Type: kernel.SecurityNone}}, damaged.ID)

	if _, _, err := h.buildKernelApplyPayload(frontXray); err == nil ||
		!strings.Contains(err.Error(), "c42b-imported-dmg") || !strings.Contains(err.Error(), "损坏") {
		t.Fatalf("apply payload must refuse the chain via the damaged-Extra imported node, got %v", err)
	} else if strings.Contains(err.Error(), "encryption") || strings.Contains(err.Error(), "unexpected end") {
		t.Fatalf("apply refusal must not echo raw parse detail, got %q", err.Error())
	}
}
