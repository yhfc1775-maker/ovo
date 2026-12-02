package repo

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

// sshCredentialCipherPrefix 标记已加密的节点 SSH 凭据值（B1-2026-F2）：
// 落库值形如 enc:v1:<base64(nonce||AES-GCM 密文)>（security.AESCrypto）。
// 无此前缀的非空值是加密前的存量明文行（读出时原样返回、迁移时加
// 密）；空值恒为 NULL。版本段 v1 为将来换算法留的余地。
const sshCredentialCipherPrefix = "enc:v1:"

// SetSSHCredentialCrypto 注入节点 SSH 凭据的静态加密器（B1-2026-F2）。
// 仅 app.New 在生产路径调用；未注入时仓储保持明文兼容（直接构造
// 的测试仓储与密钥缺失的降级模式），但备份导出仍脱敏、绝不出明文。
func (r *Repository) SetSSHCredentialCrypto(c *security.AESCrypto) {
	if r == nil {
		return
	}
	r.sshCrypto = c
}

// encryptSSHSecretValue 加密单个凭据值：空串落 NULL（不过加密器，
// AESCrypto 拒空明文）；已加密值原样返回（幂等，避免重加密）。
// 未注入加密器时原样返回明文（明文兼容口径，见 SetSSHCredentialCrypto）。
func (r *Repository) encryptSSHSecretValue(plain string) (sql.NullString, error) {
	if strings.TrimSpace(plain) == "" {
		return sql.NullString{}, nil
	}
	if strings.HasPrefix(plain, sshCredentialCipherPrefix) {
		return sql.NullString{String: plain, Valid: true}, nil
	}
	if r.sshCrypto == nil {
		return sql.NullString{String: plain, Valid: true}, nil
	}
	ct, err := r.sshCrypto.Encrypt([]byte(plain))
	if err != nil {
		return sql.NullString{}, err
	}
	return sql.NullString{String: sshCredentialCipherPrefix + ct, Valid: true}, nil
}

// decryptSSHSecretValue 解密单个落库值：空/NULL 原样；无前缀的存量
// 明文原样返回（迁移前兼容）；有前缀时解密，失败即报错——密钥轮换
// /丢失导致的坏密文绝不静默当成错误密码去拨号。
func (r *Repository) decryptSSHSecretValue(stored sql.NullString) (sql.NullString, error) {
	if !stored.Valid || stored.String == "" {
		return stored, nil
	}
	if !strings.HasPrefix(stored.String, sshCredentialCipherPrefix) {
		return stored, nil
	}
	if r.sshCrypto == nil {
		return sql.NullString{}, errors.New("node SSH credential is encrypted but no decryption key is configured")
	}
	plain, err := r.sshCrypto.Decrypt(strings.TrimPrefix(stored.String, sshCredentialCipherPrefix))
	if err != nil {
		return sql.NullString{}, fmt.Errorf("decrypt node SSH credential: %w", err)
	}
	return sql.NullString{String: string(plain), Valid: true}, nil
}

// decryptNodeSSHConfig 解密读出的三凭据字段（B1-2026-F2）。
func (r *Repository) decryptNodeSSHConfig(cfg *model.NodeSSHConfig) error {
	if cfg == nil {
		return nil
	}
	var err error
	if cfg.Password, err = r.decryptSSHSecretValue(cfg.Password); err != nil {
		return err
	}
	if cfg.PrivateKey, err = r.decryptSSHSecretValue(cfg.PrivateKey); err != nil {
		return err
	}
	if cfg.Passphrase, err = r.decryptSSHSecretValue(cfg.Passphrase); err != nil {
		return err
	}
	return nil
}

// exportSSHSecretValue 导出单个凭据值：绝不出明文——已加密值原样出
// 密文；存量明文行当场加密后出密文；无密钥时脱敏为空（备份里该字
// 段缺失，导入侧不恢复该字段）。
func (r *Repository) exportSSHSecretValue(stored sql.NullString) (string, error) {
	if !stored.Valid || stored.String == "" {
		return "", nil
	}
	if strings.HasPrefix(stored.String, sshCredentialCipherPrefix) {
		return stored.String, nil
	}
	if r.sshCrypto == nil {
		return "", nil
	}
	enc, err := r.encryptSSHSecretValue(stored.String)
	if err != nil {
		return "", err
	}
	return enc.String, nil
}

// importSSHSecretValue 规范化导入的凭据值（B1-2026-F2）：已加密值
// （enc:v1: 前缀）原样落库；试解密失败时回执点名警告（备份密钥与
// 当前密钥不一致，恢复后须重新录入）但仍落库密文；存量明文值有密
// 钥时当场加密、无密钥时原样落库（降级模式）；空值落 NULL。
func (r *Repository) importSSHSecretValue(value string, nodeID int64, rep *importReport) (sql.NullString, error) {
	if strings.TrimSpace(value) == "" {
		return sql.NullString{}, nil
	}
	if strings.HasPrefix(value, sshCredentialCipherPrefix) {
		if r.sshCrypto != nil {
			if _, err := r.sshCrypto.Decrypt(strings.TrimPrefix(value, sshCredentialCipherPrefix)); err != nil {
				rep.warnf("备份恢复：节点 #%d 的 SSH 凭据无法用当前密钥解密（备份密钥可能已更换），恢复后请在节点设置中重新录入凭据", nodeID)
			}
		}
		return sql.NullString{String: value, Valid: true}, nil
	}
	return r.encryptSSHSecretValue(value)
}

// MigrateNodeSSHCredentials 把存量明文凭据行一次性加密（B1-2026-F2）。
// 无密钥时不做任何事（返回 0, nil）；只改三凭据列，不碰指纹与时间戳。
// 幂等：已加密行跳过，可重复执行。
func (r *Repository) MigrateNodeSSHCredentials() (int, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("repository not initialized")
	}
	if r.sshCrypto == nil {
		return 0, nil
	}
	var rows []model.NodeSSHConfig
	if err := r.db.Find(&rows).Error; err != nil {
		return 0, err
	}
	migrated := 0
	for _, c := range rows {
		updates := map[string]interface{}{}
		for _, field := range []struct {
			column string
			value  sql.NullString
		}{
			{"password", c.Password},
			{"private_key", c.PrivateKey},
			{"passphrase", c.Passphrase},
		} {
			if !field.value.Valid || field.value.String == "" || strings.HasPrefix(field.value.String, sshCredentialCipherPrefix) {
				continue
			}
			enc, err := r.encryptSSHSecretValue(field.value.String)
			if err != nil {
				return migrated, err
			}
			updates[field.column] = enc
		}
		if len(updates) == 0 {
			continue
		}
		if err := r.db.Model(&model.NodeSSHConfig{}).Where("node_id = ?", c.NodeID).Updates(updates).Error; err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}
