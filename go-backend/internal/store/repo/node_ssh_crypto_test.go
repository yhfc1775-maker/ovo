package repo

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

// B1-2026-F2：节点 SSH 凭据（密码/私钥/口令短语）此前明文存库，备份
// 导出与导入前自动快照均原样外泄。本文件钉住静态加密的完整链路：
// 落库加密、读出解密、存量明文行一次性迁移、备份导出绝不出明文、
// 导入对加密值与明文值双向兼容、异钥备份恢复时回执点名。

const testSSHCredentialKey = "test-only-ssh-credential-key-0123456789"
const otherSSHCredentialKey = "other-test-only-ssh-credential-key-9876"

func openSSHEncryptedRepo(t *testing.T, name, key string) *Repository {
	t.Helper()
	r, err := Open(filepath.Join(t.TempDir(), name))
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

func seedSSHConfigEncrypted(t *testing.T, r *Repository, nodeID int64) {
	t.Helper()
	if err := r.UpsertNodeSSHConfig(nodeID, NftSSHConfigInput{
		Host: "10.0.0.3", Port: 2222, Username: "root", AuthType: "password",
		Password: "ssh-pw", PrivateKey: "ssh-private-key", Passphrase: "ssh-phrase",
		SudoMode: "sudo",
	}, 1700000000000); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
}

func readRawSSHConfig(t *testing.T, r *Repository, nodeID int64) model.NodeSSHConfig {
	t.Helper()
	var cfg model.NodeSSHConfig
	if err := r.DB().Where("node_id = ?", nodeID).First(&cfg).Error; err != nil {
		t.Fatalf("raw read ssh config: %v", err)
	}
	return cfg
}

func TestNodeSSHUpsertEncryptsAtRestAndGetDecrypts(t *testing.T) {
	r := openSSHEncryptedRepo(t, "ssh-enc.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, r, 3)

	// 落库值必须是密文：带 enc:v1: 前缀，且不含任何明文凭据。
	raw := readRawSSHConfig(t, r, 3)
	for _, field := range []string{raw.Password.String, raw.PrivateKey.String, raw.Passphrase.String} {
		if !strings.HasPrefix(field, "enc:v1:") {
			t.Fatalf("stored value = %q, want enc:v1: prefix", field)
		}
	}
	for _, secret := range []string{"ssh-pw", "ssh-private-key", "ssh-phrase"} {
		if strings.Contains(raw.Password.String, secret) || strings.Contains(raw.PrivateKey.String, secret) || strings.Contains(raw.Passphrase.String, secret) {
			t.Fatalf("ciphertext must not contain plaintext %q", secret)
		}
	}
	// 读出经 Get 解密回明文，调用方（runner/保值逻辑）行为不变。
	cfg, err := r.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig: %v", err)
	}
	if cfg.Password.String != "ssh-pw" || cfg.PrivateKey.String != "ssh-private-key" || cfg.Passphrase.String != "ssh-phrase" {
		t.Fatalf("decrypted config = %+v, want plaintext secrets", cfg)
	}
	// 空凭据仍落 NULL，不进加密器。
	if err := r.UpsertNodeSSHConfig(4, NftSSHConfigInput{
		Host: "10.0.0.4", Port: 22, Username: "root", AuthType: "private_key",
		PrivateKey: "k", SudoMode: "none",
	}, 1700000000000); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
	raw4 := readRawSSHConfig(t, r, 4)
	if raw4.Password.Valid || raw4.Passphrase.Valid {
		t.Fatalf("empty secrets must stay NULL, got %+v", raw4)
	}
}

func TestNodeSSHLegacyPlaintextReadsAndMigrates(t *testing.T) {
	r := openSSHEncryptedRepo(t, "ssh-mig.db", testSSHCredentialKey)
	now := int64(1700000000000)
	// 存量明文行（加密前直接落库的旧数据）。
	createRow(t, r, &model.NodeSSHConfig{NodeID: 5, Host: "10.0.0.5", Port: 22, Username: "root",
		AuthType: "password", Password: sql.NullString{String: "legacy-pw", Valid: true},
		PrivateKey:  sql.NullString{String: "legacy-key", Valid: true},
		CreatedTime: now, UpdatedTime: now})
	// 迁移前读出仍为明文（兼容），迁移后落库为密文、读出仍为明文。
	cfg, err := r.GetNodeSSHConfig(5)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig: %v", err)
	}
	if cfg.Password.String != "legacy-pw" || cfg.PrivateKey.String != "legacy-key" {
		t.Fatalf("pre-migration read = %+v, want legacy plaintext", cfg)
	}
	migrated, err := r.MigrateNodeSSHCredentials()
	if err != nil {
		t.Fatalf("MigrateNodeSSHCredentials: %v", err)
	}
	if migrated != 1 {
		t.Fatalf("migrated = %d, want 1", migrated)
	}
	raw := readRawSSHConfig(t, r, 5)
	if !strings.HasPrefix(raw.Password.String, "enc:v1:") || !strings.HasPrefix(raw.PrivateKey.String, "enc:v1:") {
		t.Fatalf("post-migration stored values must be ciphertext, got %+v", raw)
	}
	cfg, err = r.GetNodeSSHConfig(5)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig: %v", err)
	}
	if cfg.Password.String != "legacy-pw" || cfg.PrivateKey.String != "legacy-key" {
		t.Fatalf("post-migration read = %+v, want legacy plaintext", cfg)
	}
	// 幂等：二次迁移零行。
	migrated, err = r.MigrateNodeSSHCredentials()
	if err != nil {
		t.Fatalf("MigrateNodeSSHCredentials: %v", err)
	}
	if migrated != 0 {
		t.Fatalf("second migration = %d, want 0", migrated)
	}
}

