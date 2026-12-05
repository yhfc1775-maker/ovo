package repo

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"strings"

	"go-backend/internal/config"
	"go-backend/internal/security"
	"go-backend/internal/store/model"

	"gorm.io/gorm"
)

// sshCredentialCipherPrefix 标记已加密的节点 SSH 凭据值（B1-2026-F2）：
// 落库值形如 enc:v1:<base64(nonce||AES-GCM 密文)>（security.AESCrypto）。
// 无此前缀的非空值是加密前的存量明文行（读出时原样返回、迁移时加
// 密）；空值恒为 NULL。版本段 v1 为将来换算法留的余地。
const sshCredentialCipherPrefix = "enc:v1:"

// ErrSSHCredentialUndecryptable 是节点 SSH 凭据解密失败的定型错误
// （P2-2）：落库的 enc:v1: 密文无法用当前密钥解开——密钥已更换或丢
// 失。调用方以 errors.Is 分流：回执必须点名是密钥问题（“凭据无法用
// 当前密钥解密（密钥可能已更换/丢失），请重新录入”），不得再泛化
// 成通用“系统错误”；节点更新时凭此错误放行重录新凭据，而非整单拒绝。
var ErrSSHCredentialUndecryptable = errors.New("node SSH credential cannot be decrypted with the current key")

// SetSSHCredentialCrypto 注入节点 SSH 凭据的静态加密器（B1-2026-F2）。
// 仅 app.New 在生产路径调用；未注入时仓储保持明文兼容（直接构造
// 的测试仓储与密钥缺失的降级模式），但备份导出仍脱敏、绝不出明文。
func (r *Repository) SetSSHCredentialCrypto(c *security.AESCrypto) {
	if r == nil {
		return
	}
	r.sshCrypto = c
}

// SetSSHCredentialKeySecret 注入节点 SSH 凭据静态加密密钥的原文
// （P2-2），仅 app.New 在生产路径调用。备份导出含 enc:v1: 凭据时，
// 原文只在管理员显式 opt-in（includeKey）时才随备份写出
// （BackupData.SSHCredentialKey），备份才是自洽可恢复的；默认导
// 出只出密文，并在备份内警告不可独立恢复（B1-NEW-01）。
func (r *Repository) SetSSHCredentialKeySecret(secret string) {
	if r == nil {
		return
	}
	r.sshCredentialKeySecret = secret
}

// SetSSHCredentialKeyDir 注入 ssh_credential_key 文件所在目录
// （P2-2），仅 app.New 在生产路径调用（<DBPath 同级>）。备份导入
// 采纳备份密钥时落盘到此目录；未注入时回退 dbPath 同级目录。
func (r *Repository) SetSSHCredentialKeyDir(dir string) {
	if r == nil {
		return
	}
	r.sshKeyDir = dir
}

