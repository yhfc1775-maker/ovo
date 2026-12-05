package repo

import (
	"context"
	"crypto/tls"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

// P2-3：入站 Settings/Security JSON 列里的服务端密钥（ACME DNS 密钥、
// VLESS 加密服务端密钥、Reality 服务端私钥、TLS 自签私钥）此前明文
// 存库，备份导出与导入前自动快照均原样外泄。本文件钉住静态加密的
// 完整链路：落库加密、读出解密、存量明文行一次性迁移、备份导出绝不
// 出明文、导入对加密值与明文值双向兼容、异钥备份恢复时跳过并点名、
// 错密钥读失败闭合。与 node_ssh_crypto_test.go 同构、同口径。

const testInboundSecretKey = "test-only-inbound-secret-key-0123456789"
const otherInboundSecretKey = "other-test-only-inbound-secret-key-9876"

// 以下固定值只是测试夹具、不是真实凭据：ENC/Reality 密钥为 32 字节
// base64url（与后端 ValidateEncryptionSecret / RealityPublicKey 的
// 长度口径一致），ACME 密钥为普通 token 串，TLS 私钥为 PEM 形占位。
const (
	testENCKey        = "AAECAwQFBgcICQoLDA0ODxAREhMUFRYXGBkaGxwdHh8"
	testRealityPriv   = "AQIDBAUGBwgJCgsMDQ4PEBESExQVFhcYGRobHB0eHyA"
	testACMEDNSKey    = "cf-test-api-token-1234567890"
	testACMEDNSSecret = "ali-test-access-secret-abcdef"
	testKeyPEM        = "-----BEGIN PRIVATE KEY-----\nZmFrZS10bHMtcHJpdmF0ZS1rZXktZm9yLXJlcG8tdGVzdHM=\n-----END PRIVATE KEY-----\n"
)

func openInboundEncryptedRepo(t *testing.T, name, key string) *Repository {
	t.Helper()
	r, err := Open(filepath.Join(t.TempDir(), name))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	r.SetInboundSecretCrypto(c)
	return r
}

func testInboundSecretJSONs(t *testing.T) (settings, security string) {
	t.Helper()
	sb, err := json.Marshal(kernel.Settings{
		UUID: "11111111-2222-3333-4444-555555555555", EncryptionAuth: "x25519",
		EncryptionMode: "native", EncryptionSecret: testENCKey,
	})
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	kb, err := json.Marshal(kernel.Security{
		Type: "reality", SNI: "www.amd.com", RealityPrivateKey: testRealityPriv,
		RealityPublicKey: "testpub", ACMEDNS: "cloudflare", ACMEDNSKey: testACMEDNSKey,
		ACMEDNSSecret: testACMEDNSSecret, KeyPEM: testKeyPEM,
	})
	if err != nil {
		t.Fatalf("marshal security: %v", err)
	}
	return string(sb), string(kb)
}

func readRawInbound(t *testing.T, r *Repository, id int64) model.NodeInbound {
	t.Helper()
	var row model.NodeInbound
	if err := r.DB().Where("id = ?", id).First(&row).Error; err != nil {
		t.Fatalf("raw read inbound %d: %v", id, err)
	}
	return row
}

func assertInboundSecretsPlaintext(t *testing.T, row model.NodeInbound) {
	t.Helper()
	var s kernel.Settings
	if err := json.Unmarshal([]byte(row.Settings), &s); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if s.EncryptionSecret != testENCKey {
		t.Fatalf("settings.encryptionSecret = %q, want %q", s.EncryptionSecret, testENCKey)
	}
	if s.UUID != "11111111-2222-3333-4444-555555555555" {
		t.Fatalf("non-secret settings field must survive, uuid = %q", s.UUID)
	}
	var sec kernel.Security
	if err := json.Unmarshal([]byte(row.Security), &sec); err != nil {
		t.Fatalf("unmarshal security: %v", err)
	}
	if sec.RealityPrivateKey != testRealityPriv {
		t.Fatalf("security.realityPrivateKey = %q, want %q", sec.RealityPrivateKey, testRealityPriv)
	}
	if sec.ACMEDNSKey != testACMEDNSKey {
		t.Fatalf("security.acmeDnsKey = %q, want %q", sec.ACMEDNSKey, testACMEDNSKey)
	}
	if sec.ACMEDNSSecret != testACMEDNSSecret {
		t.Fatalf("security.acmeDnsSecret = %q, want %q", sec.ACMEDNSSecret, testACMEDNSSecret)
	}
	if sec.KeyPEM != testKeyPEM {
		t.Fatalf("security.keyPem = %q, want %q", sec.KeyPEM, testKeyPEM)
	}
	if sec.RealityPublicKey != "testpub" {
		t.Fatalf("non-secret security field must survive, realityPublicKey = %q", sec.RealityPublicKey)
	}
}

func assertInboundSecretsCiphertext(t *testing.T, row model.NodeInbound) {
	t.Helper()
	for _, secret := range []string{testENCKey, testRealityPriv, testACMEDNSKey, testACMEDNSSecret, testKeyPEM} {
		if strings.Contains(row.Settings, secret) || strings.Contains(row.Security, secret) {
			t.Fatalf("stored JSON must not contain plaintext %q", secret)
		}
	}
	var s kernel.Settings
	if err := json.Unmarshal([]byte(row.Settings), &s); err != nil {
		t.Fatalf("unmarshal settings: %v", err)
	}
	if !strings.HasPrefix(s.EncryptionSecret, "enc:v1:") {
		t.Fatalf("stored encryptionSecret = %q, want enc:v1: prefix", s.EncryptionSecret)
	}
	var sec kernel.Security
	if err := json.Unmarshal([]byte(row.Security), &sec); err != nil {
		t.Fatalf("unmarshal security: %v", err)
	}
	for _, field := range []string{sec.RealityPrivateKey, sec.ACMEDNSKey, sec.ACMEDNSSecret, sec.KeyPEM} {
		if !strings.HasPrefix(field, "enc:v1:") {
			t.Fatalf("stored security secret = %q, want enc:v1: prefix", field)
		}
	}
}

func seedInboundSecretRow(t *testing.T, r *Repository, id int64, now int64) {
	t.Helper()
	settings, security := testInboundSecretJSONs(t)
	row := &model.NodeInbound{ID: id, KernelID: 1, NodeID: 1, Name: "inb-secret", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.CreateNodeInbound(row); err != nil {
		t.Fatalf("CreateNodeInbound: %v", err)
	}
}

func TestInboundSecretsCreateEncryptsAtRestAndGetDecrypts(t *testing.T) {
	r := openInboundEncryptedRepo(t, "inb-enc.db", testInboundSecretKey)
	now := int64(1700000000000)
	seedInboundSecretRow(t, r, 10, now)

	// 落库值必须是密文：五字段带 enc:v1: 前缀，且不含任何明文密钥。
	raw := readRawInbound(t, r, 10)
	assertInboundSecretsCiphertext(t, raw)
	// 读出经 Get/List 解密回明文，非密钥字段原样。
	got, err := r.GetNodeInbound(10)
	if err != nil {
		t.Fatalf("GetNodeInbound: %v", err)
	}
	assertInboundSecretsPlaintext(t, *got)
	rows, err := r.ListNodeInboundsByNode(1)
	if err != nil {
		t.Fatalf("ListNodeInboundsByNode: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("listed inbounds = %d, want 1", len(rows))
	}
	assertInboundSecretsPlaintext(t, rows[0])
	// Save 往返（只改 enabled）：落库仍为密文、读出仍为明文。
	got.Enabled = 0
	if err := r.SaveNodeInbound(got); err != nil {
		t.Fatalf("SaveNodeInbound: %v", err)
	}
	assertInboundSecretsCiphertext(t, readRawInbound(t, r, 10))
	got2, err := r.GetNodeInbound(10)
	if err != nil {
		t.Fatalf("GetNodeInbound: %v", err)
	}
	if got2.Enabled != 0 {
		t.Fatalf("enabled = %d, want 0", got2.Enabled)
	}
	assertInboundSecretsPlaintext(t, *got2)
}

func TestInboundSecretsLegacyPlaintextReadsAndMigrates(t *testing.T) {
	r := openInboundEncryptedRepo(t, "inb-mig.db", testInboundSecretKey)
	now := int64(1700000000000)
	settings, security := testInboundSecretJSONs(t)
	createRow(t, r, &model.NodeInbound{ID: 5, KernelID: 1, NodeID: 1, Name: "legacy", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: now, UpdatedTime: now})
	// 迁移前读出仍为明文（兼容），迁移后落库为密文、读出仍为明文。
	got, err := r.GetNodeInbound(5)
	if err != nil {
		t.Fatalf("GetNodeInbound: %v", err)
	}
	assertInboundSecretsPlaintext(t, *got)
	migrated, err := r.MigrateInboundSecrets()
	if err != nil {
		t.Fatalf("MigrateInboundSecrets: %v", err)
	}
	if migrated != 1 {
		t.Fatalf("migrated = %d, want 1", migrated)
	}
	assertInboundSecretsCiphertext(t, readRawInbound(t, r, 5))
	got, err = r.GetNodeInbound(5)
	if err != nil {
		t.Fatalf("GetNodeInbound: %v", err)
	}
	assertInboundSecretsPlaintext(t, *got)
	// 幂等：二次迁移零行。
	migrated, err = r.MigrateInboundSecrets()
	if err != nil {
		t.Fatalf("MigrateInboundSecrets: %v", err)
	}
	if migrated != 0 {
		t.Fatalf("second migration = %d, want 0", migrated)
	}
}

func TestInboundSecretsMigrationWithoutKeyIsNoop(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "inb-nokey.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = r.Close() }()
	migrated, err := r.MigrateInboundSecrets()
	if err != nil {
		t.Fatalf("MigrateInboundSecrets: %v", err)
	}
	if migrated != 0 {
		t.Fatalf("keyless migration = %d, want 0", migrated)
	}
}

func TestInboundSecretsExportNeverContainsPlaintext(t *testing.T) {
	// 有密钥：导出只出密文。
	r := openInboundEncryptedRepo(t, "inb-exp.db", testInboundSecretKey)
	seedInboundSecretRow(t, r, 10, int64(1700000000000))
	backup, err := r.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if len(backup.Inbounds.Inbounds) != 1 {
		t.Fatalf("exported inbounds = %d, want 1", len(backup.Inbounds.Inbounds))
	}
	raw, err := json.Marshal(backup)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	for _, secret := range []string{testENCKey, testRealityPriv, testACMEDNSKey, testACMEDNSSecret, testKeyPEM} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("exported backup JSON must not contain plaintext %q", secret)
		}
	}
	var es kernel.Settings
	if err := json.Unmarshal([]byte(backup.Inbounds.Inbounds[0].Settings), &es); err != nil {
		t.Fatalf("unmarshal exported settings: %v", err)
	}
	if !strings.HasPrefix(es.EncryptionSecret, "enc:v1:") {
		t.Fatalf("exported encryptionSecret = %q, want enc:v1: ciphertext", es.EncryptionSecret)
	}
	// 无密钥（降级模式）：导出脱敏为空，绝不出明文。
	plain, err := Open(filepath.Join(t.TempDir(), "inb-exp-plain.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = plain.Close() }()
	settings, security := testInboundSecretJSONs(t)
	createRow(t, plain, &model.NodeInbound{ID: 10, KernelID: 1, NodeID: 1, Name: "legacy", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: 1700000000000, UpdatedTime: 1700000000000})
	backup, err = plain.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	raw, err = json.Marshal(backup)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	for _, secret := range []string{testENCKey, testRealityPriv, testACMEDNSKey, testACMEDNSSecret, testKeyPEM} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("keyless exported backup JSON must not contain plaintext %q", secret)
		}
	}
	if err := json.Unmarshal([]byte(backup.Inbounds.Inbounds[0].Settings), &es); err != nil {
		t.Fatalf("unmarshal exported settings: %v", err)
	}
	if es.EncryptionSecret != "" {
		t.Fatalf("keyless export must redact encryptionSecret, got %q", es.EncryptionSecret)
	}
}

// testInboundSecretBackup 返回覆盖全部五字段的合法备份：ENC 行、
// Reality 行、ACME（alidns，双密钥）行、TLS 自签行（真实证书/私钥对）。
func testInboundSecretBackup(t *testing.T, now int64) *model.BackupData {
	t.Helper()
	certPEM, keyPEM, err := kernel.SelfSignedCert("tls.example.com")
	if err != nil {
		t.Fatalf("SelfSignedCert: %v", err)
	}
	tlsSecurity, err := json.Marshal(kernel.Security{
		Type: "tls", SNI: "tls.example.com", CertMode: kernel.CertModeSelf,
		CertPEM: certPEM, KeyPEM: keyPEM,
	})
	if err != nil {
		t.Fatalf("marshal tls security: %v", err)
	}
	return &model.BackupData{
		Version: "1.0",
		Inbounds: &model.InboundsBackup{
			Kernels: []model.KernelBackup{
				{ID: 1, NodeID: 1, KernelType: "xray", Version: "latest", Enabled: 1, CreatedTime: now},
				{ID: 2, NodeID: 1, KernelType: "singbox", Version: "latest", Enabled: 1, CreatedTime: now},
			},
			Inbounds: []model.InboundBackup{
				{ID: 10, KernelID: 1, NodeID: 1, Name: "enc", Protocol: "vless", Port: 24443, Enabled: 1, CreatedTime: now,
					Settings:  `{"uuid":"11111111-2222-3333-4444-555555555555","encryptionAuth":"x25519","encryptionMode":"native","encryptionSecret":"` + testENCKey + `"}`,
					Transport: `{"type":"tcp"}`, Security: `{"type":"none"}`},
				{ID: 11, KernelID: 1, NodeID: 1, Name: "reality", Protocol: "vless", Port: 24444, Enabled: 1, CreatedTime: now,
					Settings:  `{"uuid":"22222222-2222-3333-4444-555555555555"}`,
					Transport: `{"type":"tcp"}`, Security: `{"type":"reality","sni":"www.amd.com","realityPrivateKey":"` + testRealityPriv + `"}`},
				{ID: 12, KernelID: 2, NodeID: 1, Name: "acme", Protocol: "vless", Port: 24445, Enabled: 1, CreatedTime: now,
					Settings:  `{"uuid":"33333333-3333-3333-4444-555555555555"}`,
					Transport: `{"type":"tcp"}`, Security: `{"type":"tls","certMode":"acme","sni":"acme.example.com","acmeDns":"alidns","acmeDnsKey":"` + testACMEDNSKey + `","acmeDnsSecret":"` + testACMEDNSSecret + `"}`},
				{ID: 13, KernelID: 1, NodeID: 1, Name: "tls-self", Protocol: "vless", Port: 24446, Enabled: 1, CreatedTime: now,
					Settings:  `{"uuid":"44444444-4444-4444-4444-555555555555"}`,
					Transport: `{"type":"tcp"}`, Security: string(tlsSecurity)},
			},
		},
	}
}

func seedInboundSecretNode(t *testing.T, r *Repository, now int64) {
	t.Helper()
	createRow(t, r, &model.Node{ID: 1, Name: "n1", Secret: "s", ServerIP: "10.0.0.1", Port: "10000-10100",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
}

// seedInboundSecretKernels 在源库建与备份夹具同 ID 的内核行（导出只
// 导出 node_kernel 表里已有的行；源库缺内核行时备份无内核段，目标
// 库导入会在 D4-03 门静默跳过全部入站）。
func seedInboundSecretKernels(t *testing.T, r *Repository, now int64) {
	t.Helper()
	createRow(t, r, &model.NodeKernel{ID: 1, NodeID: 1, KernelType: "xray", Version: "latest", Enabled: 1, CreatedTime: now})
	createRow(t, r, &model.NodeKernel{ID: 2, NodeID: 1, KernelType: "singbox", Version: "latest", Enabled: 1, CreatedTime: now})
}

// testInboundSecretBackupItems 把备份夹具转成源库行（与备份内容同值，
// 供导出往返测试的源库种子用）。
func testInboundSecretBackupRows(t *testing.T, now int64) []model.NodeInbound {
	t.Helper()
	backup := testInboundSecretBackup(t, now)
	rows := make([]model.NodeInbound, 0, len(backup.Inbounds.Inbounds))
	for _, b := range backup.Inbounds.Inbounds {
		rows = append(rows, model.NodeInbound{
			ID: b.ID, KernelID: b.KernelID, NodeID: b.NodeID, Name: b.Name, Protocol: b.Protocol,
			Listen: "::", Port: b.Port, Settings: b.Settings, Security: b.Security,
			Transport: b.Transport, Enabled: b.Enabled, CreatedTime: now, UpdatedTime: now,
		})
	}
	return rows
}

func assertInboundSecretImported(t *testing.T, r *Repository) {
	t.Helper()
	// ENC 行：服务端密钥读出为明文原文。
	enc, err := r.GetNodeInbound(10)
	if err != nil {
		t.Fatalf("GetNodeInbound(10): %v", err)
	}
	var es kernel.Settings
	if err := json.Unmarshal([]byte(enc.Settings), &es); err != nil {
		t.Fatalf("unmarshal enc settings: %v", err)
	}
	if es.EncryptionSecret != testENCKey {
		t.Fatalf("imported encryptionSecret = %q, want %q", es.EncryptionSecret, testENCKey)
	}
	// Reality 行：服务端私钥读出为明文原文。
	rl, err := r.GetNodeInbound(11)
	if err != nil {
		t.Fatalf("GetNodeInbound(11): %v", err)
	}
	var rs kernel.Security
	if err := json.Unmarshal([]byte(rl.Security), &rs); err != nil {
		t.Fatalf("unmarshal reality security: %v", err)
	}
	if rs.RealityPrivateKey != testRealityPriv {
		t.Fatalf("imported realityPrivateKey = %q, want %q", rs.RealityPrivateKey, testRealityPriv)
	}
	// ACME 行：双密钥读出为明文原文。
	ac, err := r.GetNodeInbound(12)
	if err != nil {
		t.Fatalf("GetNodeInbound(12): %v", err)
	}
	var as kernel.Security
	if err := json.Unmarshal([]byte(ac.Security), &as); err != nil {
		t.Fatalf("unmarshal acme security: %v", err)
	}
	if as.ACMEDNSKey != testACMEDNSKey || as.ACMEDNSSecret != testACMEDNSSecret {
		t.Fatalf("imported acme keys = %q/%q, want %q/%q", as.ACMEDNSKey, as.ACMEDNSSecret, testACMEDNSKey, testACMEDNSSecret)
	}
	// TLS 自签行：落库为密文，读出后仍与证书配对（X509KeyPair 校验）。
	rawTLS := readRawInbound(t, r, 13)
	var rawTS kernel.Security
	if err := json.Unmarshal([]byte(rawTLS.Security), &rawTS); err != nil {
		t.Fatalf("unmarshal raw tls security: %v", err)
	}
	if !strings.HasPrefix(rawTS.KeyPEM, "enc:v1:") {
		t.Fatalf("stored tls keyPem = %q, want enc:v1: prefix", rawTS.KeyPEM)
	}
	tlsRow, err := r.GetNodeInbound(13)
	if err != nil {
		t.Fatalf("GetNodeInbound(13): %v", err)
	}
	var ts kernel.Security
	if err := json.Unmarshal([]byte(tlsRow.Security), &ts); err != nil {
		t.Fatalf("unmarshal tls security: %v", err)
	}
	if ts.KeyPEM == "" {
		t.Fatalf("imported keyPem must not be empty")
	}
	if _, err := tls.X509KeyPair([]byte(ts.CertPEM), []byte(ts.KeyPEM)); err != nil {
		t.Fatalf("imported cert/key pair must match: %v", err)
	}
}

func TestInboundSecretsImportLegacyPlaintextEncrypts(t *testing.T) {
	r := openInboundEncryptedRepo(t, "inb-imp.db", testInboundSecretKey)
	now := time.Now().UnixMilli()
	seedInboundSecretNode(t, r, now)
	backup := testInboundSecretBackup(t, now)
	result, err := r.Import(backup, []string{"inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.InboundsImported != 4 {
		t.Fatalf("InboundsImported = %d, want 4 (warnings=%v skipped=%v)", result.InboundsImported, result.ImportWarnings, result.SkippedRows)
	}
	// 落库即加密：四行原值都不应以明文躺在库里。
	for _, id := range []int64{10, 11, 12, 13} {
		raw := readRawInbound(t, r, id)
		for _, secret := range []string{testENCKey, testRealityPriv, testACMEDNSKey, testACMEDNSSecret} {
			if strings.Contains(raw.Settings, secret) || strings.Contains(raw.Security, secret) {
				t.Fatalf("imported inbound %d stored JSON must not contain plaintext %q", id, secret)
			}
		}
	}
	assertInboundSecretImported(t, r)
}

func TestInboundSecretsImportEncryptedRoundTrip(t *testing.T) {
	// 同钥往返：源库落库加密 → 导出（密文）→ JSON 过盘 → 导入 → 读出明文。
	now := time.Now().UnixMilli()
	src := openInboundEncryptedRepo(t, "inb-rt-src.db", testInboundSecretKey)
	seedInboundSecretNode(t, src, now)
	seedInboundSecretKernels(t, src, now)
	for _, row := range testInboundSecretBackupRows(t, now) {
		row := row
		if err := src.CreateNodeInbound(&row); err != nil {
			t.Fatalf("CreateNodeInbound: %v", err)
		}
	}
	backup, err := src.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	rawBackup, err := json.Marshal(backup)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	for _, secret := range []string{testENCKey, testRealityPriv, testACMEDNSKey, testACMEDNSSecret} {
		if strings.Contains(string(rawBackup), secret) {
			t.Fatalf("exported backup JSON must not contain plaintext %q", secret)
		}
	}
	var cycled model.BackupData
	if err := json.Unmarshal(rawBackup, &cycled); err != nil {
		t.Fatalf("unmarshal backup: %v", err)
	}
	dst := openInboundEncryptedRepo(t, "inb-rt-dst.db", testInboundSecretKey)
	seedInboundSecretNode(t, dst, now)
	result, err := dst.Import(&cycled, []string{"inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.InboundsImported != 4 {
		t.Fatalf("InboundsImported = %d, want 4 (warnings=%v skipped=%v)", result.InboundsImported, result.ImportWarnings, result.SkippedRows)
	}
	assertInboundSecretImported(t, dst)
}

func TestInboundSecretsImportWrongKeySkipsAndWarns(t *testing.T) {
	// 异钥恢复：服务端密钥解不开，入站整行跳过 + 回执点名，行不落库。
	now := time.Now().UnixMilli()
	src := openInboundEncryptedRepo(t, "inb-wk-src.db", testInboundSecretKey)
	seedInboundSecretNode(t, src, now)
	seedInboundSecretKernels(t, src, now)
	for _, row := range testInboundSecretBackupRows(t, now) {
		row := row
		if err := src.CreateNodeInbound(&row); err != nil {
			t.Fatalf("CreateNodeInbound: %v", err)
		}
	}
	backup, err := src.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	other := openInboundEncryptedRepo(t, "inb-wk-other.db", otherInboundSecretKey)
	seedInboundSecretNode(t, other, now)
	result, err := other.Import(backup, []string{"inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.InboundsImported != 0 {
		t.Fatalf("InboundsImported = %d, want 0 (undecryptable secrets must not land)", result.InboundsImported)
	}
	if result.SkippedRows["inbounds"] != 4 {
		t.Fatalf("SkippedRows[inbounds] = %d, want 4", result.SkippedRows["inbounds"])
	}
	found := false
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "无法用当前密钥解密") {
			found = true
		}
	}
	if !found {
		t.Fatalf("receipt must warn about undecryptable server secrets, warnings=%v", result.ImportWarnings)
	}
	if n := countWhere(t, other, "node_inbound", "id IN (10,11,12,13)"); n != 0 {
		t.Fatalf("undecryptable inbound rows must not land, got %d", n)
	}
}

func TestInboundSecretsImportWrongKeyAdoptsKeyAndRestores(t *testing.T) {
	// P2-2×P2-3：异钥导入且采纳备份密钥时，入站行须与 SSH 凭据一并
	// 恢复——inboundCrypto 与 sshCrypto 共用同一把密钥，采纳时须
	// 一起换。旧行为只换 sshCrypto，入站行试解密失败被跳过丢弃。
	now := time.Now().UnixMilli()
	// 源面板（密钥 A）：SSH 与入站共用同一把密钥，备份带密钥原文。
	src := openSSHEncryptedRepo(t, "inb-adopt-src.db", testSSHCredentialKey)
	srcInboundCrypto, err := security.NewAESCrypto(testSSHCredentialKey)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	src.SetInboundSecretCrypto(srcInboundCrypto)
	src.SetSSHCredentialKeySecret(testSSHCredentialKey)
	seedInboundSecretNode(t, src, now)
	createRow(t, src, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	seedSSHConfigEncrypted(t, src, 3)
	seedInboundSecretKernels(t, src, now)
	for _, row := range testInboundSecretBackupRows(t, now) {
		row := row
		if err := src.CreateNodeInbound(&row); err != nil {
			t.Fatalf("CreateNodeInbound: %v", err)
		}
	}
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != testSSHCredentialKey {
		t.Fatal("export must carry the SSH credential key for key adoption")
	}
	rawBackup, err := json.Marshal(backup)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	var cycled model.BackupData
	if err := json.Unmarshal(rawBackup, &cycled); err != nil {
		t.Fatalf("unmarshal backup: %v", err)
	}
	// 目标面板（密钥 B）：两把加密器同为密钥 B，备份密钥须被采纳。
	dst := openSSHEncryptedRepo(t, "inb-adopt-dst.db", otherSSHCredentialKey)
	dstInboundCrypto, err := security.NewAESCrypto(otherSSHCredentialKey)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	dst.SetInboundSecretCrypto(dstInboundCrypto)
	dst.SetSSHCredentialKeySecret(otherSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 1, Name: "n1", Secret: "s", ServerIP: "10.0.0.1", Port: "10000-10100",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	// 走 handler 同款路径：ImportContext 在克隆上执行导入（采纳只换
	// 克隆的加密器），再对 live repo 调 AdoptSSHCredentialKey 补换。
	// 直接调 Import 会把采纳换到 live repo 本身，补换调用将因“已是
	// 同密钥”返回 false，并非补换逻辑有问题。
	result, err := dst.ImportContext(context.Background(), &cycled, []string{"nodes", "inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !result.SSHCredentialKeyRestored {
		t.Fatalf("import must report SSHCredentialKeyRestored, result=%+v warnings=%v", result, result.ImportWarnings)
	}
	if result.InboundsImported != 4 {
		t.Fatalf("InboundsImported = %d, want 4 (adopted key must restore inbound rows, warnings=%v skipped=%v)", result.InboundsImported, result.ImportWarnings, result.SkippedRows)
	}
	if result.SkippedRows["inbounds"] != 0 {
		t.Fatalf("SkippedRows[inbounds] = %d, want 0", result.SkippedRows["inbounds"])
	}
	// 模拟 handler.backupImport 的尾步：对 live repo 补换密钥，否则
	// 恢复的行在本进程内仍解不开（要等重启读新密钥文件才恢复）。
	if !dst.AdoptSSHCredentialKey(&cycled) {
		t.Fatal("AdoptSSHCredentialKey must succeed after key-restoring import")
	}
	// SSH 凭据亦须恢复（同一采纳动作的另一半）。
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after key-adopting import: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("restored ssh password = %q, want ssh-pw", cfg.Password.String)
	}
	// 入站行读出为明文原文（采纳后的密钥可解密）。
	assertInboundSecretImported(t, dst)
	// 采纳后不应再有“无法用当前密钥解密”的误警告。
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "无法用当前密钥解密") {
			t.Fatalf("key-adopting import must not warn about undecryptable secrets, warnings=%v", result.ImportWarnings)
		}
	}
}

func TestInboundSecretsDamagedRowPassthroughAndExportFailsClosed(t *testing.T) {
	// R-068 回归：损坏 JSON（解析不出字段值）的行在读面直通——错
	// 误类型与闭合口径仍由 handler 侧既定逻辑决定（解密层不抢先换
	// 错，如 inboundConflictBlockedError）；导出面仍 fail-closed
	// （损坏串里仍可能含明文密钥子串，不得静默原样外泄）。
	r := openInboundEncryptedRepo(t, "inb-dmg.db", testInboundSecretKey)
	seedInboundSecretRow(t, r, 10, int64(1700000000000))
	if err := r.DB().Exec(`UPDATE node_inbound SET settings = ?, security = ? WHERE id = ?`, `{corrupt`, `{bad json`, 10).Error; err != nil {
		t.Fatalf("damage inbound row: %v", err)
	}
	got, err := r.GetNodeInbound(10)
	if err != nil {
		t.Fatalf("GetNodeInbound must pass a damaged row through, got error: %v", err)
	}
	if got.Settings != `{corrupt` || got.Security != `{bad json` {
		t.Fatalf("damaged row must round-trip verbatim, got settings=%q security=%q", got.Settings, got.Security)
	}
	if _, err := r.ExportAll(); err == nil {
		t.Fatal("ExportAll must fail closed on a damaged inbound row, not export it verbatim")
	} else if !strings.Contains(err.Error(), "#10") {
		t.Fatalf("export failure must name the damaged row, got %v", err)
	}
}

func TestInboundSecretsGetFailsClosedOnForeignCiphertext(t *testing.T) {
	// 同一库文件换一把密钥打开：读出必须报错，不返回坏密文。
	path := filepath.Join(t.TempDir(), "inb-rekey.db")
	a, err := Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	ca, err := security.NewAESCrypto(testInboundSecretKey)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	a.SetInboundSecretCrypto(ca)
	seedInboundSecretRow(t, a, 10, int64(1700000000000))
	if err := a.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}
	b, err := Open(path)
	if err != nil {
		t.Fatalf("reopen repo: %v", err)
	}
	defer func() { _ = b.Close() }()
	cb, err := security.NewAESCrypto(otherInboundSecretKey)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	b.SetInboundSecretCrypto(cb)
	if _, err := b.GetNodeInbound(10); err == nil {
		t.Fatal("GetNodeInbound must fail on ciphertext encrypted under a different key")
	}
	if _, err := b.ListNodeInboundsByNode(1); err == nil {
		t.Fatal("ListNodeInboundsByNode must fail on ciphertext encrypted under a different key")
	}
	// 无密钥重开：同样报错，不拿密文当密钥用。
	c, err := Open(path)
	if err != nil {
		t.Fatalf("reopen repo: %v", err)
	}
	defer func() { _ = c.Close() }()
	if _, err := c.GetNodeInbound(10); err == nil {
		t.Fatal("keyless GetNodeInbound must fail on ciphertext")
	}
}

func TestInboundSecretsDecryptFailureEscape(t *testing.T) {
	// R2-P2-3：密钥丢失后坏入站行的逃生口——原始行可读、坏行可
	// 发现、坏行可删、删后列表恢复；好行不受坏行删除口误删。
	r := openInboundEncryptedRepo(t, "inb-escape.db", testInboundSecretKey)
	seedInboundSecretRow(t, r, 10, int64(1700000000000))
	// 模拟密钥丢失：换一把密钥（密钥文件丢失后重新生成）。
	cb, err := security.NewAESCrypto(otherInboundSecretKey)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	r.SetInboundSecretCrypto(cb)

	// 读面仍 fail-closed，且错误须定型为解密失败。
	if _, err := r.GetNodeInbound(10); err == nil || !IsInboundSecretDecryptError(err) {
		t.Fatalf("GetNodeInbound must fail with an inbound-secret decrypt error, got %v", err)
	}
	if _, err := r.ListNodeInbounds(); err == nil {
		t.Fatal("ListNodeInbounds must fail closed on foreign ciphertext")
	}
	// 原始行可读（逃生口的输入），且仍含密文、未被当成明文。
	raw, err := r.GetNodeInboundRaw(10)
	if err != nil || raw == nil {
		t.Fatalf("GetNodeInboundRaw must return the bad row: %v", err)
	}
	if !strings.Contains(raw.Settings, "enc:v1:") {
		t.Fatalf("raw row must still carry ciphertext, settings=%q", raw.Settings)
	}
	fields := r.InboundEncryptedSecretFields(raw)
	if len(fields) != 5 {
		t.Fatalf("encrypted secret fields = %v, want all 5", fields)
	}
	// 坏行可发现：只报非密钥摘要。
	failures, err := r.ListInboundDecryptFailures()
	if err != nil {
		t.Fatalf("ListInboundDecryptFailures: %v", err)
	}
	if len(failures) != 1 || failures[0].ID != 10 || failures[0].Name != "inb-secret" || failures[0].Port != 443 {
		t.Fatalf("decrypt failures = %+v, want exactly the bad row #10", failures)
	}
	// 好行不受坏行删除口误删：新行用当前密钥加密，拒绝删除。
	// （端口须与坏行不同，node_inbound 有端口唯一索引。）
	settings, security := testInboundSecretJSONs(t)
	healthy := &model.NodeInbound{ID: 11, KernelID: 1, NodeID: 1, Name: "inb-secret-healthy", Protocol: "vless",
		Listen: "::", Port: 4443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: int64(1700000000000), UpdatedTime: int64(1700000000000)}
	if err := r.CreateNodeInbound(healthy); err != nil {
		t.Fatalf("CreateNodeInbound healthy row: %v", err)
	}
	if err := r.DeleteUndecryptableNodeInbound(11); err == nil {
		t.Fatal("DeleteUndecryptableNodeInbound must refuse a healthy row")
	}
	// 不存在的行回 ErrNoRows。
	if err := r.DeleteUndecryptableNodeInbound(999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("DeleteUndecryptableNodeInbound(999) = %v, want sql.ErrNoRows", err)
	}
	// 坏行可删，删后列表恢复（只剩好行）。
	if err := r.DeleteUndecryptableNodeInbound(10); err != nil {
		t.Fatalf("DeleteUndecryptableNodeInbound(10): %v", err)
	}
	if got, err := r.GetNodeInboundRaw(10); err != nil || got != nil {
		t.Fatalf("bad row must be gone, got=%+v err=%v", got, err)
	}
	rows, err := r.ListNodeInbounds()
	if err != nil {
		t.Fatalf("list must recover after deleting the bad row: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != 11 {
		t.Fatalf("list after escape = %d rows, want only the healthy row #11", len(rows))
	}
}
