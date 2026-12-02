package repo

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"go-backend/internal/store/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type NftSSHConfigInput struct {
	Host       string
	Port       int
	Username   string
	AuthType   string
	Password   string
	PrivateKey string
	Passphrase string
	SudoMode   string
}

type NftRuleBindingInput struct {
	ForwardID  int64
	NodeID     int64
	InPort     int
	Protocols  string
	TargetAddr string
	BindIP     string
	RuleHash   string
	Status     string
	LastError  string
}

func (r *Repository) UpsertNodeSSHConfig(nodeID int64, cfg NftSSHConfigInput, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if nodeID <= 0 {
		return errors.New("node id is required")
	}
	port := cfg.Port
	if port <= 0 {
		port = 22
	}
	authType := strings.TrimSpace(strings.ToLower(cfg.AuthType))
	if authType == "" {
		authType = "private_key"
	}
	sudoMode := strings.TrimSpace(strings.ToLower(cfg.SudoMode))
	if sudoMode == "" {
		sudoMode = "none"
	}
	// B1-2026-F2：三凭据字段落库前静态加密（有密钥时）；空值落 NULL。
	password, err := r.encryptSSHSecretValue(cfg.Password)
	if err != nil {
		return fmt.Errorf("encrypt node SSH password: %w", err)
	}
	privateKey, err := r.encryptSSHSecretValue(cfg.PrivateKey)
	if err != nil {
		return fmt.Errorf("encrypt node SSH private key: %w", err)
	}
	passphrase, err := r.encryptSSHSecretValue(cfg.Passphrase)
	if err != nil {
		return fmt.Errorf("encrypt node SSH passphrase: %w", err)
	}
	row := model.NodeSSHConfig{
		NodeID:      nodeID,
		Host:        strings.TrimSpace(cfg.Host),
		Port:        port,
		Username:    strings.TrimSpace(cfg.Username),
		AuthType:    authType,
		Password:    password,
		PrivateKey:  privateKey,
		Passphrase:  passphrase,
		SudoMode:    sudoMode,
		CreatedTime: now,
		UpdatedTime: now,
	}
	assignments := map[string]interface{}{
		"host":         row.Host,
		"port":         row.Port,
		"username":     row.Username,
		"auth_type":    row.AuthType,
		"password":     row.Password,
		"private_key":  row.PrivateKey,
		"passphrase":   row.Passphrase,
		"sudo_mode":    row.SudoMode,
		"updated_time": row.UpdatedTime,
	}
	// C3-02：已钉入的主机密钥指纹不随配置保存被覆盖——端点身份
	// （host/port/username）不变时保留钉入值；端点变更时钉入失效，
	// 新端点必须重新走测连通 TOFU，绝不把旧端点的信任带过去。
	var existing model.NodeSSHConfig
	if err := r.db.Where("node_id = ?", nodeID).First(&existing).Error; err == nil {
		if existing.Host != row.Host || existing.Port != row.Port || existing.Username != row.Username {
			assignments["host_key_fingerprint"] = ""
		}
	}
	return r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "node_id"}},
		DoUpdates: clause.Assignments(assignments),
	}).Create(&row).Error
}

// UpdateNodeSSHHostKeyFingerprint 钉入（或以空串清除）节点 SSH 配置的
// 主机密钥指纹（C3-02）。配置行不存在时返回 sql.ErrNoRows，禁止对
// 不存在的配置「钉入成功」。
func (r *Repository) UpdateNodeSSHHostKeyFingerprint(nodeID int64, fingerprint string, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if nodeID <= 0 {
		return errors.New("node id is required")
	}
	res := r.db.Model(&model.NodeSSHConfig{}).
		Where("node_id = ?", nodeID).
		Updates(map[string]interface{}{
			"host_key_fingerprint": strings.TrimSpace(fingerprint),
			"updated_time":         now,
		})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return sql.ErrNoRows
	}
	return nil
}

func (r *Repository) GetNodeSSHConfig(nodeID int64) (*model.NodeSSHConfig, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	return r.GetNodeSSHConfigTx(r.db, nodeID)
}

