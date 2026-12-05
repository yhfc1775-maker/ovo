package repo

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

// P2-2：密钥丢了 = 全部节点 SSH 凭据永久丢失，且面板里修不回来。
// 本文件钉住兜底链路：启动状态检查、备份带密钥导出/导入恢复、降级
// 导出警告、原始读与删除入口。

func openSSHRepoWithKey(t *testing.T, path, key string) *Repository {
	t.Helper()
	r, err := Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	if key != "" {
		c, err := security.NewAESCrypto(key)
		if err != nil {
			t.Fatalf("test ssh crypto: %v", err)
		}
		r.SetSSHCredentialCrypto(c)
	}
	return r
}

func TestSSHCredentialKeyStatusDetectsFreshKeyLoss(t *testing.T) {
	// 库里有 enc:v1: 行，密钥换成新生成的另一把：状态必须报
	// EncryptedRows=1、UndecryptableRows=1（启动告警的输入）。
	path := filepath.Join(t.TempDir(), "ssh-keyloss.db")
	a := openSSHRepoWithKey(t, path, testSSHCredentialKey)
	seedSSHConfigEncrypted(t, a, 3)
	if err := a.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}

	b := openSSHRepoWithKey(t, path, otherSSHCredentialKey)
	st, err := b.SSHCredentialKeyStatus()
	if err != nil {
		t.Fatalf("SSHCredentialKeyStatus: %v", err)
	}
	if st.EncryptedRows != 1 || st.UndecryptableRows != 1 || !st.KeyConfigured {
		t.Fatalf("status with fresh key = %+v, want {EncryptedRows:1 UndecryptableRows:1 KeyConfigured:true}", st)
	}
	has, err := b.HasEncryptedNodeSSHCredentials()
	if err != nil || !has {
		t.Fatalf("HasEncryptedNodeSSHCredentials = %v, %v, want true, nil", has, err)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}

	// 对照：原密钥重开，加密行仍可解密，UndecryptableRows=0。
	c := openSSHRepoWithKey(t, path, testSSHCredentialKey)
	st, err = c.SSHCredentialKeyStatus()
	if err != nil {
		t.Fatalf("SSHCredentialKeyStatus: %v", err)
	}
	if st.EncryptedRows != 1 || st.UndecryptableRows != 0 {
		t.Fatalf("status with original key = %+v, want {EncryptedRows:1 UndecryptableRows:0}", st)
	}

	// 对照：空库无加密行。
	empty := openSSHEncryptedRepo(t, "ssh-keyloss-empty.db", testSSHCredentialKey)
	st, err = empty.SSHCredentialKeyStatus()
	if err != nil {
		t.Fatalf("SSHCredentialKeyStatus: %v", err)
	}
	if st.EncryptedRows != 0 || st.UndecryptableRows != 0 {
		t.Fatalf("status on empty repo = %+v, want zeros", st)
	}
}

func TestNodeSSHExportIncludesKeyAndImportRestoresIt(t *testing.T) {
	// 源面板（密钥 A）：显式 opt-in 导出必须把密钥原文带进备份，
	// 备份自洽可恢复（B1-NEW-01：默认导出不带密钥，见
	// TestB1New01BackupDefaultOmitsKeyOptInIncludes）。
	srcDir := t.TempDir()
	src := openSSHRepoWithKey(t, filepath.Join(srcDir, "src.db"), testSSHCredentialKey)
	src.SetSSHCredentialKeySecret(testSSHCredentialKey)
	seedSSHConfigEncrypted(t, src, 3)
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != testSSHCredentialKey {
		t.Fatal("export must include the SSH credential key when it carries encrypted credentials")
	}
	if len(backup.SSHCredentialWarnings) != 0 {
		t.Fatalf("export with key must not warn, got %v", backup.SSHCredentialWarnings)
	}

	// 目标面板（密钥 B，模拟丢密钥后新生成一把的面板）：导入必须采
	// 纳备份密钥、落盘密钥文件，恢复出的凭据当下即可解密。
	dstDir := t.TempDir()
	dst := openSSHRepoWithKey(t, filepath.Join(dstDir, "dst.db"), otherSSHCredentialKey)
	dst.SetSSHCredentialKeySecret(otherSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: 1700000000000, UpdatedTime: sql.NullInt64{Int64: 1700000000000, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !result.SSHCredentialKeyRestored {
		t.Fatalf("import must report SSHCredentialKeyRestored, result=%+v warnings=%v", result, result.ImportWarnings)
	}
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after key-restoring import: %v", err)
	}
	if cfg.Password.String != "ssh-pw" || cfg.PrivateKey.String != "ssh-private-key" || cfg.Passphrase.String != "ssh-phrase" {
		t.Fatalf("restored config = %+v, want plaintext secrets", cfg)
	}
	// 密钥文件已落盘到目标库同级目录、0600、内容为密钥 A。
	keyPath := filepath.Join(dstDir, "ssh_credential_key")
	data, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("restored key file must exist: %v", err)
	}
	if strings.TrimSpace(string(data)) != testSSHCredentialKey {
		t.Fatal("restored key file must contain the backup key, not the fresh key")
	}
	info, err := os.Stat(keyPath)
	if err != nil {
		t.Fatalf("stat key file: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("restored key file mode = %o, want 0600", got)
	}
	// 采纳了备份密钥后，不应再有“无法用当前密钥解密”的误警告。
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "无法用当前密钥解密") {
			t.Fatalf("key-restoring import must not warn about undecryptable credentials, warnings=%v", result.ImportWarnings)
		}
	}
	// 导入后重启（重开 + 读落盘密钥文件）：凭据仍可解密。
	if err := dst.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read key file: %v", err)
	}
	reopened := openSSHRepoWithKey(t, filepath.Join(dstDir, "dst.db"), strings.TrimSpace(string(raw)))
	cfg, err = reopened.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after reopen with restored key file: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("password after reopen = %q, want ssh-pw", cfg.Password.String)
	}
}

