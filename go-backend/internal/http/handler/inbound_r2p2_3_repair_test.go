package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/repo"
)

// R2-P2-3：密钥丢失后坏入站行的面板逃生口——坏行可经单删删除（删
// 后列表恢复）、编辑/删除/启停/重置/轮换的解密失败回执点名密钥
// 问题、编辑可重录密钥修复、正常行行为不变。

// r2p2p3SeedBadInbound 用密钥 A 落一只 VLESS ENC 入站（仅
// settings.encryptionSecret 一个加密字段），再把仓储密钥换成 B，
// 模拟密钥丢失：此后该行 Get/List 解密失败，但原始行仍在。
func r2p2p3SeedBadInbound(t *testing.T) (*Handler, *repo.Repository, int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r2p2-3.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r2p2-3-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "r2p2-3-node", "198.51.100.21")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	row := seedChainInbound(t, r, k, "r2p2-3-enc", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24431,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	// 密钥丢失：换成另一把密钥。
	cb, err := security.NewAESCrypto("r2p2-3-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	if _, err := r.GetNodeInbound(row.ID); err == nil {
		t.Fatal("seeded row must be undecryptable after the key swap")
	}
	return h, r, row.ID
}

func r2p2p3Post(t *testing.T, h *Handler, fn func(http.ResponseWriter, *http.Request), path, body string) response.R {
	t.Helper()
	rec := httptest.NewRecorder()
	fn(rec, httptest.NewRequest(http.MethodPost, path, strings.NewReader(body)))
	var out response.R
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode response: %v (body=%s)", err, rec.Body.String())
	}
	return out
}

