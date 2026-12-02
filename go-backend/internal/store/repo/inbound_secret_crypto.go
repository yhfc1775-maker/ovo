package repo

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go-backend/internal/security"
	"go-backend/internal/store/model"
)

// P2-3：入站 Settings/Security JSON 列里的服务端密钥此前明文存库，
// 备份导出与导入前自动快照均原样外泄（B1-2026-F2 只修了节点 SSH
// 三字段）。本文件与 node_ssh_crypto.go 同口径：复用同一把静态加
// 密密钥（ssh_credential_key）与 security.AESCrypto，入站写面加密、
// 读面解密、备份导出只出密文，存量明文行启动时一次性迁移。
//
// 加密的字段（只扫 settings/security JSON 里的服务端密钥型字段）：
//   - settings.encryptionSecret：VLESS 加密服务端认证秘密（客户端串
//     由它单向派生，见 kernel.EncryptionString）
//   - security.acmeDnsKey / security.acmeDnsSecret：ACME DNS-01 服务商
//     密钥（Cloudflare API Token / 阿里云 AccessKey）
//   - security.realityPrivateKey：Reality 服务端私钥
//   - security.keyPem：TLS 自签证书私钥（同族扫出：服务端私钥，只在
//     服务端用、从不发给用户；证书本体 certPem 是公开的，不加密）
//
// 不加密的同名字段（按设计就是要发给用户的客户端凭据，与订阅 token
// 同理，不属本修复范围）：settings.uuid / password、
// security.shadowTlsPassword、security.realityPublicKey、
// Extra 里的导入型节点凭据（用户导入的远端节点拨号凭据）。
//
// 前缀碰撞：五字段的合法值都出不了 "enc:v1:" 前缀（ENC/Reality 密钥
// 是 base64url、ACME 密钥是 token 字符集、PEM 以 "-----BEGIN" 开头，
// 均不含 ":"），故见此前缀即密文的判定无 P3-4（SSH 明文撞前缀）
// 那类误判。

// inboundSecretCipherPrefix 标记已加密的入站服务端密钥值，与 SSH 凭
// 据同一前缀、同一把密钥、同一格式（enc:v1:<base64(nonce||
// AES-GCM 密文)>，见 node_ssh_crypto.go）。无此前缀的非空值是加密前
// 的存量明文行（读出时原样返回、迁移时加密）；空值恒留空。
const inboundSecretCipherPrefix = sshCredentialCipherPrefix

// inboundSettingsSecretKeys 是 settings JSON 里的服务端密钥字段。
var inboundSettingsSecretKeys = []string{"encryptionSecret"}

// inboundSecuritySecretKeys 是 security JSON 里的服务端密钥字段。
var inboundSecuritySecretKeys = []string{"acmeDnsKey", "acmeDnsSecret", "realityPrivateKey", "keyPem"}

// SetInboundSecretCrypto 注入站服务端密钥的静态加密器（P2-3）。
// 仅 app.New 在生产路径调用，传入与 SetSSHCredentialCrypto 同一
// 把密钥派生的 AESCrypto；未注入时仓储保持明文兼容（直接构造的
// 测试仓储与密钥缺失的降级模式），但备份导出仍脱敏、绝不出明文。
func (r *Repository) SetInboundSecretCrypto(c *security.AESCrypto) {
	if r == nil {
		return
	}
	r.inboundCrypto = c
}

// encryptInboundSecretValue 加密单个服务端密钥值：空值原样（不过加
// 密器，AESCrypto 拒空明文）；已加密值原样返回（幂等，避免重加密）；
// 未注入加密器时原样返回明文（明文兼容口径，见 SetInboundSecretCrypto）。
func (r *Repository) encryptInboundSecretValue(plain string) (string, error) {
	if strings.TrimSpace(plain) == "" {
		return plain, nil
	}
	if strings.HasPrefix(plain, inboundSecretCipherPrefix) {
		return plain, nil
	}
	if r.inboundCrypto == nil {
		return plain, nil
	}
	ct, err := r.inboundCrypto.Encrypt([]byte(plain))
	if err != nil {
		return "", err
	}
	return inboundSecretCipherPrefix + ct, nil
}