func TestNodeSSHExportEncryptedWithoutKeySecretWarns(t *testing.T) {
	// 有加密器、但仓储未持有密钥原文（如直接构造的旧仓储）：导出只
	// 出密文，备份内必须警告“无法独立恢复”，不得静默。
	r := openSSHEncryptedRepo(t, "ssh-exp-nokey.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, r, 3)
	backup, err := r.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != "" {
		t.Fatal("export without key secret must not include a key")
	}
	found := false
	for _, w := range backup.SSHCredentialWarnings {
		if strings.Contains(w, "无法独立恢复") {
			found = true
		}
	}
	if !found {
		t.Fatalf("export must warn the backup cannot be restored standalone, warnings=%v", backup.SSHCredentialWarnings)
	}
}

func TestNodeSSHExportDegradedModeWarns(t *testing.T) {
	// 降级模式（无密钥）：凭据被脱敏丢弃，备份内必须点名警告，不得
	// 让用户拿到一份缺凭据的备份却浑然不知。
	r, err := Open(filepath.Join(t.TempDir(), "ssh-exp-degraded.db"))
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	defer func() { _ = r.Close() }()
	createRow(t, r, &model.NodeSSHConfig{NodeID: 3, Host: "10.0.0.3", Port: 2222, Username: "root",
		AuthType: "password", Password: sql.NullString{String: "ssh-pw", Valid: true},
		CreatedTime: 1700000000000, UpdatedTime: 1700000000000})
	backup, err := r.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if len(backup.NodeSSHConfigs) != 1 || backup.NodeSSHConfigs[0].Password != "" {
		t.Fatalf("keyless export must redact credentials, got %+v", backup.NodeSSHConfigs)
	}
	found := false
	for _, w := range backup.SSHCredentialWarnings {
		if strings.Contains(w, "脱敏丢弃") {
			found = true
		}
	}
	if !found {
		t.Fatalf("degraded export must warn credentials were dropped, warnings=%v", backup.SSHCredentialWarnings)
	}
}

func TestNodeSSHImportWrongKeyStillWarnsWithoutBackupKey(t *testing.T) {
	// 旧备份（无 sshCredentialKey 字段）：异钥恢复仍按旧口径——回执
	// 点名警告、读出报错，行为不变。
	src := openSSHEncryptedRepo(t, "ssh-rt-nokey-src.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, src, 3)
	backup, err := src.ExportAll()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != "" {
		t.Fatal("legacy-style export must not carry a key")
	}
	dst := openSSHEncryptedRepo(t, "ssh-rt-nokey-dst.db", otherSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: 1700000000000, UpdatedTime: sql.NullInt64{Int64: 1700000000000, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("import without a backup key must not report key restored")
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
}

func TestGetNodeSSHConfigRawReturnsCiphertext(t *testing.T) {
	r := openSSHEncryptedRepo(t, "ssh-raw.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, r, 3)
	raw, err := r.GetNodeSSHConfigRaw(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfigRaw: %v", err)
	}
	if !strings.HasPrefix(raw.Password.String, "enc:v1:") {
		t.Fatalf("raw password = %q, want enc:v1: ciphertext", raw.Password.String)
	}
	if raw.Host != "10.0.0.3" || raw.Port != 2222 || raw.Username != "root" {
		t.Fatalf("raw row plaintext fields = %+v, want host/port/username intact", raw)
	}
	if _, err := r.GetNodeSSHConfigRaw(999); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetNodeSSHConfigRaw on missing row = %v, want sql.ErrNoRows", err)
	}
}

func TestDeleteNodeSSHConfig(t *testing.T) {
	r := openSSHEncryptedRepo(t, "ssh-del.db", testSSHCredentialKey)
	seedSSHConfigEncrypted(t, r, 3)
	if err := r.DeleteNodeSSHConfig(3); err != nil {
		t.Fatalf("DeleteNodeSSHConfig: %v", err)
	}
	if _, err := r.GetNodeSSHConfig(3); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetNodeSSHConfig after delete = %v, want sql.ErrNoRows", err)
	}
	if err := r.DeleteNodeSSHConfig(3); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("second DeleteNodeSSHConfig = %v, want sql.ErrNoRows", err)
	}
}

func TestAdoptSSHCredentialKey(t *testing.T) {
	// live repo 换密钥入口（handler 在 Import 成功后对 live repo 补
	// 换）：备份密钥能解、当前密钥不能解时换；已是同一密钥时不动。
	src := openSSHEncryptedRepo(t, "ssh-adopt-src.db", testSSHCredentialKey)
	src.SetSSHCredentialKeySecret(testSSHCredentialKey)
	seedSSHConfigEncrypted(t, src, 3)
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	// 目标库：同一密文行，但当前密钥是另一把，读出先失败。
	dst := openSSHEncryptedRepo(t, "ssh-adopt-dst.db", otherSSHCredentialKey)
	raw := readRawSSHConfig(t, src, 3)
	createRow(t, dst, &model.NodeSSHConfig{NodeID: 3, Host: "10.0.0.3", Port: 2222, Username: "root",
		AuthType: "password", Password: raw.Password, PrivateKey: raw.PrivateKey, Passphrase: raw.Passphrase,
		SudoMode: "sudo", CreatedTime: 1700000000000, UpdatedTime: 1700000000000})
	if _, err := dst.GetNodeSSHConfig(3); err == nil {
		t.Fatal("GetNodeSSHConfig must fail before adoption")
	}
	if !dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must adopt a backup key that decrypts the backup ciphertext")
	}
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after adoption: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("password after adoption = %q, want ssh-pw", cfg.Password.String)
	}
	// 第二次调用：当前密钥已是备份密钥，不再重复采纳。
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("second AdoptSSHCredentialKey must not re-adopt an already-current key")
	}
}

