package handler

import (
	"encoding/json"
	"strings"
	"testing"

	"go-backend/internal/kernel"
)

// C-C2-01：IX 专线禁 TLS——节点 IX 标记默认关；标记后隧道写面
// 拒绝 TLS 系段协议、入站写面与下发面拒绝 security != none，
// VLESS 加密（security none）不受影响。

func ixType2TunnelPayload(name string) map[string]interface{} {
	return map[string]interface{}{
		"name": "ix-" + name, "type": 2, "status": 1,
		"inNodeId":   []map[string]interface{}{{"nodeId": 10, "protocol": "tls"}},
		"chainNodes": []interface{}{[]map[string]interface{}{{"nodeId": 12, "protocol": "tls"}}},
		"outNodeId":  []map[string]interface{}{{"nodeId": 11, "protocol": "tls"}},
	}
}

func TestIXMarkedNodeRejectsTLSTunnelCreate(t *testing.T) {
	h := setupK9Handler(t)
	if err := h.repo.UpdateNodeIsIX(12, 1); err != nil {
		t.Fatalf("mark chain node IX: %v", err)
	}
	env := k9Post(t, h, h.tunnelCreate, "/api/v1/tunnel/create", ixType2TunnelPayload("create"))
	if env.Code == 0 {
		t.Fatalf("TLS tunnel over an IX-marked node must be rejected, got code 0")
	}
	if !strings.Contains(env.Msg, "IX 专线") {
		t.Fatalf("rejection must name the IX line, got msg=%q", env.Msg)
	}
	if _, _, count := k9TunnelRow(t, h, "ix-create"); count != 0 {
		t.Fatalf("rejected create leaked a tunnel row")
	}
}

