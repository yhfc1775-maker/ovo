package config

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
)

// sshCredentialKeyFileName 是节点 SSH 凭据静态加密密钥的文件名
// （B1-2026-F2，与 jwt_secret 同级、同放置惯例）。
const sshCredentialKeyFileName = "ssh_credential_key"

// sshCredentialKeyEnvKey 是节点 SSH 凭据静态加密密钥的环境变量名。
const sshCredentialKeyEnvKey = "OVO_SSH_CREDENTIAL_KEY"

// EnsureSSHCredentialKey 解析节点 SSH 凭据的静态加密密钥
// （B1-2026-F2：节点 SSH 密码/私钥/口令短语落库前 AES-GCM 加密，
// 此前明文存库、备份导出与导入前快照均原样外泄）。
// 口径与 jwt_secret 完全一致（见 EnsureJWTSecret）：环境变量
// OVO_SSH_CREDENTIAL_KEY → 读 <DBPath 同级>/ssh_credential_key
// 文件 → 都没有则生成 32 字节随机值并以 0600 权限原子写入文件。
// 密钥与 JWT 密钥独立成域，绝不复用（域分隔，见 node_secret.go）。
//
// 与 JWT 不同：此处没有临时密钥兜底——内存态密钥加密的凭据在重
// 启后即无法解密，等于静默销毁全部节点 SSH 凭据；密钥不可用时
// 返回 error，由调用方以明文降级模式启动并明确告警（凭据明文落
// 库、备份导出脱敏），绝不静默造一把用完即丢的密钥。
func EnsureSSHCredentialKey(cfg *Config) (generated bool, err error) {
	if strings.TrimSpace(cfg.SSHCredentialKey) != "" {
		warnOnWeakSSHCredentialKey("环境变量 "+sshCredentialKeyEnvKey, cfg.SSHCredentialKey)
		return false, nil
	}
	dir := filepath.Dir(cfg.DBPath)
	if dir == "" || dir == "." {
		return false, fmt.Errorf("无数据库目录可存放 SSH 凭据加密密钥（DB_PATH %q），请设置 %s", cfg.DBPath, sshCredentialKeyEnvKey)
	}
	path := filepath.Join(dir, sshCredentialKeyFileName)
	data, err := os.ReadFile(path)
	if err == nil {
		if secret := strings.TrimSpace(string(data)); secret != "" {
			cfg.SSHCredentialKey = secret
			log.Printf("ssh_credential_key 来源: 读到既有密钥（文件 %s）", path)
			warnOnWeakSSHCredentialKey("密钥文件 "+path, secret)
			return false, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("读取 %s: %w", path, err)
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return false, fmt.Errorf("生成 SSH 凭据加密密钥: %w", err)
	}
	secret := hex.EncodeToString(buf)

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, fmt.Errorf("创建目录 %s: %w", dir, err)
	}
	// 原子写（与 jwt_secret 同范式）：先以 0600 写同目录临时文件，
	// 再 rename 发布；崩溃至多遗留 .tmp，本体恒为完整旧值或完整新值。
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(secret+"\n"), 0o600); err != nil {
		return false, fmt.Errorf("写入 %s: %w", tmp, err)
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("设置 %s 权限: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return false, fmt.Errorf("发布 %s: %w", path, err)
	}
	log.Printf("ssh_credential_key 来源: 新生成密钥（文件 %s）", path)
	cfg.SSHCredentialKey = secret
	return true, nil
}

// warnOnWeakSSHCredentialKey 在 SSH 凭据加密密钥过弱时打具名 WARN
// （与 B1-04 的 JWT 弱密钥告警同判据、不同文案）：只告警、不拒启——
// 存量部署可能正以弱密钥运行，硬拒会把可修复的配置问题升级为停机。
// 日志绝不包含密钥本体或片段。
func warnOnWeakSSHCredentialKey(source, secret string) {
	if reason := jwtSecretWeakness(secret); reason != "" {
		log.Printf("WARN SSH_CREDENTIAL_KEY_WEAK: %s 的 SSH 凭据加密密钥过弱（%s）。弱密钥可被离线猜解，猜中即可解密全部节点 SSH 凭据。请改用至少 32 字符的随机密钥（如 openssl rand -hex 32）后重启服务；注意更换密钥后旧密钥加密的凭据将无法解密，需重新录入。", source, reason)
	}
}