// ─── R2-P2-1：合并导入采纳备份密钥会弄坏目标面板原有数据 ──────────
// A 面板备份导进已有数据的 B 面板时，只要 B 还有当前密钥可解的加密
// 行，就不许用 A 的密钥换掉 B 的密钥；只在 B 无现存加密行、或现存
// 行也能被 A 的密钥解开时才采纳。拒绝时回执必须点名。

func buildR2P21SourceBackup(t *testing.T, now int64) (*Repository, *model.BackupData) {
	t.Helper()
	src := openSSHEncryptedRepo(t, "r2p21-src.db", testSSHCredentialKey)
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
		t.Fatal("source export must carry the backup key")
	}
	return src, backup
}

func openR2P21TargetRepo(t *testing.T, dir, name, key string) *Repository {
	t.Helper()
	r := openSSHRepoWithKey(t, filepath.Join(dir, name), key)
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	r.SetInboundSecretCrypto(c)
	r.SetSSHCredentialKeySecret(key)
	return r
}

func r2p21WarningsContain(t *testing.T, warnings []string, substr string) {
	t.Helper()
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return
		}
	}
	t.Fatalf("warnings must contain %q, got %v", substr, warnings)
}

func r2p21WarningsNotContain(t *testing.T, warnings []string, substr string) {
	t.Helper()
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			t.Fatalf("warnings must not contain %q, got %v", substr, warnings)
		}
	}
}