// decryptInboundSecretValue 解密单个落库值：空原样；无前缀的存量明
// 文原样返回（迁移前兼容）；有前缀时解密，失败即报错——无密钥或
// 密钥不对导致的坏密文绝不静默当成密钥去渲染/下发。
func (r *Repository) decryptInboundSecretValue(stored string) (string, error) {
	if stored == "" {
		return stored, nil
	}
	if !strings.HasPrefix(stored, inboundSecretCipherPrefix) {
		return stored, nil
	}
	if r.inboundCrypto == nil {
		return "", errors.New("inbound server secret is encrypted but no decryption key is configured")
	}
	plain, err := r.inboundCrypto.Decrypt(strings.TrimPrefix(stored, inboundSecretCipherPrefix))
	if err != nil {
		return "", fmt.Errorf("decrypt inbound server secret: %w", err)
	}
	return string(plain), nil
}

// exportInboundSecretValue 导出单个服务端密钥值：绝不出明文——已加
// 密值原样出密文；存量明文行当场加密后出密文；无密钥时脱敏为空
// （备份里该字段缺失，导入侧不恢复该字段）。
func (r *Repository) exportInboundSecretValue(stored string) (string, error) {
	if strings.TrimSpace(stored) == "" {
		return "", nil
	}
	if strings.HasPrefix(stored, inboundSecretCipherPrefix) {
		return stored, nil
	}
	if r.inboundCrypto == nil {
		return "", nil
	}
	return r.encryptInboundSecretValue(stored)
}

// transformInboundSecretJSON 对一个入站 JSON 对象串里的密钥字段逐个
// 应用 fn；无密钥字段时返回原串不动（不改写键序与空白）。非字符串
// 值不是密钥形态，原样保留、留给 Normalize 校验。malformedPassthrough
// 为真时 JSON 损坏返回原串不动（读面解密用：损坏行已有 handler 侧
// 既定的闭合口径，如 R-068 的 inboundConflictBlockedError——解密层
// 不得抢先换掉错误类型；损坏 JSON 本就解析不出字段值，任何下游也
// 拿它当不了密钥，故直通不泄密）；为假时 JSON 损坏返回错误
// （fail-closed：写面与导出面不得静默落库/外泄损坏行）。
func transformInboundSecretJSON(raw string, keys []string, fn func(string) (string, error), malformedPassthrough bool) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" || trimmed == "{}" {
		return raw, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		if malformedPassthrough {
			return raw, nil
		}
		return "", err
	}
	changed := false
	for _, key := range keys {
		rawVal, ok := obj[key]
		if !ok {
			continue
		}
		var s string
		if err := json.Unmarshal(rawVal, &s); err != nil {
			continue
		}
		out, err := fn(s)
		if err != nil {
			return "", err
		}
		if out != s {
			nv, err := json.Marshal(out)
			if err != nil {
				return "", err
			}
			obj[key] = nv
			changed = true
		}
	}
	if !changed {
		return raw, nil
	}
	data, err := json.Marshal(obj)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// encryptInboundSecretJSONs 加密 settings/security 两串里的服务端密
// 钥字段（写面漏斗：CreateNodeInbound / SaveNodeInbound / 备份导入
// 落库前）。无密钥字段的行返回原串不动；加密失败返回错误不落库。
func (r *Repository) encryptInboundSecretJSONs(settingsJSON, securityJSON string) (string, string, error) {
	settings, err := transformInboundSecretJSON(settingsJSON, inboundSettingsSecretKeys, r.encryptInboundSecretValue, false)
	if err != nil {
		return "", "", fmt.Errorf("encrypt inbound settings secret: %w", err)
	}
	security, err := transformInboundSecretJSON(securityJSON, inboundSecuritySecretKeys, r.encryptInboundSecretValue, false)
	if err != nil {
		return "", "", fmt.Errorf("encrypt inbound security secret: %w", err)
	}
	return settings, security, nil
}