func TestR2P2P3BadInboundDeleteEscapeRestoresList(t *testing.T) {
	h, r, id := r2p2p3SeedBadInbound(t)
	// 列表先 fail-closed，且回执点名密钥问题。
	out := r2p2p3Post(t, h, h.inboundList, "/api/v1/inbound/list", `{}`)
	if out.Code == 0 || !strings.Contains(out.Msg, "密钥") || strings.Contains(out.Msg, "Internal error") {
		t.Fatalf("inboundList on a bad row must name the key problem, got %+v", out)
	}
	// 坏行发现口：只出非密钥摘要。
	rec := httptest.NewRecorder()
	h.inboundDecryptFailures(rec, httptest.NewRequest(http.MethodPost, "/api/v1/inbound/decrypt-failures", strings.NewReader(`{}`)))
	var env struct {
		Code int `json:"code"`
		Data []struct {
			ID   int64  `json:"id"`
			Name string `json:"name"`
			Port int    `json:"port"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode decrypt-failures: %v (body=%s)", err, rec.Body.String())
	}
	if env.Code != 0 || len(env.Data) != 1 || env.Data[0].ID != id {
		t.Fatalf("decrypt-failures = %+v, want exactly the bad row #%d", env, id)
	}
	// 逃生口：单删坏行成功（code 0），删后列表恢复。
	body, _ := json.Marshal(map[string]interface{}{"id": id})
	out = r2p2p3Post(t, h, h.inboundDelete, "/api/v1/inbound/delete", string(body))
	if out.Code != 0 {
		t.Fatalf("inboundDelete of the bad row must succeed, got %+v", out)
	}
	if got, err := r.GetNodeInboundRaw(id); err != nil || got != nil {
		t.Fatalf("bad row must be gone, got=%+v err=%v", got, err)
	}
	rows, err := r.ListNodeInbounds()
	if err != nil {
		t.Fatalf("list must recover after deleting the bad row: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("list after escape = %d rows, want 0", len(rows))
	}
}

func TestR2P2P3BadInboundEditDeleteToggleNameKeyProblem(t *testing.T) {
	h, _, id := r2p2p3SeedBadInbound(t)
	// 启停/重置/轮换：解密失败须点名密钥问题，不报"节点服务不存在"。
	body, _ := json.Marshal(map[string]interface{}{"id": id, "enabled": false})
	out := r2p2p3Post(t, h, h.inboundToggle, "/api/v1/inbound/toggle", string(body))
	if out.Code == 0 || !strings.Contains(out.Msg, "密钥") || strings.Contains(out.Msg, "节点服务不存在") {
		t.Fatalf("inboundToggle on a bad row must name the key problem, got %+v", out)
	}
	body, _ = json.Marshal(map[string]interface{}{"id": id})
	out = r2p2p3Post(t, h, h.inboundResetTraffic, "/api/v1/inbound/reset-traffic", string(body))
	if out.Code == 0 || !strings.Contains(out.Msg, "密钥") || strings.Contains(out.Msg, "节点服务不存在") {
		t.Fatalf("inboundResetTraffic on a bad row must name the key problem, got %+v", out)
	}
	out = r2p2p3Post(t, h, h.inboundRegenerate, "/api/v1/inbound/regenerate", string(body))
	if out.Code == 0 || !strings.Contains(out.Msg, "密钥") || strings.Contains(out.Msg, "节点服务不存在") {
		t.Fatalf("inboundRegenerate on a bad row must name the key problem, got %+v", out)
	}
	// 编辑口（不重录密钥、只改名）：须点名缺失的重录字段，不报
	// "节点服务不存在"，且不得悄悄轮换密钥后保存成功。
	raw, err := h.repo.GetNodeInboundRaw(id)
	if err != nil || raw == nil {
		t.Fatalf("raw row: %v", err)
	}
	old, err := inboundFromModel(*raw)
	if err != nil {
		t.Fatal(err)
	}
	old.Settings.EncryptionSecret = ""
	reqBody := inboundRequest{ID: id, Name: "r2p2-3-renamed", Protocol: old.Protocol,
		Listen: old.Listen, Port: old.Port, Settings: old.Settings,
		Transport: old.Transport, Security: old.Security}
	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatal(err)
	}
	out = callInboundSave(t, h, true, string(rawBody))
	if out.Code == 0 || !strings.Contains(out.Msg, "密钥") || !strings.Contains(out.Msg, "settings.encryptionSecret") || strings.Contains(out.Msg, "节点服务不存在") {
		t.Fatalf("inboundUpdate without a re-recorded secret must name the missing secret, got %+v", out)
	}
}

func TestR2P2P3BadInboundEditRerecordRepairs(t *testing.T) {
	h, r, id := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(id)
	if err != nil || raw == nil {
		t.Fatalf("raw row: %v", err)
	}
	old, err := inboundFromModel(*raw)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := kernel.GenerateEncryptionSecret(kernel.EncryptionAuthX25519)
	if err != nil {
		t.Fatal(err)
	}
	old.Settings.EncryptionSecret = fresh
	reqBody := inboundRequest{ID: id, Name: "r2p2-3-repaired", Protocol: old.Protocol,
		Listen: old.Listen, Port: old.Port, Settings: old.Settings,
		Transport: old.Transport, Security: old.Security}
	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatal(err)
	}
	if out := callInboundSave(t, h, true, string(rawBody)); out.Code != 0 {
		t.Fatalf("inboundUpdate with a re-recorded secret must succeed, got %+v", out)
	}
	// 修复后行可用当前密钥读出，且密钥确为新录的值。
	got, err := r.GetNodeInbound(id)
	if err != nil || got == nil {
		t.Fatalf("repaired row must be readable: %v", err)
	}
	repaired, err := inboundFromModel(*got)
	if err != nil {
		t.Fatal(err)
	}
	if repaired.Settings.EncryptionSecret != fresh {
		t.Fatalf("repaired encryptionSecret must be the re-recorded value")
	}
	if got.Name != "r2p2-3-repaired" {
		t.Fatalf("repaired row name = %q", got.Name)
	}
	if _, err := r.ListNodeInbounds(); err != nil {
		t.Fatalf("list must recover after the repair: %v", err)
	}
}

func TestR2P2P3HealthyInboundEditDeleteUnchanged(t *testing.T) {
	// 正面对照：密钥完好时编辑/删除行为不变（改名成功、单删成功）。
	r, err := repo.Open(t.TempDir() + "/r2p2-3-healthy.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r2p2-3-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "r2p2-3-node", "198.51.100.22")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	row := seedChainInbound(t, r, k, "r2p2-3-healthy", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24432,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	old, err := inboundFromModel(*row)
	if err != nil {
		t.Fatal(err)
	}
	reqBody := inboundRequest{ID: row.ID, Name: "r2p2-3-healthy-renamed", Protocol: old.Protocol,
		Listen: old.Listen, Port: old.Port, Settings: old.Settings,
		Transport: old.Transport, Security: old.Security}
	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		t.Fatal(err)
	}
	if out := callInboundSave(t, h, true, string(rawBody)); out.Code != 0 {
		t.Fatalf("healthy inbound update must succeed, got %+v", out)
	}
	body, _ := json.Marshal(map[string]interface{}{"id": row.ID})
	if out := r2p2p3Post(t, h, h.inboundDelete, "/api/v1/inbound/delete", string(body)); out.Code != 0 {
		t.Fatalf("healthy inbound delete must succeed, got %+v", out)
	}
}