func TestNodeSSHExportNeverContainsPlaintext(t *testing.T) {
	// 有密钥：导出只出密文。
	r := openSSHEncryptedRepo(t, "ssh-exp.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, r, 3)
	backup, err := r.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if len(backup.NodeSSHConfigs) != 1 {
		t.Fatalf("exported ssh configs = %d, want 1", len(backup.NodeSSHConfigs))
	}
	raw, err := json.Marshal(backup)
	if err != nil {
		t.Fatalf("marshal backup: %v", err)
	}
	for _, secret := range []string{"ssh-pw", "ssh-private-key", "ssh-phrase"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("exported backup JSON must not contain plaintext %q", secret)
		}
	}
	if !strings.HasPrefix(backup.NodeSSHConfigs[0].Password, "enc:v1:") {
		t.Fatalf("exported password = %q, want enc:v1: ciphertext", backup.NodeSSHConfigs[0].Password)
	}
	// 无密钥（降级模式）：导出脱敏为空，绝不出明文。
	plain, err := Open(filepath.Join(t.TempDir(), "ssh-exp-plain.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = plain.Close() }()
	createRow(t, plain, &model.NodeSSHConfig{NodeID: 3, Host: "10.0.0.3", Port: 2222, Username: "root",
		AuthType: "password", Password: sql.NullString{String: "ssh-pw", Valid: true},
		CreatedTime: 1700000000000, UpdatedTime: 1700000000000})
	backup, err = plain.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if len(backup.NodeSSHConfigs) != 1 || backup.NodeSSHConfigs[0].Password != "" {
		t.Fatalf("keyless export must redact credentials, got %+v", backup.NodeSSHConfigs)
	}
}

func TestNodeSSHImportLegacyPlaintextEncrypts(t *testing.T) {
	r := openSSHEncryptedRepo(t, "ssh-imp.db", testSSHCredentialKey)
	createRow(t, r, &model.Node{ID: 7, Name: "n7", Secret: "s", ServerIP: "10.0.0.7", Port: "1000-2000",
		CreatedTime: 1700000000000, UpdatedTime: sql.NullInt64{Int64: 1700000000000, Valid: true}})
	// 旧备份（明文凭据）导入：落库即加密，读出为明文。
	backup := &model.BackupData{Version: "1.0", NodeSSHConfigs: []model.NodeSSHConfigBackup{
		{NodeID: 7, Host: "10.0.0.7", Port: 2222, Username: "root", AuthType: "password", Password: "old-backup-pw", SudoMode: "none", CreatedTime: 1700000000000},
	}}
	if _, err := r.Import(backup, []string{"nodes"}); err != nil {
		t.Fatalf("Import: %v", err)
	}
	raw := readRawSSHConfig(t, r, 7)
	if !strings.HasPrefix(raw.Password.String, "enc:v1:") {
		t.Fatalf("imported legacy password must be encrypted at rest, got %q", raw.Password.String)
	}
	cfg, err := r.GetNodeSSHConfig(7)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig: %v", err)
	}
	if cfg.Password.String != "old-backup-pw" {
		t.Fatalf("imported password = %q, want old-backup-pw", cfg.Password.String)
	}
}

func TestNodeSSHImportEncryptedRoundTripAndWrongKeyWarns(t *testing.T) {
	// 同钥往返：导出（密文）→ 导入 → 读出明文。
	src := openSSHEncryptedRepo(t, "ssh-rt-src.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, src, 3)
	backup, err := src.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	dst := openSSHEncryptedRepo(t, "ssh-rt-dst.db", testSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: 1700000000000, UpdatedTime: sql.NullInt64{Int64: 1700000000000, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.NodeSSHConfigsImported != 1 {
		t.Fatalf("imported = %d, want 1", result.NodeSSHConfigsImported)
	}
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("round-tripped password = %q, want ssh-pw", cfg.Password.String)
	}
	// 异钥恢复：密文落库但无法解密，回执必须点名、读出必须报错
	// （坏密文绝不静默当成错误密码去拨号）。
	other := openSSHEncryptedRepo(t, "ssh-rt-other.db", otherSSHCredentialKey)
	createRow(t, other, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: 1700000000000, UpdatedTime: sql.NullInt64{Int64: 1700000000000, Valid: true}})
	result, err = other.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	found := false
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "无法用当前密钥解密") {
			found = true
		}
	}
	if !found {
		t.Fatalf("receipt must warn about undecryptable credentials, warnings=%v", result.ImportWarnings)
	}
	if _, err := other.GetNodeSSHConfig(3); err == nil {
		t.Fatal("GetNodeSSHConfig must fail on ciphertext encrypted under a different key")
	}
}

