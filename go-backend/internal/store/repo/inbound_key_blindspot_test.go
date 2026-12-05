package repo

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

// R2-P2-2：密钥的携带、采纳、告警此前全系在 SSH 段上——SSH 配置只
// 在 nftables 节点上才有，只有普通入站、没有 nft 节点的面板是盲
// 区。本文件钉住修复后的触发条件“备份/库里含任一 enc:v1: 密文
// （SSH 或入站）”：只有入站密文时导出同样附带密钥、分段导出
// inbounds 同样带密钥、分段导入 inbounds 同样采纳；状态统计与
// 启动告警（见 app 包）同样覆盖入站行。

func openBlindspotRepo(t *testing.T, name, key string) *Repository {
	t.Helper()
	r := openSSHEncryptedRepo(t, name, key)
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	r.SetInboundSecretCrypto(c)
	r.SetSSHCredentialKeySecret(key)
	return r
}

func openBlindspotRepoAtPath(t *testing.T, path, key string) *Repository {
	t.Helper()
	r, err := Open(path)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = r.Close() })
	c, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test ssh crypto: %v", err)
	}
	r.SetSSHCredentialCrypto(c)
	ci, err := security.NewAESCrypto(key)
	if err != nil {
		t.Fatalf("test inbound crypto: %v", err)
	}
	r.SetInboundSecretCrypto(ci)
	r.SetSSHCredentialKeySecret(key)
	return r
}

func seedBlindspotInboundPanel(t *testing.T, r *Repository, now int64) {
	t.Helper()
	seedInboundSecretNode(t, r, now)
	seedInboundSecretKernels(t, r, now)
	for _, row := range testInboundSecretBackupRows(t, now) {
		row := row
		if err := r.CreateNodeInbound(&row); err != nil {
			t.Fatalf("CreateNodeInbound: %v", err)
		}
	}
}

func TestInboundOnlyExportCarriesKey(t *testing.T) {
	// ① 只有入站密文、无 SSH 行：显式 opt-in 的全量导出必须附带密钥原文，否
	// 则新面板恢复时入站行整批被跳过（B1-NEW-01：默认导出不带密钥）。
	now := time.Now().UnixMilli()
	src := openBlindspotRepo(t, "bs-exp-src.db", testSSHCredentialKey)
	seedBlindspotInboundPanel(t, src, now)
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if len(backup.NodeSSHConfigs) != 0 {
		t.Fatalf("precondition: backup must carry no SSH rows, got %d", len(backup.NodeSSHConfigs))
	}
	if len(backup.Inbounds.Inbounds) != 4 {
		t.Fatalf("exported inbounds = %d, want 4", len(backup.Inbounds.Inbounds))
	}
	if !strings.HasPrefix(backup.Inbounds.Inbounds[0].Settings, "{") || !strings.Contains(backup.Inbounds.Inbounds[0].Settings, "enc:v1:") {
		t.Fatalf("exported inbound settings must carry ciphertext, got %q", backup.Inbounds.Inbounds[0].Settings)
	}
	if backup.SSHCredentialKey != testSSHCredentialKey {
		t.Fatal("inbound-only export must include the credential key")
	}
	if len(backup.SSHCredentialWarnings) != 0 {
		t.Fatalf("export with key must not warn, got %v", backup.SSHCredentialWarnings)
	}
}

func TestInboundOnlyPartialExportCarriesKey(t *testing.T) {
	// ② 只选 inbounds 段导出（显式 opt-in）：即使源面板有 SSH 行也不应漏带密钥；
	// 此处源面板连 SSH 行都没有，只导 inbounds 段仍须带密钥。
	now := time.Now().UnixMilli()
	src := openBlindspotRepo(t, "bs-part-src.db", testSSHCredentialKey)
	seedBlindspotInboundPanel(t, src, now)
	backup, err := src.ExportPartialIncludingKey([]string{"inbounds"})
	if err != nil {
		t.Fatalf("ExportPartial: %v", err)
	}
	if backup.SSHCredentialKey != testSSHCredentialKey {
		t.Fatal("inbounds-only partial export must include the credential key")
	}
	if len(backup.Inbounds.Inbounds) != 4 {
		t.Fatalf("exported inbounds = %d, want 4", len(backup.Inbounds.Inbounds))
	}
	// 对照：只导 users 段时不带密钥（无密文段在选）。
	usersOnly, err := src.ExportPartial([]string{"users"})
	if err != nil {
		t.Fatalf("ExportPartial users: %v", err)
	}
	if usersOnly.SSHCredentialKey != "" {
		t.Fatal("users-only partial export must not include the credential key")
	}
}

