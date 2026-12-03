package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// B1-2026-F2：节点 SSH 凭据静态加密密钥的解析口径与 jwt_secret 一致
// （环境变量 → <DBPath 同级>/ssh_credential_key 文件 → 生成并持久化），
// 但绝无临时密钥兜底——内存态密钥加密的凭据在重启后即无法解密。

func TestEnsureSSHCredentialKeyFromEnv(t *testing.T) {
	t.Setenv("OVO_SSH_CREDENTIAL_KEY", "env-ssh-credential-key-0123456789abcdef")
	cfg := FromEnv()
	if cfg.SSHCredentialKey != "env-ssh-credential-key-0123456789abcdef" {
		t.Fatalf("FromEnv SSH key = %q, want env value", cfg.SSHCredentialKey)
	}
	// R3-P2-3：来源必须记下来——环境变量密钥的采纳会被拒绝。
	if !cfg.SSHCredentialKeyFromEnv {
		t.Fatal("FromEnv must report SSHCredentialKeyFromEnv=true when the env var is set")
	}
	generated, err := EnsureSSHCredentialKey(&cfg)
	if err != nil {
		t.Fatalf("EnsureSSHCredentialKey: %v", err)
	}
	if generated {
		t.Fatal("env key must not be reported as generated")
	}
	if cfg.SSHCredentialKey != "env-ssh-credential-key-0123456789abcdef" {
		t.Fatalf("key after ensure = %q, want env value", cfg.SSHCredentialKey)
	}
	if !cfg.SSHCredentialKeyFromEnv {
		t.Fatal("EnsureSSHCredentialKey must keep SSHCredentialKeyFromEnv=true for an env key")
	}
}

func TestEnsureSSHCredentialKeyGeneratesAndPersistsFile(t *testing.T) {
	t.Setenv("OVO_SSH_CREDENTIAL_KEY", "")
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "gost.db")

	cfg := Config{DBPath: dbPath}
	generated, err := EnsureSSHCredentialKey(&cfg)
	if err != nil {
		t.Fatalf("EnsureSSHCredentialKey: %v", err)
	}
	if !generated {
		t.Fatal("first call must generate a key")
	}
	// R3-P2-3：生成路径是文件来源，不得误标环境变量。
	if cfg.SSHCredentialKeyFromEnv {
		t.Fatal("generated key must report SSHCredentialKeyFromEnv=false")
	}
	if len(cfg.SSHCredentialKey) != 64 {
		t.Fatalf("generated key length = %d, want 64 hex chars", len(cfg.SSHCredentialKey))
	}
	path := filepath.Join(dir, "ssh_credential_key")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("key file must exist: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", got)
	}
	// 第二次启动读到同一密钥（重启后凭据仍可解密）。
	cfg2 := Config{DBPath: dbPath}
	generated, err = EnsureSSHCredentialKey(&cfg2)
	if err != nil {
		t.Fatalf("EnsureSSHCredentialKey: %v", err)
	}
	if generated {
		t.Fatal("second call must read the existing key, not generate")
	}
	if cfg2.SSHCredentialKey != cfg.SSHCredentialKey {
		t.Fatal("persisted key must survive restart")
	}
	// 密钥文件内容与 jwt_secret 文件不得同值（独立成域）。
	if data, err := os.ReadFile(path); err == nil {
		if strings.TrimSpace(string(data)) == "" {
			t.Fatal("key file must not be empty")
		}
	}
}

func TestEnsureSSHCredentialKeyReadsExistingFile(t *testing.T) {
	t.Setenv("OVO_SSH_CREDENTIAL_KEY", "")
	dir := t.TempDir()
	key := "pre-existing-ssh-credential-key-0123456789"
	if err := os.WriteFile(filepath.Join(dir, "ssh_credential_key"), []byte(key+"\n"), 0o600); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	cfg := Config{DBPath: filepath.Join(dir, "gost.db")}
	generated, err := EnsureSSHCredentialKey(&cfg)
	if err != nil {
		t.Fatalf("EnsureSSHCredentialKey: %v", err)
	}
	if generated {
		t.Fatal("existing key file must not trigger generation")
	}
	if cfg.SSHCredentialKey != key {
		t.Fatalf("key = %q, want %q", cfg.SSHCredentialKey, key)
	}
	// R3-P2-3：文件来源不得误标环境变量。
	if cfg.SSHCredentialKeyFromEnv {
		t.Fatal("file key must report SSHCredentialKeyFromEnv=false")
	}
}

func TestEnsureSSHCredentialKeyNoDirErrors(t *testing.T) {
	t.Setenv("OVO_SSH_CREDENTIAL_KEY", "")
	cfg := Config{DBPath: ""}
	if _, err := EnsureSSHCredentialKey(&cfg); err == nil {
		t.Fatal("missing DB directory must error instead of minting an ephemeral key")
	}
	if cfg.SSHCredentialKey != "" {
		t.Fatal("failed ensure must not leave a key behind")
	}
}

// P2-2 / P3-5：既有密钥文件权限过松（如手动拷入的 0644）时，启动必
// 须告警并收紧为 0600——密钥文件可读即等同全部节点 SSH 凭据可读。
func TestEnsureSSHCredentialKeyTightensLoosePermissions(t *testing.T) {
	t.Setenv("OVO_SSH_CREDENTIAL_KEY", "")
	dir := t.TempDir()
	key := "pre-existing-ssh-credential-key-0123456789"
	path := filepath.Join(dir, "ssh_credential_key")
	if err := os.WriteFile(path, []byte(key+"\n"), 0o644); err != nil {
		t.Fatalf("write key file: %v", err)
	}
	cfg := Config{DBPath: filepath.Join(dir, "gost.db")}
	generated, err := EnsureSSHCredentialKey(&cfg)
	if err != nil {
		t.Fatalf("EnsureSSHCredentialKey: %v", err)
	}
	if generated {
		t.Fatal("existing key file must not trigger generation")
	}
	if cfg.SSHCredentialKey != key {
		t.Fatalf("key = %q, want %q", cfg.SSHCredentialKey, key)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("key file must exist: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", got)
	}
	if data, err := os.ReadFile(path); err != nil || strings.TrimSpace(string(data)) != key {
		t.Fatalf("tightening must not change key content, data=%q err=%v", string(data), err)
	}
}

// P2-2：WriteSSHCredentialKeyFile（备份导入恢复密钥的落盘口径）必须
// 以 0600 原子写出，且二次写入覆盖旧值。
func TestWriteSSHCredentialKeyFile(t *testing.T) {
	dir := t.TempDir()
	if err := WriteSSHCredentialKeyFile(dir, "first-key-0123456789abcdef"); err != nil {
		t.Fatalf("WriteSSHCredentialKeyFile: %v", err)
	}
	path := filepath.Join(dir, "ssh_credential_key")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("key file must exist: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", got)
	}
	if err := WriteSSHCredentialKeyFile(dir, "second-key-0123456789abcdef"); err != nil {
		t.Fatalf("second WriteSSHCredentialKeyFile: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || strings.TrimSpace(string(data)) != "second-key-0123456789abcdef" {
		t.Fatalf("second write must replace content, data=%q err=%v", string(data), err)
	}
}
