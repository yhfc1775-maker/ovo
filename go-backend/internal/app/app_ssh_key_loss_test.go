package app

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-backend/internal/config"
	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// P2-2：库里有 enc:v1: 行且密钥是新生成的，启动必须大声告警，不再
// 静默生成。

const testAppSSHKeyA = "test-only-ssh-credential-key-0123456789"
const testAppSSHKeyB = "other-test-only-ssh-credential-key-9876"

func seedAppSSHEncryptedRow(t *testing.T, path string) {
	t.Helper()
	r, err := repo.Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = r.Close() }()
	c, err := security.NewAESCrypto(testAppSSHKeyA)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	r.SetSSHCredentialCrypto(c)
	if err := r.UpsertNodeSSHConfig(3, repo.NftSSHConfigInput{
		Host: "10.0.0.3", Port: 2222, Username: "root", AuthType: "password",
		Password: "ssh-pw", SudoMode: "none",
	}, 1700000000000); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
}

func openAppSSHRepoWithKey(t *testing.T, path, key string) *repo.Repository {
	t.Helper()
	r, err := repo.Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	r.SetSSHCredentialCrypto(c)
	return r
}

func captureStdLog(t *testing.T) (*bytes.Buffer, func()) {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	return &buf, func() { log.SetOutput(old) }
}

func TestLogSSHCredentialKeyLossAlarmsOnFreshKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gost.db")
	seedAppSSHEncryptedRow(t, path)

	// 新生成的密钥 + 库里有加密行：必须告警，且点名“新生成”。
	r := openAppSSHRepoWithKey(t, path, testAppSSHKeyB)
	buf, restore := captureStdLog(t)
	logSSHCredentialKeyLoss(r, true, path)
	restore()
	if !strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("fresh key with encrypted rows must alarm, log=%q", buf.String())
	}
	if !strings.Contains(buf.String(), "新生成") {
		t.Fatalf("fresh-key alarm must name the newly generated key, log=%q", buf.String())
	}
	if !strings.Contains(buf.String(), "ssh_credential_key") {
		t.Fatalf("alarm must name the key file, log=%q", buf.String())
	}

	// 对照：原密钥重开，无告警。
	r2 := openAppSSHRepoWithKey(t, path, testAppSSHKeyA)
	buf, restore = captureStdLog(t)
	logSSHCredentialKeyLoss(r2, false, path)
	restore()
	if strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("original key must not alarm, log=%q", buf.String())
	}

	// 对照：空库 + 新生成密钥，无加密行可丢，无告警。
	emptyPath := filepath.Join(t.TempDir(), "empty.db")
	empty := openAppSSHRepoWithKey(t, emptyPath, testAppSSHKeyB)
	buf, restore = captureStdLog(t)
	logSSHCredentialKeyLoss(empty, true, emptyPath)
	restore()
	if strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("fresh key with no encrypted rows must not alarm, log=%q", buf.String())
	}
}

func openAppRepoWithBothKeys(t *testing.T, path, key string) *repo.Repository {
	t.Helper()
	r := openAppSSHRepoWithKey(t, path, key)
	ci, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	r.SetInboundSecretCrypto(ci)
	return r
}

func appInboundSecretJSONs(t *testing.T) (settings, security string) {
	t.Helper()
	sb, err := json.Marshal(kernel.Settings{
		UUID: "11111111-2222-3333-4444-555555555555", EncryptionAuth: "x25519",
		EncryptionMode: "native", EncryptionSecret: "test-enc-secret-value",
	})
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	kb, err := json.Marshal(kernel.Security{
		Type: "reality", SNI: "www.amd.com", RealityPrivateKey: "test-reality-private-key",
		RealityPublicKey: "testpub",
	})
	if err != nil {
		t.Fatalf("marshal security: %v", err)
	}
	return string(sb), string(kb)
}

func seedAppInboundRow(t *testing.T, path, key string) {
	t.Helper()
	r, err := repo.Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = r.Close() }()
	if key != "" {
		c, err := security.NewAESCrypto(key)
		if err != nil {
			t.Fatalf("test crypto: %v", err)
		}
		r.SetSSHCredentialCrypto(c)
		r.SetInboundSecretCrypto(c)
	}
	settings, security := appInboundSecretJSONs(t)
	row := &model.NodeInbound{ID: 10, KernelID: 1, NodeID: 1, Name: "inb", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: 1700000000000, UpdatedTime: 1700000000000}
	if err := r.CreateNodeInbound(row); err != nil {
		t.Fatalf("CreateNodeInbound: %v", err)
	}
}

func TestLogSSHCredentialKeyLossAlarmsOnInboundOnlyRows(t *testing.T) {
	// R2-P2-2④：只有入站密文、无 SSH 行，换钥后启动告警同样要响，
	// 并点名入站；原密钥重开不响；只有明文入站行时不误报。
	path := filepath.Join(t.TempDir(), "gost-inb.db")
	seedAppInboundRow(t, path, testAppSSHKeyA)

	r := openAppRepoWithBothKeys(t, path, testAppSSHKeyB)
	buf, restore := captureStdLog(t)
	logSSHCredentialKeyLoss(r, true, path)
	restore()
	if !strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("fresh key with inbound-only encrypted rows must alarm, log=%q", buf.String())
	}
	if !strings.Contains(buf.String(), "入站") {
		t.Fatalf("inbound-only alarm must name inbound rows, log=%q", buf.String())
	}
	if !strings.Contains(buf.String(), "ssh_credential_key") {
		t.Fatalf("alarm must name the key file, log=%q", buf.String())
	}

	// 对照：原密钥重开，无告警。
	r2 := openAppRepoWithBothKeys(t, path, testAppSSHKeyA)
	buf, restore = captureStdLog(t)
	logSSHCredentialKeyLoss(r2, false, path)
	restore()
	if strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("original key must not alarm, log=%q", buf.String())
	}

	// 对照：只有明文入站行（无加密器落库）+ 新密钥，无告警。
	plainPath := filepath.Join(t.TempDir(), "gost-inb-plain.db")
	seedAppInboundRow(t, plainPath, "")
	r3 := openAppRepoWithBothKeys(t, plainPath, testAppSSHKeyB)
	buf, restore = captureStdLog(t)
	logSSHCredentialKeyLoss(r3, true, plainPath)
	restore()
	if strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("fresh key with plaintext-only inbounds must not alarm, log=%q", buf.String())
	}
}

func TestAppNewAlarmsOnFreshKeyWithEncryptedRows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "gost.db")
	seedAppSSHEncryptedRow(t, path)

	buf, restore := captureStdLog(t)
	defer restore()
	a, err := New(config.Config{
		Addr:                      ":0",
		DBPath:                    path,
		JWTSecret:                 "test-secret",
		SSHCredentialKey:          testAppSSHKeyB,
		SSHCredentialKeyGenerated: true,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = a.Shutdown(ctx)
	if !strings.Contains(buf.String(), "SSH_CREDENTIAL_KEY_LOST") {
		t.Fatalf("app.New with fresh key + encrypted rows must alarm, log=%q", buf.String())
	}
}
