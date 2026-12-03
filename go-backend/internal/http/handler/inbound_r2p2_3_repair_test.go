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
			ID       int64  `json:"id"`
			Name     string `json:"name"`
			Port     int    `json:"port"`
			Protocol string `json:"protocol"`
			NodeName string `json:"nodeName"`
			// R3-P1-1：发现口须回与列表同形的非密钥快照，面板才能
			// 直接用已有编辑框重录——只给摘要拼不出可信表单。
			Settings struct {
				UUID                string `json:"uuid"`
				EncryptionSecret    string `json:"encryptionSecret"`
				EncryptionSecretSet bool   `json:"encryptionSecretSet"`
			} `json:"settings"`
			Transport struct {
				Type string `json:"type"`
			} `json:"transport"`
			Security struct {
				Type string `json:"type"`
			} `json:"security"`
			EncryptedFields []string `json:"encryptedFields"`
			SnapshotOK      bool     `json:"snapshotOk"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode decrypt-failures: %v (body=%s)", err, rec.Body.String())
	}
	if env.Code != 0 || len(env.Data) != 1 || env.Data[0].ID != id {
		t.Fatalf("decrypt-failures = %+v, want exactly the bad row #%d", env, id)
	}
	// 快照是非密钥配置原样：UUID 等明文字段在，重录表单可 seed；
	// 密文/明文密钥一律不出，待重录清单只给字段名。
	bad := env.Data[0]
	if bad.Name != "r2p2-3-enc" || bad.Protocol != "vless" || bad.Port != 24431 || bad.NodeName != "r2p2-3-node" {
		t.Fatalf("decrypt-failures row = %+v, want name/protocol/port/node of the seeded row", bad)
	}
	if bad.Settings.UUID != "11111111-2222-3333-4444-555555555555" || bad.Transport.Type != "tcp" || bad.Security.Type != "none" {
		t.Fatalf("decrypt-failures snapshot = %+v, want the seeded non-secret config", bad)
	}
	if bad.Settings.EncryptionSecret != "" {
		t.Fatalf("decrypt-failures must not return the secret (got %q)", bad.Settings.EncryptionSecret)
	}
	// *Set 位须为 false：旧密钥解不开，表单不得显示“已保存，留空
	// 不修改”——留空保存会被后端重录检查拦下；待重录清单只给字段名。
	if bad.Settings.EncryptionSecretSet || len(bad.EncryptedFields) != 1 || bad.EncryptedFields[0] != "settings.encryptionSecret" || !bad.SnapshotOK {
		t.Fatalf("decrypt-failures rerecord markers = set:%v fields:%v snapshotOk:%v, want set=false fields=[settings.encryptionSecret] snapshotOk=true", bad.Settings.EncryptionSecretSet, bad.EncryptedFields, bad.SnapshotOK)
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

// r3p2p4SeedMixed 在坏行之外再用当前密钥（B）补一只健康行：坏行
// 解密失败、健康行可读，用于批量启停的正反对照。
func r3p2p4SeedMixed(t *testing.T) (*Handler, *repo.Repository, int64, int64) {
	t.Helper()
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("raw bad row: %v", err)
	}
	k, err := r.GetNodeKernel(raw.KernelID)
	if err != nil || k == nil {
		t.Fatalf("reload kernel: %v", err)
	}
	healthy := seedChainInbound(t, r, k, "r3-p2-4-healthy", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24433,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	return h, r, badID, healthy.ID
}

func r3p2p4BatchToggle(t *testing.T, h *Handler, ids []int64, enabled bool) batchOperationResult {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{"ids": ids, "enabled": enabled})
	rec := httptest.NewRecorder()
	h.inboundBatchToggle(rec, httptest.NewRequest(http.MethodPost, "/api/v1/inbound/batch-toggle", strings.NewReader(string(body))))
	var env struct {
		Code int                  `json:"code"`
		Msg  string               `json:"msg"`
		Data batchOperationResult `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode batch toggle response: %v (body=%s)", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("batch toggle code = %d, want 0 (body=%s)", env.Code, rec.Body.String())
	}
	return env.Data
}

// R3-P2-4：批量启停混进坏行时，坏行失败原因须点名密钥问题（与批量
// 删除同口径），不得报"节点服务不存在"；真不存在的行文案不变；
// 健康行照常启停。
func TestR3P2P4BatchToggleBadRowNamesKeyProblem(t *testing.T) {
	h, r, badID, healthyID := r3p2p4SeedMixed(t)
	const missingID = int64(999999)
	res := r3p2p4BatchToggle(t, h, []int64{badID, healthyID, missingID}, false)
	if res.SuccessCount != 1 || res.FailCount != 2 {
		t.Fatalf("success/fail = %d/%d, want 1/2 (failures=%+v)", res.SuccessCount, res.FailCount, res.Failures)
	}
	byID := make(map[int64]batchFailureDetail, len(res.Failures))
	for _, f := range res.Failures {
		byID[f.ID] = f
	}
	bad, ok := byID[badID]
	if !ok {
		t.Fatalf("bad row #%d must be in failures: %+v", badID, res.Failures)
	}
	if !strings.Contains(bad.Reason, "密钥") || strings.Contains(bad.Reason, "节点服务不存在") {
		t.Fatalf("bad row failure must name the key problem, got %q", bad.Reason)
	}
	missing, ok := byID[missingID]
	if !ok {
		t.Fatalf("missing row must be in failures: %+v", res.Failures)
	}
	if missing.Reason != "节点服务不存在" {
		t.Fatalf("missing row reason = %q, want %q", missing.Reason, "节点服务不存在")
	}
	// 健康行照常停用落库。
	got, err := r.GetNodeInbound(healthyID)
	if err != nil || got == nil {
		t.Fatalf("reload healthy row: %v", err)
	}
	if got.Enabled != 0 {
		t.Fatalf("healthy row Enabled = %d, want 0", got.Enabled)
	}
	// 坏行仍在（批量启停不删行）、仍解不开。
	if _, err := r.GetNodeInbound(badID); err == nil {
		t.Fatalf("bad row must stay undecryptable")
	}
}

// R3-P2-4 正面对照：全是健康行时批量启停行为不变。
func TestR3P2P4BatchToggleHealthyUnchanged(t *testing.T) {
	h, r, _, healthyID := r3p2p4SeedMixed(t)
	res := r3p2p4BatchToggle(t, h, []int64{healthyID}, false)
	if res.SuccessCount != 1 || res.FailCount != 0 || len(res.Failures) != 0 {
		t.Fatalf("healthy batch toggle = success %d fail %d failures %+v, want 1/0/none", res.SuccessCount, res.FailCount, res.Failures)
	}
	got, err := r.GetNodeInbound(healthyID)
	if err != nil || got == nil || got.Enabled != 0 {
		t.Fatalf("healthy row must be disabled after toggle, got=%+v err=%v", got, err)
	}
}