func (r *Repository) GetNodeSSHConfigTx(tx *gorm.DB, nodeID int64) (*model.NodeSSHConfig, error) {
	if tx == nil {
		return nil, errors.New("database unavailable")
	}
	var cfg model.NodeSSHConfig
	if err := tx.Where("node_id = ?", nodeID).First(&cfg).Error; err != nil {
		return nil, normalizeNotFoundErr(err)
	}
	// B1-2026-F2：读出时解密三凭据字段；存量明文行原样返回，坏密文报错。
	if err := r.decryptNodeSSHConfig(&cfg); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (r *Repository) UpsertNftRuleBinding(input NftRuleBindingInput, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	row := model.NftRuleBinding{
		ForwardID:   input.ForwardID,
		NodeID:      input.NodeID,
		InPort:      input.InPort,
		Protocols:   defaultString(strings.TrimSpace(input.Protocols), "tcp,udp"),
		TargetAddr:  strings.TrimSpace(input.TargetAddr),
		BindIP:      strings.TrimSpace(input.BindIP),
		RuleHash:    strings.TrimSpace(input.RuleHash),
		Status:      defaultString(strings.TrimSpace(input.Status), "pending"),
		LastError:   strings.TrimSpace(input.LastError),
		AppliedTime: now,
		CreatedTime: now,
		UpdatedTime: now,
	}
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "forward_id"}, {Name: "node_id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{
			"in_port":      row.InPort,
			"protocols":    row.Protocols,
			"target_addr":  row.TargetAddr,
			"bind_ip":      row.BindIP,
			"rule_hash":    row.RuleHash,
			"status":       row.Status,
			"last_error":   row.LastError,
			"applied_time": row.AppliedTime,
			"updated_time": row.UpdatedTime,
		}),
	}).Create(&row).Error
}

func (r *Repository) MarkNftRuleBindingError(forwardID, nodeID int64, message string, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.NftRuleBinding{}).
		Where("forward_id = ? AND node_id = ?", forwardID, nodeID).
		Updates(map[string]interface{}{
			"status":       "error",
			"last_error":   strings.TrimSpace(message),
			"updated_time": now,
		}).Error
}

func (r *Repository) ListNftRuleBindingsByNode(nodeID int64) ([]model.NftRuleBinding, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NftRuleBinding
	err := r.db.Where("node_id = ?", nodeID).Order("forward_id ASC").Find(&rows).Error
	return rows, err
}

// HasNftRuleBindingsForNode reports whether this panel install has
// ever successfully applied nft rules to the node (B-01 ownership
// proof for the plain-table upgrade migration): binding rows are
// written only on the successful-Reconcile path, so any row proves
// a past successful apply by this install — the panel-side analogue
// of the agent's persisted signature. No new column is needed; the
// existing nft_rule_binding table is the proof. A row later marked
// "error" still proves a past success (error marking only updates
// a row a successful apply created). A read error returns false
// plus the error: callers log it by name and proceed without
// migration (agent parity: an unreadable state file also reads as
// no signature, never as a reason to fail the sync — R3B).
func (r *Repository) HasNftRuleBindingsForNode(nodeID int64) (bool, error) {
	if r == nil || r.db == nil {
		return false, errors.New("repository not initialized")
	}
	var count int64
	if err := r.db.Model(&model.NftRuleBinding{}).Where("node_id = ?", nodeID).Count(&count).Error; err != nil {
		return false, err
	}
	return count > 0, nil
}

func (r *Repository) DeleteNftRuleBindingsByForward(forwardID int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Where("forward_id = ?", forwardID).Delete(&model.NftRuleBinding{}).Error
}

func (r *Repository) GetNodeForwardMode(nodeID int64) (string, error) {
	if r == nil || r.db == nil {
		return "", errors.New("repository not initialized")
	}
	return r.GetNodeForwardModeTx(r.db, nodeID)
}

func (r *Repository) GetNodeForwardModeTx(tx *gorm.DB, nodeID int64) (string, error) {
	if tx == nil {
		return "", errors.New("database unavailable")
	}
	var row struct {
		ForwardMode sql.NullString `gorm:"column:forward_mode"`
	}
	err := tx.Model(&model.Node{}).Select("forward_mode").Where("id = ?", nodeID).First(&row).Error
	if err != nil {
		return "", normalizeNotFoundErr(err)
	}
	return defaultNodeForwardMode(row.ForwardMode.String), nil
}

func (r *Repository) ListActiveForwardsByNode(nodeID int64) ([]model.ForwardRecord, error) {
	return r.listForwardsByNodeStatus(nodeID, model.ForwardStatusActive)
}

