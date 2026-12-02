package handler

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// P2-3（handler 面）：入站列表是唯一回显入站详情的 API——服务端密钥
// （VLESS 加密密钥、Reality 私钥）此前随 settings/security 原样返回
// 给浏览器。本文件钉住：列表响应绝不含明文密钥、只出 *Set 标记；
// 加密落库下编辑留空仍回填旧密钥（R2X-030），且落库仍为密文。

const p23TestKey = "test-only-inbound-secret-key-0123456789"

func p23Setup(t *testing.T, db string) (*repo.Repository, *Handler, *model.NodeKernel) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/" + db)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	c, err := security.NewAESCrypto(p23TestKey)
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(c)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "p23-node", "198.51.100.40")
	k := seedB8Kernel(t, r, nodeID, kernel.TypeXray, "latest")
	return r, h, k
}

func TestP23InboundListMasksServerSecrets(t *testing.T) {
	r, h, k := p23Setup(t, "p23-list.db")
	enc := seedB6ENCInbound(t, r, k, "p23-enc", 24443)
	rl := seedChainInbound(t, r, k, "p23-reality", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 24444,
		Security: kernel.Security{Type: kernel.SecurityReality}}, 0)
	encSecret := b6ReloadInbound(t, r, enc.ID).Settings.EncryptionSecret
	rlIn := b6ReloadInbound(t, r, rl.ID)
	rlPriv := rlIn.Security.RealityPrivateKey
	if encSecret == "" || rlPriv == "" {
		t.Fatal("seeds must carry an encryption secret and a reality private key")
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbound/list", bytes.NewReader([]byte(`{}`)))
	rec := httptest.NewRecorder()
	h.inboundList(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("inboundList status = %d, body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, secret := range []string{encSecret, rlPriv} {
		if strings.Contains(body, secret) {
			t.Fatalf("list response must not contain plaintext server secret")
		}
	}
	var env struct {
		Code int `json:"code"`
		Data []struct {
			Name     string `json:"name"`
			Settings struct {
				EncryptionSecret    string `json:"encryptionSecret"`
				EncryptionSecretSet bool   `json:"encryptionSecretSet"`
			} `json:"settings"`
			Security struct {
				RealityPrivateKey    string `json:"realityPrivateKey"`
				RealityPrivateKeySet bool   `json:"realityPrivateKeySet"`
				RealityPublicKey     string `json:"realityPublicKey"`
			} `json:"security"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &env); err != nil {
		t.Fatalf("unmarshal list response: %v", err)
	}
	if env.Code != 0 {
		t.Fatalf("list code = %d, body = %s", env.Code, body)
	}
	byName := make(map[string]int, len(env.Data))
	for i, v := range env.Data {
		byName[v.Name] = i
	}
	encView, ok := byName["p23-enc"]
	if !ok {
		t.Fatalf("p23-enc missing from list, got %v", byName)
	}
	if env.Data[encView].Settings.EncryptionSecret != "" {
		t.Fatalf("list must mask encryptionSecret, got %q", env.Data[encView].Settings.EncryptionSecret)
	}
	if !env.Data[encView].Settings.EncryptionSecretSet {
		t.Fatal("list must report encryptionSecretSet=true for a stored ENC secret")
	}
	rlView, ok := byName["p23-reality"]
	if !ok {
		t.Fatalf("p23-reality missing from list, got %v", byName)
	}
	if env.Data[rlView].Security.RealityPrivateKey != "" {
		t.Fatalf("list must mask realityPrivateKey")
	}
	if !env.Data[rlView].Security.RealityPrivateKeySet {
		t.Fatal("list must report realityPrivateKeySet=true for a stored Reality key")
	}
	if env.Data[rlView].Security.RealityPublicKey == "" {
		t.Fatal("list must still show the public Reality key")
	}
}

func TestP23InboundUpdateKeepsStoredSecretsUnderEncryption(t *testing.T) {
	r, h, k := p23Setup(t, "p23-update.db")
	entry := seedB6ENCInbound(t, r, k, "p23-enc", 24443)
	before := b6ReloadInbound(t, r, entry.ID)
	secret := before.Settings.EncryptionSecret
	if secret == "" {
		t.Fatal("seed must carry an encryption secret")
	}
	out := b6SaveUpdate(t, h, entry, func(req *inboundRequest) {
		req.Name = "p23-enc-renamed"
		req.Settings.EncryptionSecret = ""
	})
	if out.Code != 0 {
		t.Fatalf("update: %+v", out)
	}
	after := b6ReloadInbound(t, r, entry.ID)
	if after.Settings.EncryptionSecret != secret {
		t.Fatalf("cleared encryptionSecret must be preserved under encryption, before %q after %q", secret, after.Settings.EncryptionSecret)
	}
	var raw model.NodeInbound
	if err := r.DB().Where("id = ?", entry.ID).First(&raw).Error; err != nil {
		t.Fatalf("raw read: %v", err)
	}
	if strings.Contains(raw.Settings, secret) {
		t.Fatal("stored settings must not contain the plaintext secret after update")
	}
	if !strings.Contains(raw.Settings, "enc:v1:") {
		t.Fatalf("stored settings must stay ciphertext after update, got %q", raw.Settings)
	}
}