func TestMergeImportRefusesBackupKeyWhenTargetSSHRowUsesCurrentKey(t *testing.T) {
	// ① SSH 面：B 原有节点 9 的 SSH 配置用 B 密钥加密（备份里没有
	// 节点 9），导入 A 备份必须拒绝采纳，节点 9 导入后仍可解密。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	seedSSHConfigEncrypted(t, dst, 9)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("merge import must not adopt the backup key while target rows use the current key")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsContain(t, result.ImportWarnings, "1 行加密数据")
	cfg, err := dst.GetNodeSSHConfig(9)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig(9) after refused import: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("target ssh password = %q, want ssh-pw", cfg.Password.String)
	}
	if _, err := os.Stat(filepath.Join(dstDir, "ssh_credential_key")); !os.IsNotExist(err) {
		t.Fatalf("key file must not be created when adoption is refused, stat err = %v", err)
	}
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must refuse while target rows use the current key")
	}
}

func TestMergeImportRefusesBackupKeyWhenTargetInboundRowUsesCurrentKey(t *testing.T) {
	// ① 入站面：B 原有入站行 20 用 B 密钥加密（备份行是 10-13），
	// 导入 A 备份必须拒绝采纳，入站行 20 导入后仍可解密；备份的入
	// 站行因未采纳而被跳过、回执点名，不得静默丢。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	seedInboundSecretRow(t, dst, 20, now)
	seedInboundSecretNode(t, dst, now)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes", "inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("merge import must not adopt the backup key while target inbound rows use the current key")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsContain(t, result.ImportWarnings, "1 行加密数据")
	got, err := dst.GetNodeInbound(20)
	if err != nil {
		t.Fatalf("GetNodeInbound(20) after refused import: %v", err)
	}
	assertInboundSecretsPlaintext(t, *got)
	if result.InboundsImported != 0 || result.SkippedRows["inbounds"] != 4 {
		t.Fatalf("unadopted inbound rows must be skipped, imported=%d skipped=%v", result.InboundsImported, result.SkippedRows)
	}
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must refuse while target inbound rows use the current key")
	}
}

func TestMergeImportAdoptsBackupKeyWhenTargetHasNoEncryptedRows(t *testing.T) {
	// ② 目标库无现存加密行：采纳行为不变，SSH 与入站一并恢复。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	seedInboundSecretNode(t, dst, now)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes", "inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !result.SSHCredentialKeyRestored {
		t.Fatalf("import into an empty target must adopt the backup key, result=%+v warnings=%v", result, result.ImportWarnings)
	}
	r2p21WarningsNotContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig after adoption: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("restored ssh password = %q, want ssh-pw", cfg.Password.String)
	}
	assertInboundSecretImported(t, dst)
}

func TestMergeImportAdoptsBackupKeyWhenExistingRowsDecryptWithBackupKey(t *testing.T) {
	// ③ 现存行也能被备份密钥解开（当前密钥解不开的旧密钥行）：采
	// 纳不废掉任何现存行，放行。现存行以 A 密文原样落库模拟。
	now := int64(1700000000000)
	src, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	rawSSH := readRawSSHConfig(t, src, 3)
	createRow(t, dst, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
		AuthType: "password", Password: rawSSH.Password, PrivateKey: rawSSH.PrivateKey, Passphrase: rawSSH.Passphrase,
		SudoMode: "sudo", CreatedTime: now, UpdatedTime: now})
	rawIn := readRawInbound(t, src, 10)
	createRow(t, dst, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-old", Protocol: "vless",
		Listen: "::", Port: 443, Settings: rawIn.Settings, Security: rawIn.Security, Transport: rawIn.Transport,
		Enabled: 1, CreatedTime: now, UpdatedTime: now})
	seedInboundSecretNode(t, dst, now)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes", "inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !result.SSHCredentialKeyRestored {
		t.Fatalf("import must adopt the backup key when existing rows also decrypt with it, result=%+v warnings=%v", result, result.ImportWarnings)
	}
	r2p21WarningsNotContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	cfg, err := dst.GetNodeSSHConfig(9)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig(9) after adoption: %v", err)
	}
	if cfg.Password.String != "ssh-pw" {
		t.Fatalf("existing ssh password = %q, want ssh-pw", cfg.Password.String)
	}
	got, err := dst.GetNodeInbound(20)
	if err != nil {
		t.Fatalf("GetNodeInbound(20) after adoption: %v", err)
	}
	// 行 20 拷自源库 ENC 行（只有 encryptionSecret 一个密钥字段），
	// 只验该字段解密回明文——五字段齐全的断言只适用于
	// seedInboundSecretRow 造的行。
	var es struct {
		EncryptionSecret string `json:"encryptionSecret"`
	}
	if err := json.Unmarshal([]byte(got.Settings), &es); err != nil {
		t.Fatalf("unmarshal inbound settings: %v", err)
	}
	if es.EncryptionSecret != testENCKey {
		t.Fatalf("existing encryptionSecret = %q, want %q", es.EncryptionSecret, testENCKey)
	}
}