// SetSSHCredentialKeyFromEnv 注入当前密钥是否来自环境变量
// OVO_SSH_CREDENTIAL_KEY（R3-P2-3），仅 app.New 在生产路径调用。
// 未注入时默认 false（文件来源），采纳行为不变。
func (r *Repository) SetSSHCredentialKeyFromEnv(fromEnv bool) {
	if r == nil {
		return
	}
	r.sshCredentialKeyFromEnv = fromEnv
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
// 明文原样返回（迁移前兼容）；有前缀时解密，失败即以
// ErrSSHCredentialUndecryptable 定型报错——密钥轮换/丢失导致的坏密
// 文绝不静默当成错误密码去拨号，也不得再泛化成通用系统错误。
func (r *Repository) decryptSSHSecretValue(stored sql.NullString) (sql.NullString, error) {
	if !stored.Valid || stored.String == "" {
		return stored, nil
	}
	if !strings.HasPrefix(stored.String, sshCredentialCipherPrefix) {
		return stored, nil
	}
	if r.sshCrypto == nil {
		return sql.NullString{}, fmt.Errorf("decrypt node SSH credential: %w", ErrSSHCredentialUndecryptable)
	}
	plain, err := r.sshCrypto.Decrypt(strings.TrimPrefix(stored.String, sshCredentialCipherPrefix))
	if err != nil {
		return sql.NullString{}, fmt.Errorf("decrypt node SSH credential: %w", ErrSSHCredentialUndecryptable)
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
// R3-P2-2：本函数只做单值规范化，不挡撞号覆盖——目标库同节点已
// 有可解值时整行跳过由 importNodeSSHConfigs 经
// collidingSSHSecretFields 在调用前裁定（照抄入站侧口径）。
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

// collidingSSHSecretFields 返回备份 SSH 行里“现密钥解不开、且目标库
// 同节点同字段已有现密钥可解值”的凭据字段中文名（R3-P2-2 撞号保
// 护）：A、B 两面板节点号都从 1 自增，撞号时备份的解不开密文经
// upsert 会覆盖目标库原本好好的凭据。任一字段命中，调用方须整行
// 跳过、保留原值并点名（照抄入站侧 decryptInboundSecretJSONs 解不
// 开即跳行的口径）。目标库无此行、或同字段无可解值（空/已坏）时返
// 回空，调用方仍按旧口径落库。采纳成功（同钥/空库）时备份密文现
// 密钥本就能解开，命中为空，路径不变。纯读，只读目标库一行。
func (r *Repository) collidingSSHSecretFields(tx *gorm.DB, c model.NodeSSHConfigBackup) ([]string, error) {
	type sshField struct {
		label  string
		backup string
		get    func(*model.NodeSSHConfig) sql.NullString
	}
	fields := []sshField{
		{"密码", c.Password, func(cfg *model.NodeSSHConfig) sql.NullString { return cfg.Password }},
		{"私钥", c.PrivateKey, func(cfg *model.NodeSSHConfig) sql.NullString { return cfg.PrivateKey }},
		{"口令短语", c.Passphrase, func(cfg *model.NodeSSHConfig) sql.NullString { return cfg.Passphrase }},
	}
	var undecryptable []sshField
	for _, f := range fields {
		if !strings.HasPrefix(f.backup, sshCredentialCipherPrefix) {
			continue
		}
		if _, err := r.decryptSSHSecretValue(sql.NullString{String: f.backup, Valid: true}); err != nil {
			undecryptable = append(undecryptable, f)
		}
	}
	if len(undecryptable) == 0 {
		return nil, nil
	}
	var existing model.NodeSSHConfig
	res := tx.Where("node_id = ?", c.NodeID).Limit(1).Find(&existing)
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		return nil, nil
	}
	var protected []string
	for _, f := range undecryptable {
		cur := f.get(&existing)
		if !cur.Valid || cur.String == "" {
			continue
		}
		if _, err := r.decryptSSHSecretValue(cur); err == nil {
			protected = append(protected, f.label)
		}
	}
	return protected, nil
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

// ─── P2-2：密钥丢失兜底 ──────────────────────────────────────────────

// GetNodeSSHConfigRaw 读出节点的 SSH 配置行但不解密三凭据字段
// （P2-2）：密钥丢失导致 GetNodeSSHConfig 解密失败时，节点更新仍须
// 从该行取回 host/port/username 等明文字段，让管理员只重录凭据即
// 可自救——整行读不到会把“重录凭据”也堵死。调用方绝不得把返回的密
// 文值当成明文使用（拨号、回显、再落库原文均禁止；Upsert 面见
// encryptSSHSecretValue 的 enc:v1: 原样口径，只用于“未改动的密文
// 原样保留”，且重录路径须跳过此保留）。
func (r *Repository) GetNodeSSHConfigRaw(nodeID int64) (*model.NodeSSHConfig, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var cfg model.NodeSSHConfig
	if err := r.db.Where("node_id = ?", nodeID).First(&cfg).Error; err != nil {
		return nil, normalizeNotFoundErr(err)
	}
	return &cfg, nil
}

// DeleteNodeSSHConfig 清空本节点的 SSH 凭据配置行（P2-2：此前全仓
// 无删除入口，密钥丢失后唯一出路是删节点重建或直接动数据库）。行不
// 存在时返回 sql.ErrNoRows。删除后该节点脱离 SSH 采集集，须在节点
// 设置中重新录入凭据才能恢复采集。
func (r *Repository) DeleteNodeSSHConfig(nodeID int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if nodeID <= 0 {
		return errors.New("node id is required")
	}
	res := r.db.Where("node_id = ?", nodeID).Delete(&model.NodeSSHConfig{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

// HasEncryptedNodeSSHCredentials 报告库里是否存在 enc:v1: 加密凭据行
// （P2-2 启动告警的输入）：密钥刚生成、但库里已有加密行，即密钥文
// 件丢失/未随库文件迁移的铁证。LIKE 在 SQLite 与 PG 下均可用。
func (r *Repository) HasEncryptedNodeSSHCredentials() (bool, error) {
	if r == nil || r.db == nil {
		return false, errors.New("repository not initialized")
	}
	var count int64
	pattern := sshCredentialCipherPrefix + "%"
	if err := r.db.Model(&model.NodeSSHConfig{}).
		Where("password LIKE ? OR private_key LIKE ? OR passphrase LIKE ?", pattern, pattern, pattern).
		Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

// SSHCredentialKeyStatus 是节点 SSH 凭据密钥的健康状态（P2-2）：
// EncryptedRows 为库里含 enc:v1: 凭据的行数，UndecryptableRows 为
// 其中至少一个凭据值无法用当前密钥解开的行数，KeyConfigured 为当
// 前是否注入了加密器。UndecryptableRows > 0 即密钥已更换/丢失，须
// 在启动日志大声告警并经 /api/v1/system/version 向管理员披露。
// R2-P2-2：同一把密钥也加密入站服务端密钥，SSH 只在 nftables 节
// 点上才有、没有 SSH 行的面板此前是盲区——Inbound* 两项是入站
// 行的等价计数（settings/security 五字段），告警与披露与 SSH 行
// 同口径、合并计数。
type SSHCredentialKeyStatus struct {
	EncryptedRows            int  `json:"encryptedRows"`
	UndecryptableRows        int  `json:"undecryptableRows"`
	InboundEncryptedRows     int  `json:"inboundEncryptedRows"`
	InboundUndecryptableRows int  `json:"inboundUndecryptableRows"`
	KeyConfigured            bool `json:"keyConfigured"`
}

// SSHCredentialKeyStatus 逐行试解密库里的加密凭据，统计健康状态
// （P2-2）。无密钥时全部加密行都算不可解密；存量明文行不计入。
// R2-P2-2：入站行一并统计——只有入站密文、无 SSH 行的面板丢了
// 密钥时同样要告警。
func (r *Repository) SSHCredentialKeyStatus() (SSHCredentialKeyStatus, error) {
	st := SSHCredentialKeyStatus{KeyConfigured: r != nil && r.sshCrypto != nil}
	if r == nil || r.db == nil {
		return st, errors.New("repository not initialized")
	}
	var rows []model.NodeSSHConfig
	if err := r.db.Find(&rows).Error; err != nil {
		return st, err
	}
	for _, c := range rows {
		encrypted := false
		undecryptable := false
		for _, v := range []sql.NullString{c.Password, c.PrivateKey, c.Passphrase} {
			if !v.Valid || !strings.HasPrefix(v.String, sshCredentialCipherPrefix) {
				continue
			}
			encrypted = true
			if _, err := r.decryptSSHSecretValue(v); err != nil {
				undecryptable = true
			}
		}
		if encrypted {
			st.EncryptedRows++
		}
		if undecryptable {
			st.UndecryptableRows++
		}
	}
	var inbounds []model.NodeInbound
	if err := r.db.Find(&inbounds).Error; err != nil {
		return st, err
	}
	for _, row := range inbounds {
		encrypted, undecryptable := r.inboundSecretRowStatus(row.Settings, row.Security)
		if encrypted {
			st.InboundEncryptedRows++
		}
		if undecryptable {
			st.InboundUndecryptableRows++
		}
	}
	return st, nil
}

// attachSSHCredentialBackupMeta 给备份打上节点 SSH 凭据的密钥元数据
// （P2-2 修复②，B1-NEW-01 收紧）：备份含 enc:v1: 凭据时，密钥原
// 文只在 includeKey 显式 opt-in 时才写进备份
// （BackupData.SSHCredentialKey）；默认导出（includeKey=false）只
// 出密文，并在备份内留警告（须随附 ssh_credential_key 文件或逐节
// 点重新录入），备份文件不再默认与密钥文件同敏感级。含加密凭据
// 但无原文时、在降级模式下丢了凭据时，同样在备份内留警告（备份
// 导出是文件下载、无 JSON 回执信封可挂警告，此字段即导出回执），
// 并在服务端日志点名。警告与日志只含计数与处置，绝不含密钥本体。
// R2-P2-2：触发条件是“备份含任一 enc:v1: 密文”，SSH 行与入站行
// 任一有密文即附带密钥——SSH 只在 nftables 节点上才有，只有入
// 站的面板此前导出的备份带密文却不带密钥，恢复时入站行整批被跳过。
func (r *Repository) attachSSHCredentialBackupMeta(backup *model.BackupData, rows []model.NodeSSHConfigBackup, inboundRows []model.InboundBackup, dropped int, includeKey bool) {
	if backup == nil {
		return
	}
	hasEncrypted := false
	for _, c := range rows {
		for _, v := range []string{c.Password, c.PrivateKey, c.Passphrase} {
			if strings.HasPrefix(v, sshCredentialCipherPrefix) {
				hasEncrypted = true
				break
			}
		}
		if hasEncrypted {
			break
		}
	}
	if !hasEncrypted {
		for _, in := range inboundRows {
			if hasEncryptedInboundSecret(in.Settings, in.Security) {
				hasEncrypted = true
				break
			}
		}
	}
	if dropped > 0 {
		msg := fmt.Sprintf("备份导出：节点 SSH 凭据因当前面板未配置加密密钥，已有 %d 个凭据值被脱敏丢弃（备份中无此凭据），恢复后须在节点设置中重新录入", dropped)
		log.Printf("WARN SSH_CREDENTIAL_EXPORT_DEGRADED: %s", msg)
		backup.SSHCredentialWarnings = append(backup.SSHCredentialWarnings, msg)
	}
	if hasEncrypted {
		if includeKey {
			if strings.TrimSpace(r.sshCredentialKeySecret) != "" {
				backup.SSHCredentialKey = r.sshCredentialKeySecret
			} else {
				msg := "备份导出：备份含已加密的节点 SSH 凭据或入站服务端密钥，但当前面板未持有密钥原文，备份无法独立恢复——恢复时须随附 ssh_credential_key 文件，或逐节点重新录入凭据"
				log.Printf("WARN SSH_CREDENTIAL_EXPORT_NO_KEY: %s", msg)
				backup.SSHCredentialWarnings = append(backup.SSHCredentialWarnings, msg)
			}
		} else {
			// B1-NEW-01：默认导出不带密钥原文。密文照常随备份走，
			// 恢复时须随附密钥文件或重录——警告即导出回执，绝不
			// 静默丢凭据。
			msg := "备份导出：备份含已加密的节点 SSH 凭据或入站服务端密钥，但本次导出未附带解密密钥原文，备份无法独立恢复——恢复时须随附 ssh_credential_key 文件，或逐节点重新录入凭据"
			log.Printf("WARN SSH_CREDENTIAL_EXPORT_KEY_OMITTED: %s", msg)
			backup.SSHCredentialWarnings = append(backup.SSHCredentialWarnings, msg)
		}
	}
}

// inboundSecretCiphertexts 取出入站 settings/security 两串里的服务端
// 密钥密文值（R2-P2-1 扫描用）：只取带 enc:v1: 前缀的字符串字段；
// JSON 损坏的行取不出字段值，按无密文计（读面本就直通损坏行，见
// transformInboundSecretJSON 的 malformedPassthrough 口径）。
func inboundSecretCiphertexts(settingsJSON, securityJSON string) []string {
	var out []string
	for _, item := range []struct {
		raw  string
		keys []string
	}{
		{settingsJSON, inboundSettingsSecretKeys},
		{securityJSON, inboundSecuritySecretKeys},
	} {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(item.raw), &obj); err != nil {
			continue
		}
		for _, k := range item.keys {
			rawVal, ok := obj[k]
			if !ok {
				continue
			}
			var s string
			if err := json.Unmarshal(rawVal, &s); err != nil {
				continue
			}
			if strings.HasPrefix(s, sshCredentialCipherPrefix) {
				out = append(out, s)
			}
		}
	}
	return out
}

// existingEncryptedRowsAtRiskByBackupKey 统计目标库里“当前密钥能解、
// 备份密钥解不开”的加密行数（R2-P2-1）：节点 SSH 三字段与入站五字
// 段两族都要扫——只扫 SSH 会漏掉只有入站的面板，采纳后入站行一样
// 被废。按字段判定（R3-P2-1）：一行里只要有任一密文值当前可解、
// 备份解不开，该行即计 1 行——换密钥后只改过一个字段的行会混用
// 两把密钥，按行取“或”会把这种行漏掉，采纳后其中一半字段永久解
// 不开。当前本就解不开的密文值（已坏）采纳与否不改变其命运，不
// 计入；明文值不计入。入站侧当前加密器未注入时回退到 SSH 加密器
// （P3-2，与采纳判定同口径）。纯读，不改任何状态；查库失败返回
// 错误，调用方须 fail-closed（不采纳）。
func (r *Repository) existingEncryptedRowsAtRiskByBackupKey(backupCrypto *security.AESCrypto) (int, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("repository not initialized")
	}
	if backupCrypto == nil {
		return 0, errors.New("backup crypto is required")
	}
	atRisk := 0
	var sshRows []model.NodeSSHConfig
	if err := r.db.Find(&sshRows).Error; err != nil {
		return 0, err
	}
	for _, c := range sshRows {
		if rowHasCurrentOnlyCiphertext(r.sshCrypto, backupCrypto, []sql.NullString{c.Password, c.PrivateKey, c.Passphrase}) {
			atRisk++
		}
	}
	var inbounds []model.NodeInbound
	if err := r.db.Find(&inbounds).Error; err != nil {
		return 0, err
	}
	// 入站行当下由 inboundCrypto 解密；未注入时回退到 sshCrypto
	//（生产路径两把加密器同钥，任一均可判定；与采纳判定同口径）。
	inboundCurrent := r.inboundCrypto
	if inboundCurrent == nil {
		inboundCurrent = r.sshCrypto
	}
	for _, row := range inbounds {
		if rowHasCurrentOnlyCiphertext(inboundCurrent, backupCrypto, inboundSecretNullStrings(row.Settings, row.Security)) {
			atRisk++
		}
	}
	return atRisk, nil
}

// rowHasCurrentOnlyCiphertext 按字段判定一行是否含“当前密钥能解、
// 备份密钥解不开”的密文值：任一字段满足即为真。current 为空时无
// 字段能证明当前可解，返回假。values 里非密文值（明文/空）跳过。
func rowHasCurrentOnlyCiphertext(current, backup *security.AESCrypto, values []sql.NullString) bool {
	if current == nil || backup == nil {
		return false
	}
	for _, v := range values {
		if !v.Valid || !strings.HasPrefix(v.String, sshCredentialCipherPrefix) {
			continue
		}
		ct := strings.TrimPrefix(v.String, sshCredentialCipherPrefix)
		if _, err := current.Decrypt(ct); err != nil {
			continue
		}
		if _, err := backup.Decrypt(ct); err == nil {
			continue
		}
		return true
	}
	return false
}

// inboundSecretNullStrings 把入站行 settings/security JSON 里的五
// 个密钥密文值抽成 NullString 列表，供按字段的风险判定复用。
func inboundSecretNullStrings(settingsJSON, securityJSON string) []sql.NullString {
	out := make([]sql.NullString, 0, len(inboundSecretCiphertexts(settingsJSON, securityJSON)))
	for _, ct := range inboundSecretCiphertexts(settingsJSON, securityJSON) {
		out = append(out, sql.NullString{String: ct, Valid: true})
	}
	return out
}

// backupSSHCredentialKeyAdoptable 判断备份携带的 SSH 凭据密钥是否应
// 被采纳（P2-2 修复②导入侧）：备份含密钥原文、且 nodes 段里至少一
// 个 enc:v1: 值能被备份密钥解开、而当前密钥解不开（或当前无密钥），
// 才采纳。当前密钥已能解开全部备份密文时不采纳（不碰现行密钥）；备
// 份密钥本身也解不开时不采纳（导入侧按行警告、须重录）。纯计算，
// 不改任何状态。
// R2-P2-1：采纳前先扫目标库现存加密行——只要有一行是当前密钥能解、
// 备份密钥解不开，就拒绝采纳并返回点名原因（调用方须进回执）：否
// 则 B 面板原有的节点/入站行会被换掉密钥后永久解不开。只在目标库
// 无现存加密行、或现存可解行也能被备份密钥解开时才采纳。返回的第
// 三个值为拒绝原因，空串表示未拒绝（采纳与否见第二个返回值）。
// R2-P2-2：入站行与 SSH 行共用同一把密钥，触发条件是“备份含任一
// enc:v1: 密文”——只有入站密文、无 SSH 行的备份同样可采纳；判定本
// 身（备份密钥能解、当前密钥不能解）不变。
// R3-P2-3：当前密钥来自环境变量 OVO_SSH_CREDENTIAL_KEY 时拒绝采
// 纳——环境变量优先于密钥文件，采纳只写文件、重启后环境变量旧密
// 钥又占上风，刚恢复的行全解不开；“采纳成功、重启即坏”的静默陷
// 阱比一次明确拒绝更伤人。拒绝理由进回执，正确流程是先改环境变
// 量后重启再导入。AdoptSSHCredentialKey 与 Import 共用本判定，两
// 入口同拒。
func (r *Repository) backupSSHCredentialKeyAdoptable(backup *model.BackupData) (*security.AESCrypto, bool, string) {
	return r.backupSSHCredentialKeyAdoptableFor(backup, true, true)
}

// backupSSHCredentialKeyAdoptableFor 是 adoptable 的分段感知版：只
// 扫描本次导入勾选的段里的密文——只导 inbounds 时 SSH 行的密文不
// 触发采纳，只导 nodes 时入站行的密文不触发采纳；全量导入时两段
// 都扫。判定口径与 adoptable 完全一致，只改触发范围。
func (r *Repository) backupSSHCredentialKeyAdoptableFor(backup *model.BackupData, includeSSH, includeInbound bool) (*security.AESCrypto, bool, string) {
	if backup == nil || strings.TrimSpace(backup.SSHCredentialKey) == "" || (!includeSSH && !includeInbound) {
		return nil, false, ""
	}
	backupCrypto, err := security.NewAESCrypto(strings.TrimSpace(backup.SSHCredentialKey))
	if err != nil {
		return nil, false, ""
	}
	adopt := false
	if includeSSH {
		for _, c := range backup.NodeSSHConfigs {
			for _, v := range []string{c.Password, c.PrivateKey, c.Passphrase} {
				if !strings.HasPrefix(v, sshCredentialCipherPrefix) {
					continue
				}
				ct := strings.TrimPrefix(v, sshCredentialCipherPrefix)
				if _, err := backupCrypto.Decrypt(ct); err != nil {
					continue
				}
				if r.sshCrypto == nil {
					adopt = true
				} else if _, err := r.sshCrypto.Decrypt(ct); err != nil {
					adopt = true
				}
			}
		}
	}
	if includeInbound && backup.Inbounds != nil {
		// 入站行当下由 inboundCrypto 解密；未注入时回退到 sshCrypto
		//（生产路径两把加密器同钥，任一均可判定）。
		current := r.inboundCrypto
		if current == nil {
			current = r.sshCrypto
		}
		for _, in := range backup.Inbounds.Inbounds {
			for _, v := range inboundSecretValues(in.Settings, in.Security) {
				if !strings.HasPrefix(v, inboundSecretCipherPrefix) {
					continue
				}
				ct := strings.TrimPrefix(v, inboundSecretCipherPrefix)
				if _, err := backupCrypto.Decrypt(ct); err != nil {
					continue
				}
				if current == nil {
					adopt = true
				} else if _, err := current.Decrypt(ct); err != nil {
					adopt = true
				}
			}
		}
	}
	if !adopt {
		return nil, false, ""
	}
	// R3-P2-3：环境变量来源的密钥拒绝采纳（见上）。判在现存行扫
	// 描之前：环境变量拒绝与“现存行风险”无关，且其理由更具体、
	// 可直接指导管理员改环境变量后重启再导。
	if r.sshCredentialKeyFromEnv {
		return nil, false, "当前面板的 SSH 凭据密钥来自环境变量 OVO_SSH_CREDENTIAL_KEY，重启后仍以环境变量为准，写入密钥文件无法持久生效；请先将环境变量改为备份中的密钥后重启面板，再重新导入"
	}
	atRisk, err := r.existingEncryptedRowsAtRiskByBackupKey(backupCrypto)
	if err != nil {
		return nil, false, "目标库现存加密行扫描失败，为保护原有数据未采纳备份密钥"
	}
	if atRisk > 0 {
		return nil, false, fmt.Sprintf("目标库已有 %d 行加密数据可用当前密钥解密、但无法用备份密钥解密，采纳会使原有节点 SSH 凭据与入站密钥失效", atRisk)
	}
	return backupCrypto, true, ""
}

// sshCredentialKeyFileDir 返回 ssh_credential_key 文件的落盘目录
// （P2-2）：优先 app.New 注入的目录，其次 dbPath 同级目录（SQLite）；
// 两者皆无时返回 ""，调用方只换内存加密器、不落盘，并在回执点名。
func (r *Repository) sshCredentialKeyFileDir() string {
	if r == nil {
		return ""
	}
	if strings.TrimSpace(r.sshKeyDir) != "" {
		return r.sshKeyDir
	}
	if strings.TrimSpace(r.dbPath) != "" && r.dbPath != ":memory:" {
		return filepath.Dir(r.dbPath)
	}
	return ""
}

// persistAdoptedSSHCredentialKey 把采纳的备份密钥原文落盘为
// ssh_credential_key 文件（0600 原子写，与生成路径同一口径），使下
// 次重启仍能解密本次恢复的凭据。失败时返回错误，调用方在回执中点
// 名——此时内存加密器已换，本次恢复的凭据当下可用，但重启后失效。
func (r *Repository) persistAdoptedSSHCredentialKey(secret string) error {
	dir := r.sshCredentialKeyFileDir()
	if dir == "" {
		return errors.New("密钥文件落盘位置未知（未配置数据目录）")
	}
	return config.WriteSSHCredentialKeyFile(dir, secret)
}

// AdoptSSHCredentialKey 把备份携带的 SSH 凭据密钥换到本仓储的内存加
// 密器上（P2-2）：供 handler.backupImport 在 ImportContext 成功后对
// live repo 补换——Import 在 withContext 克隆上执行，其换加密器落不
// 到 live repo。仅当备份密钥能解开备份密文、而当前密钥解不开时才换；
// 否则返回 false、不碰现行密钥。密钥文件落盘由 Import 内完成，此处
// 只换内存。P2-2×P2-3：inboundCrypto 与 sshCrypto 共用同一把密钥，
// 一并换，否则恢复的入站行在本进程内仍解不开（要等重启才恢复）。
// R2-P2-1：与 Import 同口径——目标库已有当前密钥可解、备份密钥解不
// 开的加密行时拒绝采纳，返回 false。
// R3-P2-3：与 Import 同口径——当前密钥来自环境变量时拒绝采纳，返
// 回 false（判定见 backupSSHCredentialKeyAdoptable，理由进 Import
// 回执；此处只换内存、无回执可挂，调用方 Import 已拒时本函数不
// 会被调到）。
func (r *Repository) AdoptSSHCredentialKey(backup *model.BackupData) bool {
	if r == nil {
		return false
	}
	crypto, adopt, _ := r.backupSSHCredentialKeyAdoptable(backup)
	if !adopt {
		return false
	}
	r.sshCrypto = crypto
	r.sshCredentialKeySecret = strings.TrimSpace(backup.SSHCredentialKey)
	r.inboundCrypto = crypto
	return true
}