// decryptInboundSecretJSONs 解密 settings/security 两串里的服务端密
// 钥字段（读面漏斗：仓储读方法 / 备份导入校验前）。无密文的行返回
// 原串不动；无密钥 + 有密文、或密文损坏时返回错误。
func (r *Repository) decryptInboundSecretJSONs(settingsJSON, securityJSON string) (string, string, error) {
	settings, err := transformInboundSecretJSON(settingsJSON, inboundSettingsSecretKeys, r.decryptInboundSecretValue, true)
	if err != nil {
		return "", "", fmt.Errorf("decrypt inbound settings secret: %w", err)
	}
	security, err := transformInboundSecretJSON(securityJSON, inboundSecuritySecretKeys, r.decryptInboundSecretValue, true)
	if err != nil {
		return "", "", fmt.Errorf("decrypt inbound security secret: %w", err)
	}
	return settings, security, nil
}

// exportInboundSecretJSONs 把 settings/security 两串里的服务端密钥
// 字段换成导出形态（备份导出漏斗）：密文原样出、明文当场加密出、
// 无密钥时脱敏为空。绝不出明文。
func (r *Repository) exportInboundSecretJSONs(settingsJSON, securityJSON string) (string, string, error) {
	settings, err := transformInboundSecretJSON(settingsJSON, inboundSettingsSecretKeys, r.exportInboundSecretValue, false)
	if err != nil {
		return "", "", fmt.Errorf("export inbound settings secret: %w", err)
	}
	security, err := transformInboundSecretJSON(securityJSON, inboundSecuritySecretKeys, r.exportInboundSecretValue, false)
	if err != nil {
		return "", "", fmt.Errorf("export inbound security secret: %w", err)
	}
	return settings, security, nil
}

// encryptInboundRow 加密一行入站的服务端密钥字段（写面漏斗，
// CreateNodeInbound / SaveNodeInbound 共用）。调用方行内字符串原
// 样改写；加密失败返回错误、不落库。
func (r *Repository) encryptInboundRow(in *model.NodeInbound) error {
	if in == nil {
		return nil
	}
	settings, security, err := r.encryptInboundSecretJSONs(in.Settings, in.Security)
	if err != nil {
		return err
	}
	in.Settings, in.Security = settings, security
	return nil
}

// decryptInboundRow 解密一行入站的服务端密钥字段（读面漏斗，仓储
// 读方法共用）。解密失败返回点名该行的错误，不拿密文当密钥用。
func (r *Repository) decryptInboundRow(row *model.NodeInbound) error {
	if row == nil {
		return nil
	}
	settings, security, err := r.decryptInboundSecretJSONs(row.Settings, row.Security)
	if err != nil {
		return fmt.Errorf("入站 #%d 服务端密钥解密失败: %w", row.ID, err)
	}
	row.Settings, row.Security = settings, security
	return nil
}

// decryptInboundRows 解密一批入站行的服务端密钥字段（读面漏斗）。
func (r *Repository) decryptInboundRows(rows []model.NodeInbound) error {
	for i := range rows {
		if err := r.decryptInboundRow(&rows[i]); err != nil {
			return err
		}
	}
	return nil
}

// decryptInboundRowMap 解密按 ID 索引的入站行（读面漏斗）。
func (r *Repository) decryptInboundRowMap(rows map[int64]*model.NodeInbound) error {
	for _, row := range rows {
		if err := r.decryptInboundRow(row); err != nil {
			return err
		}
	}
	return nil
}

// MigrateInboundSecrets 把存量明文服务端密钥行一次性加密（P2-3）。
// 无密钥时不做任何事（返回 0, nil）；只改 settings/security 两列，
// 不碰流量计数与时间戳。幂等：已加密行跳过，可重复执行。
func (r *Repository) MigrateInboundSecrets() (int, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("repository not initialized")
	}
	if r.inboundCrypto == nil {
		return 0, nil
	}
	var rows []model.NodeInbound
	if err := r.db.Find(&rows).Error; err != nil {
		return 0, err
	}
	migrated := 0
	for _, row := range rows {
		settings, security, err := r.encryptInboundSecretJSONs(row.Settings, row.Security)
		if err != nil {
			return migrated, err
		}
		if settings == row.Settings && security == row.Security {
			continue
		}
		if err := r.db.Model(&model.NodeInbound{}).Where("id = ?", row.ID).Updates(map[string]interface{}{
			"settings": settings,
			"security": security,
		}).Error; err != nil {
			return migrated, err
		}
		migrated++
	}
	return migrated, nil
}