// R3-P2-1：风险扫描必须按字段判定。一行里字段混用两把密钥时（换
// 密钥后只改过密码），旧的按行取“或”会漏判、照样采纳，采纳后该行
// 只认现密钥的字段永久解不开。以下夹具直接钉住
// existingEncryptedRowsAtRiskByBackupKey 的计数，再由两条导入级
// 测试钉住“混钥行拒绝采纳”。

// r3p21EncryptWithKey 用指定密钥加密一个明文值，返回 enc:v1: 落
// 库形态（只用于测试夹具，不是真实凭据）。
func r3p21EncryptWithKey(t *testing.T, key, plain string) string {
	t.Helper()
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test crypto: %v", err)
	}
	ct, err := c.Encrypt([]byte(plain))
	if err != nil {
		t.Fatalf("test encrypt: %v", err)
	}
	return "enc:v1:" + ct
}

// r3p21InboundJSONs 把给定的密钥字段值拼成入站 settings/security
// JSON（其余字段留空，只测风险扫描的字段口径）。
func r3p21InboundJSONs(t *testing.T, settings, security map[string]string) (string, string) {
	t.Helper()
	sb, err := json.Marshal(settings)
	if err != nil {
		t.Fatalf("marshal settings: %v", err)
	}
	kb, err := json.Marshal(security)
	if err != nil {
		t.Fatalf("marshal security: %v", err)
	}
	return string(sb), string(kb)
}