func TestUnmarkedNodeAllowsTLSTunnelCreate(t *testing.T) {
	h := setupK9Handler(t)
	env := k9Post(t, h, h.tunnelCreate, "/api/v1/tunnel/create", ixType2TunnelPayload("create-ok"))
	if env.Code != 0 {
		t.Fatalf("TLS tunnel without any IX-marked node must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	if _, _, count := k9TunnelRow(t, h, "ix-create-ok"); count != 1 {
		t.Fatalf("tunnel must be persisted, got %d rows", count)
	}
}

func TestIXMarkedNodeRejectsTLSTunnelUpdate(t *testing.T) {
	h := setupK9Handler(t)
	seedK9Type2Tunnel(t, h, 88, "ix-upd", 36008, 35009)
	if err := h.repo.UpdateNodeIsIX(11, 1); err != nil {
		t.Fatalf("mark exit node IX: %v", err)
	}
	env := k9Post(t, h, h.tunnelUpdate, "/api/v1/tunnel/update", map[string]interface{}{
		"id": 88, "name": "ix-upd-renamed", "type": 2, "status": 1, "flow": 1, "trafficRatio": 1,
		"inNodeId":   []map[string]interface{}{{"nodeId": 10, "protocol": "tls"}},
		"chainNodes": []interface{}{[]map[string]interface{}{{"nodeId": 12, "protocol": "tls"}}},
		"outNodeId":  []map[string]interface{}{{"nodeId": 11, "protocol": "tls"}},
	})
	if env.Code == 0 {
		t.Fatalf("TLS tunnel update over an IX-marked node must be rejected, got code 0")
	}
	if !strings.Contains(env.Msg, "IX 专线") {
		t.Fatalf("rejection must name the IX line, got msg=%q", env.Msg)
	}
	var name string
	if err := h.repo.DB().Raw(`SELECT name FROM tunnel WHERE id = 88`).Scan(&name).Error; err != nil {
		t.Fatal(err)
	}
	if name != "ix-upd" {
		t.Fatalf("rejected update mutated the tunnel: name=%q", name)
	}
}

func TestIXMarkedNodeRejectsTCPOnlyTunnelUnaffected(t *testing.T) {
	h := setupK9Handler(t)
	if err := h.repo.UpdateNodeIsIX(12, 1); err != nil {
		t.Fatalf("mark chain node IX: %v", err)
	}
	payload := ixType2TunnelPayload("tcp-ok")
	payload["inNodeId"] = []map[string]interface{}{{"nodeId": 10, "protocol": "tcp"}}
	payload["chainNodes"] = []interface{}{[]map[string]interface{}{{"nodeId": 12, "protocol": "tcp"}}}
	payload["outNodeId"] = []map[string]interface{}{{"nodeId": 11, "protocol": "tcp"}}
	env := k9Post(t, h, h.tunnelCreate, "/api/v1/tunnel/create", payload)
	if env.Code != 0 {
		t.Fatalf("non-TLS tunnel over an IX-marked node must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
}

func ixInboundHandler(t *testing.T) *Handler {
	t.Helper()
	h := setupK9Handler(t)
	if err := h.repo.UpdateNodeIsIX(10, 1); err != nil {
		t.Fatalf("mark node IX: %v", err)
	}
	seedChainKernel(t, h.repo, 10, kernel.TypeXray)
	return h
}

func TestIXMarkedNodeRejectsTLSInbound(t *testing.T) {
	h := ixInboundHandler(t)
	out := callInboundSave(t, h, false, `{"nodeId":10,"kernelType":"xray","name":"ix-tls","protocol":"vless","port":8443,"security":{"type":"tls","sni":"example.com"}}`)
	if out.Code == 0 {
		t.Fatalf("TLS inbound on an IX-marked node must be rejected, got %+v", out)
	}
	if !strings.Contains(out.Msg, "IX 专线") {
		t.Fatalf("rejection must name the IX line, got msg=%q", out.Msg)
	}
	rows, err := h.repo.ListNodeInboundsByNode(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Fatalf("rejected inbound leaked %d rows", len(rows))
	}
}

func TestIXMarkedNodeRejectsRealityInbound(t *testing.T) {
	h := ixInboundHandler(t)
	out := callInboundSave(t, h, false, `{"nodeId":10,"kernelType":"xray","name":"ix-reality","protocol":"vless","port":8444,"security":{"type":"reality","sni":"example.com"}}`)
	if out.Code == 0 {
		t.Fatalf("Reality inbound on an IX-marked node must be rejected, got %+v", out)
	}
	if !strings.Contains(out.Msg, "IX 专线") {
		t.Fatalf("rejection must name the IX line, got msg=%q", out.Msg)
	}
}

func TestIXMarkedNodeAllowsVLESSEncInbound(t *testing.T) {
	h := ixInboundHandler(t)
	secret, err := kernel.GenerateEncryptionSecret(kernel.EncryptionAuthMLKEM)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(kernel.Settings{
		UUID:             "0b6e4c38-8f0e-4a3e-9d2d-7a1c2b3c4d5e",
		EncryptionAuth:   kernel.EncryptionAuthMLKEM,
		EncryptionSecret: secret,
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]interface{}{
		"nodeId": 10, "kernelType": "xray", "name": "ix-enc", "protocol": "vless", "port": 8445,
		"settings": json.RawMessage(settings),
		"security": map[string]interface{}{"type": "none"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out := callInboundSave(t, h, false, string(body))
	if out.Code != 0 {
		t.Fatalf("VLESS-encrypted (security none) inbound on an IX-marked node must succeed, got %+v", out)
	}
	rows, err := h.repo.ListNodeInboundsByNode(10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 inbound row, got %d", len(rows))
	}
}

// 下发面复检：绕开保存面直接落库的 TLS 入站，在 IX 节点上下发时
// 必须被拦；未标记节点照常下发。
func TestIXMarkedNodeApplyRefusesStoredTLSInbound(t *testing.T) {
	h := setupK9Handler(t)
	k := seedChainKernel(t, h.repo, 10, kernel.TypeXray)
	seedChainInbound(t, h.repo, k, "stored-tls", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 8443,
		Security: kernel.Security{Type: kernel.SecurityTLS, SNI: "example.com"},
	}, 0)
	if _, _, err := h.buildKernelApplyPayload(k); err != nil {
		t.Fatalf("stored TLS inbound must render on an unmarked node, got %v", err)
	}
	if err := h.repo.UpdateNodeIsIX(10, 1); err != nil {
		t.Fatalf("mark node IX: %v", err)
	}
	if _, _, err := h.buildKernelApplyPayload(k); err == nil {
		t.Fatalf("stored TLS inbound on an IX-marked node must be refused at apply time")
	} else if !strings.Contains(err.Error(), "IX 专线") {
		t.Fatalf("apply refusal must name the IX line, got %v", err)
	}
}

func TestNodeIXFlagRoundTrip(t *testing.T) {
	h := setupK9Handler(t)
	// 创建面：isIX 随创建落库。
	env := k9Post(t, h, h.nodeCreate, "/api/v1/node/create", map[string]interface{}{
		"name": "ix-node", "serverIp": "203.0.113.10", "isIX": true,
	})
	if env.Code != 0 {
		t.Fatalf("node create with isIX must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	var id int64
	if err := h.repo.DB().Raw(`SELECT id FROM node WHERE name = 'ix-node'`).Scan(&id).Error; err != nil {
		t.Fatal(err)
	}
	rec, err := h.repo.GetNodeRecord(id)
	if err != nil || rec == nil {
		t.Fatalf("load created node: %v %+v", err, rec)
	}
	if rec.IsIX != 1 {
		t.Fatalf("created node IsIX = %d, want 1", rec.IsIX)
	}
	// 列表面：isIX 随 node/list 下发。
	items, err := h.repo.ListNodesPage(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range items {
		if item["id"] == id {
			found = true
			if item["isIX"] != 1 {
				t.Fatalf("list isIX = %v, want 1", item["isIX"])
			}
		}
	}
	if !found {
		t.Fatalf("created node missing from node list")
	}
	// 更新面：presence 口径，未传保持、传 false 即关。
	env = k9Post(t, h, h.nodeUpdate, "/api/v1/node/update", map[string]interface{}{
		"id": id, "isIX": false,
	})
	if env.Code != 0 {
		t.Fatalf("node update clearing isIX must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	rec, err = h.repo.GetNodeRecord(id)
	if err != nil || rec == nil {
		t.Fatalf("load updated node: %v %+v", err, rec)
	}
	if rec.IsIX != 0 {
		t.Fatalf("updated node IsIX = %d, want 0", rec.IsIX)
	}
	// 未传 isIX 的更新不得翻动标记。
	if err := h.repo.UpdateNodeIsIX(id, 1); err != nil {
		t.Fatal(err)
	}
	env = k9Post(t, h, h.nodeUpdate, "/api/v1/node/update", map[string]interface{}{
		"id": id, "name": "ix-node-renamed",
	})
	if env.Code != 0 {
		t.Fatalf("node rename must succeed, got code=%d msg=%q", env.Code, env.Msg)
	}
	rec, err = h.repo.GetNodeRecord(id)
	if err != nil || rec == nil {
		t.Fatalf("load renamed node: %v %+v", err, rec)
	}
	if rec.IsIX != 1 {
		t.Fatalf("unrelated update must keep IsIX = 1, got %d", rec.IsIX)
	}
}