func TestNodeSSHGetFailsClosedOnForeignCiphertext(t *testing.T) {
	// 同一库文件换一把密钥打开：读出必须报错，不返回坏密文。
	path := filepath.Join(t.TempDir(), "ssh-rekey.db")
	a, err := Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	ca, err := security.NewAESCrypto(testSSHCredentialKey)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	a.SetSSHCredentialCrypto(ca)
	seedSSHConfigEncrypted(t, a, 3)
	if err := a.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}
	b, err := Open(path)
	if err != nil {
		t.Fatalf("reopen repo: %v", err)
	}
	defer func() { _ = b.Close() }()
	cb, err := security.NewAESCrypto(otherSSHCredentialKey)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	b.SetSSHCredentialCrypto(cb)
	if _, err := b.GetNodeSSHConfig(3); err == nil {
		t.Fatal("GetNodeSSHConfig must fail on ciphertext encrypted under a different key")
	}
}

func TestNodeSSHCollectionListDecrypts(t *testing.T) {
	// B1-2026-F2：采集枚举（ListNftablesNodesForCollection）是 Get
	// 之外的第二条凭据读出路径（原始 JOIN 直读），须同样解密——
	// 否则下游 runner 拿密文当密码拨号，采集整轮失败。
	path := filepath.Join(t.TempDir(), "ssh-coll.db")
	a, err := Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	ca, err := security.NewAESCrypto(testSSHCredentialKey)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	a.SetSSHCredentialCrypto(ca)
	now := int64(1700000000000)
	if err := a.DB().Exec(`INSERT INTO node(id, name, secret, server_ip, port, created_time, updated_time, status, tcp_listen_addr, udp_listen_addr, inx, forward_mode) VALUES(?, ?, 'secret', ?, '1000-2000', ?, ?, ?, '[::]', '[::]', 0, ?)`,
		9, "node", "198.51.100.1", now, now, 1, "nftables").Error; err != nil {
		t.Fatalf("insert node: %v", err)
	}
	seedSSHConfigEncrypted(t, a, 9)
	nodes, err := a.ListNftablesNodesForCollection()
	if err != nil {
		t.Fatalf("ListNftablesNodesForCollection: %v", err)
	}
	if len(nodes) != 1 || nodes[0].Config.Password.String != "ssh-pw" {
		t.Fatalf("collection nodes = %+v, want 1 node with decrypted password", nodes)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}
	// 异钥重开：坏密文行被跳过并点名，不报错、不拖死整轮。
	b, err := Open(path)
	if err != nil {
		t.Fatalf("reopen repo: %v", err)
	}
	defer func() { _ = b.Close() }()
	cb, err := security.NewAESCrypto(otherSSHCredentialKey)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	b.SetSSHCredentialCrypto(cb)
	nodes, err = b.ListNftablesNodesForCollection()
	if err != nil {
		t.Fatalf("ListNftablesNodesForCollection must not fail on undecryptable rows: %v", err)
	}
	if len(nodes) != 0 {
		t.Fatalf("undecryptable node must be skipped, got %+v", nodes)
	}
}

func TestNodeSSHMigrationWithoutKeyIsNoop(t *testing.T) {
	r, err := Open(filepath.Join(t.TempDir(), "ssh-nokey.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = r.Close() }()
	migrated, err := r.MigrateNodeSSHCredentials()
	if err != nil {
		t.Fatalf("MigrateNodeSSHCredentials: %v", err)
	}
	if migrated != 0 {
		t.Fatalf("keyless migration = %d, want 0", migrated)
	}
}