func TestExistingEncryptedRowsAtRiskMixedKeyPerField(t *testing.T) {
	now := int64(1700000000000)
	backupCrypto, err := security.NewAESCrypto(testSSHCredentialKey)
	if err != nil {
		t.Fatalf("test backup crypto: %v", err)
	}
	// “双钥都能解”只能发生在两把密钥相同时：备份密钥与现密钥
	// 是同一把时，每字段两边都能解，不计风险。
	sameKeyCrypto, err := security.NewAESCrypto(otherSSHCredentialKey)
	if err != nil {
		t.Fatalf("test same-key crypto: %v", err)
	}
	cur := otherSSHCredentialKey // 目标库现密钥
	bak := testSSHCredentialKey  // 备份密钥
	cases := []struct {
		name   string
		backup *security.AESCrypto
		seed   func(t *testing.T, r *Repository)
		want   int
	}{
		{
			name:   "ssh mixed: password current-only, private_key backup-only",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				createRow(t, r, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
					AuthType:    "password",
					Password:    sql.NullString{String: r3p21EncryptWithKey(t, cur, "ssh-pw"), Valid: true},
					PrivateKey:  sql.NullString{String: r3p21EncryptWithKey(t, bak, "ssh-private-key"), Valid: true},
					CreatedTime: now, UpdatedTime: now})
			},
			want: 1,
		},
		{
			name:   "ssh pure current key",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				createRow(t, r, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
					AuthType:    "password",
					Password:    sql.NullString{String: r3p21EncryptWithKey(t, cur, "ssh-pw"), Valid: true},
					PrivateKey:  sql.NullString{String: r3p21EncryptWithKey(t, cur, "ssh-private-key"), Valid: true},
					Passphrase:  sql.NullString{String: r3p21EncryptWithKey(t, cur, "ssh-phrase"), Valid: true},
					CreatedTime: now, UpdatedTime: now})
			},
			want: 1,
		},
		{
			name:   "ssh pure backup key",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				createRow(t, r, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
					AuthType:    "password",
					Password:    sql.NullString{String: r3p21EncryptWithKey(t, bak, "ssh-pw"), Valid: true},
					PrivateKey:  sql.NullString{String: r3p21EncryptWithKey(t, bak, "ssh-private-key"), Valid: true},
					CreatedTime: now, UpdatedTime: now})
			},
			want: 0,
		},
		{
			name:   "ssh same key decrypts both sides",
			backup: sameKeyCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				createRow(t, r, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
					AuthType:    "password",
					Password:    sql.NullString{String: r3p21EncryptWithKey(t, cur, "ssh-pw"), Valid: true},
					PrivateKey:  sql.NullString{String: r3p21EncryptWithKey(t, cur, "ssh-private-key"), Valid: true},
					CreatedTime: now, UpdatedTime: now})
			},
			want: 0,
		},
		{
			name:   "ssh plaintext row",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				createRow(t, r, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
					AuthType:    "password",
					Password:    sql.NullString{String: "legacy-pw", Valid: true},
					PrivateKey:  sql.NullString{String: "legacy-key", Valid: true},
					CreatedTime: now, UpdatedTime: now})
			},
			want: 0,
		},
		{
			name:   "inbound mixed: encryptionSecret current-only, realityPrivateKey backup-only",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				settings, security := r3p21InboundJSONs(t,
					map[string]string{"encryptionSecret": r3p21EncryptWithKey(t, cur, testENCKey)},
					map[string]string{"realityPrivateKey": r3p21EncryptWithKey(t, bak, testRealityPriv)})
				createRow(t, r, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-mixed", Protocol: "vless",
					Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
					Enabled: 1, CreatedTime: now, UpdatedTime: now})
			},
			want: 1,
		},
		{
			name:   "inbound pure current key",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				settings, security := r3p21InboundJSONs(t,
					map[string]string{"encryptionSecret": r3p21EncryptWithKey(t, cur, testENCKey)},
					map[string]string{
						"realityPrivateKey": r3p21EncryptWithKey(t, cur, testRealityPriv),
						"acmeDnsKey":        r3p21EncryptWithKey(t, cur, testACMEDNSKey),
						"acmeDnsSecret":     r3p21EncryptWithKey(t, cur, testACMEDNSSecret),
						"keyPem":            r3p21EncryptWithKey(t, cur, testKeyPEM),
					})
				createRow(t, r, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-cur", Protocol: "vless",
					Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
					Enabled: 1, CreatedTime: now, UpdatedTime: now})
			},
			want: 1,
		},
		{
			name:   "inbound pure backup key",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				settings, security := r3p21InboundJSONs(t,
					map[string]string{"encryptionSecret": r3p21EncryptWithKey(t, bak, testENCKey)},
					map[string]string{"realityPrivateKey": r3p21EncryptWithKey(t, bak, testRealityPriv)})
				createRow(t, r, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-bak", Protocol: "vless",
					Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
					Enabled: 1, CreatedTime: now, UpdatedTime: now})
			},
			want: 0,
		},
		{
			name:   "inbound same key decrypts both sides",
			backup: sameKeyCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				settings, security := r3p21InboundJSONs(t,
					map[string]string{"encryptionSecret": r3p21EncryptWithKey(t, cur, testENCKey)},
					map[string]string{"realityPrivateKey": r3p21EncryptWithKey(t, cur, testRealityPriv)})
				createRow(t, r, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-same", Protocol: "vless",
					Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
					Enabled: 1, CreatedTime: now, UpdatedTime: now})
			},
			want: 0,
		},
		{
			name:   "inbound plaintext row",
			backup: backupCrypto,
			seed: func(t *testing.T, r *Repository) {
				t.Helper()
				settings, security := r3p21InboundJSONs(t,
					map[string]string{"encryptionSecret": testENCKey},
					map[string]string{"realityPrivateKey": testRealityPriv})
				createRow(t, r, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-plain", Protocol: "vless",
					Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
					Enabled: 1, CreatedTime: now, UpdatedTime: now})
			},
			want: 0,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dst := openR2P21TargetRepo(t, t.TempDir(), "dst.db", otherSSHCredentialKey)
			tc.seed(t, dst)
			got, err := dst.existingEncryptedRowsAtRiskByBackupKey(tc.backup)
			if err != nil {
				t.Fatalf("existingEncryptedRowsAtRiskByBackupKey: %v", err)
			}
			if got != tc.want {
				t.Fatalf("at-risk rows = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestExistingEncryptedRowsAtRiskInboundFallsBackToSSHCrypto(t *testing.T) {
	// P3-2：只注了 SSH 加密器（未注 inboundCrypto）的仓储，入站
	// 现密钥行仍须计入风险——风险扫描须像采纳判定一样回退到 SSH
	// 加密器，否则单注场景会漏数入站行、误放行采纳。
	now := int64(1700000000000)
	r := openSSHEncryptedRepo(t, "r3p21-fallback.db", otherSSHCredentialKey)
	settingsJSON, securityJSON := r3p21InboundJSONs(t,
		map[string]string{"encryptionSecret": r3p21EncryptWithKey(t, otherSSHCredentialKey, testENCKey)},
		map[string]string{"realityPrivateKey": r3p21EncryptWithKey(t, otherSSHCredentialKey, testRealityPriv)})
	createRow(t, r, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-fb", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settingsJSON, Security: securityJSON, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: now, UpdatedTime: now})
	backupCrypto, err := security.NewAESCrypto(testSSHCredentialKey)
	if err != nil {
		t.Fatalf("test backup crypto: %v", err)
	}
	got, err := r.existingEncryptedRowsAtRiskByBackupKey(backupCrypto)
	if err != nil {
		t.Fatalf("existingEncryptedRowsAtRiskByBackupKey: %v", err)
	}
	if got != 1 {
		t.Fatalf("at-risk rows = %d, want 1 (inbound row must count via sshCrypto fallback)", got)
	}
}

func TestMergeImportRefusesBackupKeyWhenTargetSSHRowIsMixedKey(t *testing.T) {
	// 混钥 SSH 行：密码只认现密钥、私钥只认备份密钥。旧判定按行
	// 取“或”会放行采纳，采纳后密码永久解不开；现必须拒绝采纳。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	createRow(t, dst, &model.NodeSSHConfig{NodeID: 9, Host: "10.0.0.9", Port: 2222, Username: "root",
		AuthType:    "password",
		Password:    sql.NullString{String: r3p21EncryptWithKey(t, otherSSHCredentialKey, "ssh-pw"), Valid: true},
		PrivateKey:  sql.NullString{String: r3p21EncryptWithKey(t, testSSHCredentialKey, "ssh-private-key"), Valid: true},
		CreatedTime: now, UpdatedTime: now})
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("merge import must not adopt the backup key while a target SSH row mixes both keys")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsContain(t, result.ImportWarnings, "1 行加密数据")
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must refuse while a target SSH row mixes both keys")
	}
}