// ListPausedForwardsByNode lists the forwards paused on the node. The
// nftables pause filter derives its blocked port set from this list on
// every sync, so a node reboot or a missed unblock converges on the
// next reconcile instead of leaving established flows running.
func (r *Repository) ListPausedForwardsByNode(nodeID int64) ([]model.ForwardRecord, error) {
	return r.listForwardsByNodeStatus(nodeID, model.ForwardStatusPaused)
}

func (r *Repository) listForwardsByNodeStatus(nodeID int64, status int) ([]model.ForwardRecord, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var forwards []model.Forward
	err := r.db.Model(&model.Forward{}).
		Joins("JOIN forward_port ON forward_port.forward_id = forward.id").
		Where("forward_port.node_id = ? AND forward.status = ?", nodeID, status).
		Order("forward.id ASC").
		Distinct("forward.*").
		Find(&forwards).Error
	if err != nil {
		return nil, err
	}
	rows := make([]model.ForwardRecord, 0, len(forwards))
	for _, f := range forwards {
		proxyProtocolReceive, proxyProtocolSend := normalizeForwardProxyProtocol(f.ProxyProtocol, f.ProxyProtocolReceive, f.ProxyProtocolSend)
		rows = append(rows, model.ForwardRecord{
			ID:         f.ID,
			UserID:     f.UserID,
			UserName:   f.UserName,
			Name:       f.Name,
			TunnelID:   f.TunnelID,
			RemoteAddr: f.RemoteAddr, TargetPolicy: f.TargetPolicy,
			Strategy:             f.Strategy,
			Status:               f.Status,
			SpeedID:              f.SpeedID,
			MaxConn:              f.MaxConn,
			IPMaxConn:            f.IPMaxConn,
			IPSpeedID:            f.IPSpeedID,
			ProxyProtocol:        f.ProxyProtocol,
			ProxyProtocolReceive: proxyProtocolReceive,
			ProxyProtocolSend:    proxyProtocolSend,
		})
	}
	for i := range rows {
		if strings.TrimSpace(rows[i].Strategy) == "" {
			rows[i].Strategy = "fifo"
		}
	}
	return rows, nil
}

// ListRealmForwardsByNode lists the forwards, paused ones included, with a
// port on the node in tunnels run by realm. Paused forwards stay in the list:
// the handler's run decision (status + override) filters them, so the SQL
// must not drop them.
func (r *Repository) ListRealmForwardsByNode(nodeID int64) ([]model.ForwardRecord, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var forwards []model.Forward
	err := r.db.Model(&model.Forward{}).
		Joins("JOIN forward_port ON forward_port.forward_id = forward.id").
		Joins("JOIN tunnel ON tunnel.id = forward.tunnel_id").
		Where("forward_port.node_id = ? AND tunnel.engine = ?", nodeID, "realm").
		Order("forward.id ASC").
		Distinct("forward.*").
		Find(&forwards).Error
	if err != nil {
		return nil, err
	}
	rows := make([]model.ForwardRecord, 0, len(forwards))
	for _, f := range forwards {
		proxyProtocolReceive, proxyProtocolSend := normalizeForwardProxyProtocol(f.ProxyProtocol, f.ProxyProtocolReceive, f.ProxyProtocolSend)
		rows = append(rows, model.ForwardRecord{
			ID:         f.ID,
			UserID:     f.UserID,
			UserName:   f.UserName,
			Name:       f.Name,
			TunnelID:   f.TunnelID,
			RemoteAddr: f.RemoteAddr, TargetPolicy: f.TargetPolicy,
			Strategy:             f.Strategy,
			Status:               f.Status,
			SpeedID:              f.SpeedID,
			MaxConn:              f.MaxConn,
			IPMaxConn:            f.IPMaxConn,
			IPSpeedID:            f.IPSpeedID,
			ProxyProtocol:        f.ProxyProtocol,
			ProxyProtocolReceive: proxyProtocolReceive,
			ProxyProtocolSend:    proxyProtocolSend,
		})
	}
	for i := range rows {
		if strings.TrimSpace(rows[i].Strategy) == "" {
			rows[i].Strategy = "fifo"
		}
	}
	return rows, nil
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return value
}

func normalizeForwardProxyProtocol(legacy, receive, send int) (int, int) {
	if send == 0 && legacy > 0 {
		send = legacy
	}
	return receive, send
}
