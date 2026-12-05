package repo

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go-backend/internal/store/model"
)

// R3-P2-3：密钥来自环境变量 OVO_SSH_CREDENTIAL_KEY 时，采纳备份密
// 钥只是“重启前有效”——环境变量优先于密钥文件，采纳只写文件，
// 一重启环境变量旧密钥又占上风，刚恢复的行全解不开。本文件钉住
// 方案 (a) 拒绝采纳：Import 与 handler 补换 AdoptSSHCredentialKey
// 共用 backupSSHCredentialKeyAdoptableFor 判定，两入口同拒；回执
// 必须点名环境变量并给出正确流程（先改环境变量后重启再导），不
// 得再出现“密钥文件已更新，可直接使用”。文件来源密钥时行为不变。

func TestEnvKeyImportRefusesBackupKeyAdoption(t *testing.T) {
	// ① SSH 面：目标面板当前密钥来自环境变量，导入异钥备份必须
	// 拒绝采纳、回执点名环境变量、不写密钥文件、现行密钥不动。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	dst.SetSSHCredentialKeyFromEnv(true)
	// 目标库已有现密钥可解的 SSH 行（节点 9）：拒绝后它必须仍可
	// 解密——环境变量拒绝判在现存行扫描之前，回执应是环境变量
	// 理由，而非“1 行加密数据”的现存行理由。
	seedSSHConfigEncrypted(t, dst, 9)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("env-key import must not adopt the backup key")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsContain(t, result.ImportWarnings, "环境变量")
	r2p21WarningsContain(t, result.ImportWarnings, "OVO_SSH_CREDENTIAL_KEY")
	r2p21WarningsContain(t, result.ImportWarnings, "重启")
	r2p21WarningsNotContain(t, result.ImportWarnings, "密钥文件已更新")
	r2p21WarningsNotContain(t, result.ImportWarnings, "可直接使用")
	r2p21WarningsNotContain(t, result.ImportWarnings, "1 行加密数据")
	if _, err := os.Stat(filepath.Join(dstDir, "ssh_credential_key")); !os.IsNotExist(err) {
		t.Fatalf("key file must not be created when adoption is refused, stat err = %v", err)
	}
	cfg, err := dst.GetNodeSSHConfig(9)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig(9) after refused import: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("target ssh password = %q, want ssh-pw", cfg.Password.String)
	}
	// ② handler 补换入口同拒：Import 已拒，live repo 再调 Adopt
	// 也必须返回 false、不换现行密钥。
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must refuse when the current key comes from an environment variable")
	}
	cfg, err = dst.GetNodeSSHConfig(9)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig(9) after refused adoption: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("target ssh password after refused adoption = %q, want ssh-pw", cfg.Password.String)
	}
}

func TestEnvKeyInboundOnlyImportRefusesBackupKeyAdoption(t *testing.T) {
	// ③ 入站面：只导 inbounds 时同样触发采纳判定（R2-P2-2 扩大的
	// 波及面），环境变量来源时也必须拒绝——入站行被跳过、回执
	// 点名环境变量，而不是采纳后重启全废。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	dst.SetSSHCredentialKeyFromEnv(true)
	seedInboundSecretNode(t, dst, now)
	result, err := dst.Import(backup, []string{"inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("env-key inbounds-only import must not adopt the backup key")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsContain(t, result.ImportWarnings, "OVO_SSH_CREDENTIAL_KEY")
	r2p21WarningsNotContain(t, result.ImportWarnings, "密钥文件已更新")
	if result.InboundsImported != 0 || result.SkippedRows["inbounds"] != 4 {
		t.Fatalf("unadopted inbound rows must be skipped, imported=%d skipped=%v", result.InboundsImported, result.SkippedRows)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "ssh_credential_key")); !os.IsNotExist(err) {
		t.Fatalf("key file must not be created when adoption is refused, stat err = %v", err)
	}
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must refuse an inbounds-only backup when the current key comes from an environment variable")
	}
}

func TestFileKeyImportStillAdoptsBackupKey(t *testing.T) {
	// ④ 对照：文件来源密钥（默认、未注环境变量标志）时采纳行为
	// 不变——空库异钥导入仍采纳、落盘密钥文件、回执仍是旧文案。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	dst.SetSSHCredentialKeyFromEnv(false)
	seedInboundSecretNode(t, dst, now)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes", "inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !result.SSHCredentialKeyRestored {
		t.Fatalf("file-key import must still adopt the backup key, result=%+v warnings=%v", result, result.ImportWarnings)
	}
	r2p21WarningsNotContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsNotContain(t, result.ImportWarnings, "环境变量")
	r2p21WarningsContain(t, result.ImportWarnings, "密钥文件已更新")
	data, err := os.ReadFile(filepath.Join(dstDir, "ssh_credential_key"))
	if err != nil {
		t.Fatalf("restored key file must exist: %v", err)
	}
	if strings.TrimSpace(string(data)) != testSSHCredentialKey {
		t.Fatal("restored key file must contain the backup key")
	}
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after adoption: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("restored ssh password = %q, want ssh-pw", cfg.Password.String)
	}
	assertInboundSecretImported(t, dst)
}

func TestFileKeyAdoptSSHCredentialKeyStillAdopts(t *testing.T) {
	// ⑤ 对照：文件来源时 handler 补换入口仍采纳。
	src := openSSHEncryptedRepo(t, "r3p23-adopt-src.db", testSSHCredentialKey)
	src.SetSSHCredentialKeySecret(testSSHCredentialKey)
	seedSSHConfigEncrypted(t, src, 3)
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	dst := openSSHEncryptedRepo(t, "r3p23-adopt-dst.db", otherSSHCredentialKey)
	dst.SetSSHCredentialKeyFromEnv(false)
	raw := readRawSSHConfig(t, src, 3)
	createRow(t, dst, &model.NodeSSHConfig{NodeID: 3, Host: "10.0.0.3", Port: 2222, Username: "root",
		AuthType: "password", Password: raw.Password, PrivateKey: raw.PrivateKey, Passphrase: raw.Passphrase,
		SudoMode: "sudo", CreatedTime: 1700000000000, UpdatedTime: 1700000000000})
	if !dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must still adopt when the current key comes from a file")
	}
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after adoption: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("password after adoption = %q, want ssh-pw", cfg.Password.String)
	}
}