func TestMergeImportRefusesBackupKeyWhenTargetInboundRowIsMixedKey(t *testing.T) {
	// 混钥入站行：encryptionSecret 只认现密钥、realityPrivateKey
	// 只认备份密钥。旧判定按行取“或”会放行采纳，采纳后
	// encryptionSecret 永久解不开；现必须拒绝采纳。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	seedInboundSecretNode(t, dst, now)
	settingsJSON, securityJSON := r3p21InboundJSONs(t,
		map[string]string{"encryptionSecret": r3p21EncryptWithKey(t, otherSSHCredentialKey, testENCKey)},
		map[string]string{"realityPrivateKey": r3p21EncryptWithKey(t, testSSHCredentialKey, testRealityPriv)})
	createRow(t, dst, &model.NodeInbound{ID: 20, KernelID: 1, NodeID: 1, Name: "inb-mixed", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settingsJSON, Security: securityJSON, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: now, UpdatedTime: now})
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes", "inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("merge import must not adopt the backup key while a target inbound row mixes both keys")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	r2p21WarningsContain(t, result.ImportWarnings, "1 行加密数据")
	if dst.AdoptSSHCredentialKey(backup) {
		t.Fatal("AdoptSSHCredentialKey must refuse while a target inbound row mixes both keys")
	}
}

// ─── R3-P2-2：拒绝换密钥后，撞号的 SSH 行仍会被备份密文覆盖 ────────
// 上一轮测试刻意用了不撞号的 ID（目标节点 9、备份节点 3），所以没
// 测出这个口：B 节点 3 本来 SSH 正常，导入 A 备份后被 A 的解不开密
// 文覆盖，SSH 采集从此失败。本组测试一律用撞号 ID（节点 3 对节点 3）。

