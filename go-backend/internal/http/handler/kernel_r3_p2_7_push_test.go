package handler

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// R3-P2-7：同核一个坏行拖垮整个内核下发——fail-closed 本身是对
// 的（坏行密文绝不推出去），修法只改失败回执：点名是某行入站密
// 钥解不开致整核暂停，并指去入站页坏行表删除或重录后恢复。下发
// 成功路径与 fail-closed 语义不变。

// r3p2p7KernelOfBadRow 取坏行所属内核记录。
func r3p2p7KernelOfBadRow(t *testing.T, r *repo.Repository, id int64) *model.NodeKernel {
	t.Helper()
	raw, err := r.GetNodeInboundRaw(id)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	k, err := r.GetNodeKernel(raw.KernelID)
	if err != nil || k == nil {
		t.Fatalf("kernel of bad row: %v", err)
	}
	return k
}

func TestR3P2P7BadInboundKernelPushNamesKeyProblem(t *testing.T) {
	h, r, id := r2p2p3SeedBadInbound(t)
	k := r3p2p7KernelOfBadRow(t, r, id)
	raw, err := r.GetNodeInboundRaw(id)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	if raw.Settings == "" || raw.Security == "" {
		t.Fatal("seeded bad row must carry ciphertext to prove the receipt leaks none of it")
	}

	// 反面：同核有坏行，下发失败、payload 为空（fail-closed，什
	// 么都没推出去），回执点名密钥问题并给出坏行表逃生口。
	payload, hash, err := h.buildKernelApplyPayload(k)
	if err == nil {
		t.Fatal("buildKernelApplyPayload with a bad row in the kernel must fail closed")
	}
	if payload != nil || hash != "" {
		t.Fatalf("fail-closed push must return no payload/hash, got payload=%v hash=%q", payload, hash)
	}
	msg := err.Error()
	for _, want := range []string{"密钥", "坏行表", "删除或重录", fmt.Sprintf("#%d", id)} {
		if !strings.Contains(msg, want) {
			t.Fatalf("push failure receipt must name %q, got %q", want, msg)
		}
	}
	for _, leak := range []string{"Internal error", "内部错误", raw.Settings, raw.Security} {
		if strings.Contains(msg, leak) {
			t.Fatalf("push failure receipt must not contain %q, got %q", leak, msg)
		}
	}
	// 回执通道：错误未经仓储标记，batchFailureErr（last_error）
	// 与 pushFailureMsg（用户回执）都须原样保留点名文案，而不
	// 是净化成通用"内部错误"/光秃前缀。
	if got := batchFailureErr(err).Error(); !strings.Contains(got, "密钥") || !strings.Contains(got, "坏行表") {
		t.Fatalf("batchFailureErr must keep the named receipt, got %q", got)
	}
	if got := pushFailureMsg("已保存，但下发到节点失败", err); !strings.Contains(got, "密钥") || !strings.Contains(got, "坏行表") {
		t.Fatalf("pushFailureMsg must keep the named receipt, got %q", got)
	}

	// 逃生口：删掉坏行后同一内核下发恢复（回执承诺的"恢复后重
	// 新下发"须真实成立）。
	body, _ := json.Marshal(map[string]interface{}{"id": id})
	if out := r2p2p3Post(t, h, h.inboundDelete, "/api/v1/inbound/delete", string(body)); out.Code != 0 {
		t.Fatalf("inboundDelete of the bad row must succeed, got %+v", out)
	}
	if _, _, err := h.buildKernelApplyPayload(k); err != nil {
		t.Fatalf("push must recover after deleting the bad row, got %v", err)
	}
}

func TestR3P2P7BadInboundOtherKernelStillNamesKeyProblem(t *testing.T) {
	// 同节点他核坏行堵住本次渲染（originEnabled 全表读）时，回
	// 执同样点名密钥问题，不报通用"查询节点入站失败"。
	h, r, id := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(id)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	other := seedChainKernel(t, r, raw.NodeID, kernel.TypeXray)
	if _, _, err := h.buildKernelApplyPayload(other); err == nil {
		t.Fatal("push of a sibling kernel must fail while a bad row sits on the node")
	} else if !strings.Contains(err.Error(), "密钥") || !strings.Contains(err.Error(), "坏行表") ||
		strings.Contains(err.Error(), "查询节点入站失败") {
		t.Fatalf("sibling-kernel push failure must name the key problem, got %v", err)
	}
}

func TestR3P2P7HealthyKernelPushUnchanged(t *testing.T) {
	// 正面对照：无坏行时下发行为不变，健康行内容原样渲染。
	r, err := repo.Open(t.TempDir() + "/r3p2-7-healthy.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r3p2-7-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "r3p2-7-node", "198.51.100.23")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	row := seedChainInbound(t, r, k, "r3p2-7-healthy", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24433,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	payload, hash, err := h.buildKernelApplyPayload(k)
	if err != nil {
		t.Fatalf("healthy kernel push must succeed, got %v", err)
	}
	if payload == nil || hash == "" {
		t.Fatalf("healthy push must return a payload and hash, got payload=%v hash=%q", payload, hash)
	}
	ports, ok := payload["ports"].([]map[string]interface{})
	if !ok || len(ports) != 1 {
		t.Fatalf("healthy push ports = %#v, want exactly the healthy row", payload["ports"])
	}
	if ports[0]["inboundId"] != row.ID || ports[0]["port"] != 24433 {
		t.Fatalf("healthy push ports = %#v, want inboundId=%d port=24433", ports, row.ID)
	}
	// 健康行内容不变：渲染产物里仍是该行的 UUID 与端口。
	raw, _ := json.Marshal(payload)
	if !strings.Contains(string(raw), "11111111-2222-3333-4444-555555555555") || !strings.Contains(string(raw), "24433") {
		t.Fatalf("healthy push payload must still carry the healthy row, got %s", raw)
	}
}
