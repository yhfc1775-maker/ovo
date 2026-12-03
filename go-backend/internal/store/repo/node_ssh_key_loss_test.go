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
	// 源面板（密钥 A）：导出必须把密钥原文带进备份，备份自洽可恢复。
	srcDir := t.TempDir()
	src := openSSHRepoWithKey(t, filepath.Join(srcDir, "src.db"), testSSHCredentialKey)
	src.SetSSHCredentialKeySecret(testSSHCredentialKey)
	seedSSHConfigEncrypted(t, src, 3)
	backup, err := src.ExportAll()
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
	backup, err := src.ExportAll()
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
	backup, err := src.ExportAll()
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