func TestR3P22CollidingSSHRowKeepsExistingDecryptableValue(t *testing.T) {
	// 正面：目标库节点 3 已有 B 密钥可解的 SSH 行（密码与 A 不同，
	// 以便分清保留的是谁的值），导入 A 备份（节点 3、A 密钥密文）
	// 必须整行跳过、保留原值并点名，不得覆盖。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	if err := dst.UpsertNodeSSHConfig(3, NftSSHConfigInput{
		Host: "10.0.0.3", Port: 2222, Username: "root", AuthType: "password",
		Password: "b-node3-pw", PrivateKey: "b-node3-key", Passphrase: "b-node3-phrase",
		SudoMode: "sudo",
	}, now); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
	rawBefore := readRawSSHConfig(t, dst, 3)
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("merge import must not adopt the backup key while target rows use the current key")
	}
	r2p21WarningsContain(t, result.ImportWarnings, "未采纳备份携带的 SSH 凭据密钥")
	if result.NodeSSHConfigsImported != 0 || result.SkippedRows["nodeSSHConfigs"] != 1 {
		t.Fatalf("colliding undecryptable SSH row must be skipped, imported=%d skipped=%v", result.NodeSSHConfigsImported, result.SkippedRows)
	}
	r2p21WarningsContain(t, result.ImportWarnings, "节点 #3")
	r2p21WarningsContain(t, result.ImportWarnings, "保留原值")
	rawAfter := readRawSSHConfig(t, dst, 3)
	if rawAfter.Password != rawBefore.Password || rawAfter.PrivateKey != rawBefore.PrivateKey || rawAfter.Passphrase != rawBefore.Passphrase {
		t.Fatalf("target SSH ciphertext must be unchanged, before=%+v after=%+v", rawBefore, rawAfter)
	}
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig(3) after import: %v", err)
	}
	if cfg.Password.String != "b-node3-pw" || cfg.PrivateKey.String != "b-node3-key" || cfg.Passphrase.String != "b-node3-phrase" {
		t.Fatalf("target ssh credentials = %+v, want B's original values", cfg)
	}
}

func TestR3P22MissingSSHRowStillImportsOldWay(t *testing.T) {
	// 反面：目标库有节点 3 但无 SSH 行（采纳仍因节点 9 的现存行被
	// 拒），备份的节点 3 SSH 行须按旧口径落库（密文存下、警告点
	// 名），不得因撞号保护被跳过——无原值可保。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", otherSSHCredentialKey)
	seedSSHConfigEncrypted(t, dst, 9)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatal("merge import must not adopt the backup key while target rows use the current key")
	}
	if result.NodeSSHConfigsImported != 1 || result.SkippedRows["nodeSSHConfigs"] != 0 {
		t.Fatalf("SSH row with no existing target row must still land, imported=%d skipped=%v", result.NodeSSHConfigsImported, result.SkippedRows)
	}
	r2p21WarningsContain(t, result.ImportWarnings, "无法用当前密钥解密")
	raw := readRawSSHConfig(t, dst, 3)
	if !strings.HasPrefix(raw.Password.String, "enc:v1:") {
		t.Fatalf("imported password must be stored ciphertext, got %q", raw.Password.String)
	}
	if _, err := dst.GetNodeSSHConfig(3); err == nil {
		t.Fatal("GetNodeSSHConfig(3) must fail on ciphertext encrypted under a different key")
	}
}

func TestR3P22SameKeyCollidingImportUnchanged(t *testing.T) {
	// 同钥：目标库节点 3 已有同钥 SSH 行（密码与备份不同），导入
	// 同钥备份必须照旧覆盖整行、不跳过——采纳判定与撞号保护都不
	// 该挡同钥导入。
	now := int64(1700000000000)
	_, backup := buildR2P21SourceBackup(t, now)
	dstDir := t.TempDir()
	dst := openR2P21TargetRepo(t, dstDir, "dst.db", testSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 3, Name: "n3", Secret: "s", ServerIP: "10.0.0.3", Port: "1000-2000",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	if err := dst.UpsertNodeSSHConfig(3, NftSSHConfigInput{
		Host: "10.0.0.3", Port: 2222, Username: "root", AuthType: "password",
		Password: "b-node3-pw", PrivateKey: "b-node3-key", Passphrase: "b-node3-phrase",
		SudoMode: "sudo",
	}, now); err != nil {
		t.Fatalf("UpsertNodeSSHConfig: %v", err)
	}
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.NodeSSHConfigsImported != 1 || result.SkippedRows["nodeSSHConfigs"] != 0 {
		t.Fatalf("same-key colliding import must overwrite, imported=%d skipped=%v", result.NodeSSHConfigsImported, result.SkippedRows)
	}
	r2p21WarningsNotContain(t, result.ImportWarnings, "保留原值")
	cfg, err := dst.GetNodeSSHConfig(3)
	if err != nil {
		t.Fatalf("GetNodeSSHConfig(3) after import: %v", err)
	}
	if cfg.Password.String != "ssh-pw" || cfg.PrivateKey.String != "ssh-private-key" || cfg.Passphrase.String != "ssh-phrase" {
		t.Fatalf("same-key import must restore backup values, got %+v", cfg)
	}
}