func TestInboundOnlyPartialImportAdoptsKey(t *testing.T) {
	// ③ 全量备份只选 inbounds 段导入：即使备份带密钥也须采纳，否
	// 则入站行试解密失败被整批跳过。
	now := time.Now().UnixMilli()
	src := openBlindspotRepo(t, "bs-imp-src.db", testSSHCredentialKey)
	seedBlindspotInboundPanel(t, src, now)
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	if backup.SSHCredentialKey != testSSHCredentialKey {
		t.Fatal("precondition: export must carry the key")
	}

	dst := openBlindspotRepo(t, "bs-imp-dst.db", otherSSHCredentialKey)
	createRow(t, dst, &model.Node{ID: 1, Name: "n1", Secret: "s", ServerIP: "10.0.0.1", Port: "10000-10100",
		CreatedTime: now, UpdatedTime: sql.NullInt64{Int64: now, Valid: true}})
	result, err := dst.Import(backup, []string{"inbounds"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !result.SSHCredentialKeyRestored {
		t.Fatalf("inbounds-only import must report SSHCredentialKeyRestored, result=%+v warnings=%v", result, result.ImportWarnings)
	}
	if result.InboundsImported != 4 {
		t.Fatalf("InboundsImported = %d, want 4 (warnings=%v skipped=%v)", result.InboundsImported, result.ImportWarnings, result.SkippedRows)
	}
	if result.SkippedRows["inbounds"] != 0 {
		t.Fatalf("SkippedRows[inbounds] = %d, want 0", result.SkippedRows["inbounds"])
	}
	// 恢复的入站行当下即可解密读出明文。
	got, err := dst.GetNodeInbound(10)
	if err != nil {
		t.Fatalf("GetNodeInbound after key-adopting import: %v", err)
	}
	if !strings.Contains(got.Settings, testENCKey) {
		t.Fatalf("imported settings must decrypt to the plaintext secret, got %q", got.Settings)
	}
	for _, w := range result.ImportWarnings {
		if strings.Contains(w, "无法用当前密钥解密") {
			t.Fatalf("key-adopting import must not warn about undecryptable secrets, warnings=%v", result.ImportWarnings)
		}
	}
}

func TestInboundOnlyImportNodesSegmentDoesNotAdoptKey(t *testing.T) {
	// 分段感知的反面：备份只有入站密文、只选 nodes 段导入时，不
	// 得因入站密文越界采纳备份密钥（采纳只看勾选段里的密文）。
	now := time.Now().UnixMilli()
	src := openBlindspotRepo(t, "bs-scope-src.db", testSSHCredentialKey)
	seedBlindspotInboundPanel(t, src, now)
	backup, err := src.ExportAllIncludingKey()
	if err != nil {
		t.Fatalf("ExportAll: %v", err)
	}
	dst := openBlindspotRepo(t, "bs-scope-dst.db", otherSSHCredentialKey)
	result, err := dst.Import(backup, []string{"nodes"})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if result.SSHCredentialKeyRestored {
		t.Fatalf("nodes-only import of an inbound-only backup must not adopt the key, result=%+v", result)
	}
	if result.InboundsImported != 0 {
		t.Fatalf("InboundsImported = %d, want 0 (inbounds segment not selected)", result.InboundsImported)
	}
}

func TestInboundOnlyKeyLossStatus(t *testing.T) {
	// ④/⑤ 状态统计：只有入站密文时，换钥重开须报
	// InboundUndecryptableRows=1、SSH 两项为 0；原密钥重开须全 0；
	// 只有明文入站行时两项均为 0、不误报。
	now := int64(1700000000000)
	path := filepath.Join(t.TempDir(), "bs-status.db")
	a := openBlindspotRepoAtPath(t, path, testSSHCredentialKey)
	seedInboundSecretRow(t, a, 10, now)
	if err := a.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}

	b := openBlindspotRepoAtPath(t, path, otherSSHCredentialKey)
	st, err := b.SSHCredentialKeyStatus()
	if err != nil {
		t.Fatalf("SSHCredentialKeyStatus: %v", err)
	}
	if st.EncryptedRows != 0 || st.UndecryptableRows != 0 {
		t.Fatalf("SSH counts with inbound-only ciphertext = %+v, want zeros", st)
	}
	if st.InboundEncryptedRows != 1 || st.InboundUndecryptableRows != 1 || !st.KeyConfigured {
		t.Fatalf("status with fresh key = %+v, want {InboundEncryptedRows:1 InboundUndecryptableRows:1 KeyConfigured:true}", st)
	}
	if err := b.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}

	c := openBlindspotRepoAtPath(t, path, testSSHCredentialKey)
	st, err = c.SSHCredentialKeyStatus()
	if err != nil {
		t.Fatalf("SSHCredentialKeyStatus: %v", err)
	}
	if st.InboundEncryptedRows != 1 || st.InboundUndecryptableRows != 0 {
		t.Fatalf("status with original key = %+v, want {InboundEncryptedRows:1 InboundUndecryptableRows:0}", st)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("close repo: %v", err)
	}

	// 对照：只有明文入站行（无加密器落库），状态全 0。
	plainPath := filepath.Join(t.TempDir(), "bs-status-plain.db")
	plain, err := Open(plainPath)
	if err != nil {
		t.Fatalf("open repo: %v", err)
	}
	t.Cleanup(func() { _ = plain.Close() })
	settings, security := testInboundSecretJSONs(t)
	createRow(t, plain, &model.NodeInbound{ID: 10, KernelID: 1, NodeID: 1, Name: "plain", Protocol: "vless",
		Listen: "::", Port: 443, Settings: settings, Security: security, Transport: `{"type":"tcp"}`,
		Enabled: 1, CreatedTime: now, UpdatedTime: now})
	st, err = plain.SSHCredentialKeyStatus()
	if err != nil {
		t.Fatalf("SSHCredentialKeyStatus: %v", err)
	}
	if st.EncryptedRows != 0 || st.UndecryptableRows != 0 || st.InboundEncryptedRows != 0 || st.InboundUndecryptableRows != 0 {
		t.Fatalf("status with plaintext-only inbounds = %+v, want zeros", st)
	}
}
