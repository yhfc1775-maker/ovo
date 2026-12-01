package repo

import (
	"database/sql"
	"errors"

	"gorm.io/gorm"

	"go-backend/internal/store/model"
)

// ErrNftTunnelNotDirect / ErrNftTunnelNotSingleEntry 是 nft 单入口 /
// Type-1 门的定型拒绝（C-1 家族）：调用方以 errors.Is 区分“门禁
// 拒绝”（逐行跳过 + 点名）与仓储错（整单中止）。文案与旧三面逐字一致。
var (
	ErrNftTunnelNotDirect      = errors.New("nftables 节点仅支持直连隧道")
	ErrNftTunnelNotSingleEntry = errors.New("nftables 节点仅支持单入口隧道")
)

// ValidateNftTunnelEntryGate 是混合态 nft 家族（C-1~C-5）的唯一共用门：
// 含 nftables 入口节点的隧道必须为直连（Type 1）且单入口。
//
// 它是纯函数——调用方先算出 hasNftEntry（入口节点是否含 nftables
// 模式），门本身只判 type 与入口数，不读库、不做网络调用。创建
// （handler tunnelCreate）、更新（handler tunnelUpdate）与备份导入
// （本包 importTunnels / importForwards）三面共用此函数，不再各自
// 抄写同一对 if；转发 intake 面（handler validateNftablesForwardRequest）
// 的 type/入口数两支同样委托给它。
func ValidateNftTunnelEntryGate(tunnelType int, entryNodeIDs []int64, hasNftEntry bool) error {
	if !hasNftEntry {
		return nil
	}
	if tunnelType != 1 {
		return ErrNftTunnelNotDirect
	}
	if len(entryNodeIDs) != 1 {
		return ErrNftTunnelNotSingleEntry
	}
	return nil
}

// TunnelEntryNodeIDsTx 是 TunnelEntryNodeIDs 的事务内版本：返回隧道
// 的入口节点 ID（chain_type "1"），按 inx/id 排序。供备份导入在
// 同一事务内对恢复中的隧道行做门禁复检。
func (r *Repository) TunnelEntryNodeIDsTx(tx *gorm.DB, tunnelID int64) ([]int64, error) {
	if tx == nil {
		return nil, errors.New("database unavailable")
	}
	var ids []int64
	err := tx.Model(&model.ChainTunnel{}).
		Where("tunnel_id = ? AND chain_type = ?", tunnelID, "1").
		Order("inx ASC, id ASC").
		Pluck("node_id", &ids).Error
	if err != nil {
		return nil, err
	}
	return ids, nil
}

// TunnelEntryUsesNftablesTx 报告给定的入口节点中是否有任一节点运行
// 在 nftables 转发模式（事务内读，见 GetNodeForwardModeTx）。
// 引用节点在目标库不存在时按“非 nft”计——其链路行在导入段内
// 本就会被跳过（D4-03），不以此为由使整单失败；其余仓储错原样返回。
func (r *Repository) TunnelEntryUsesNftablesTx(tx *gorm.DB, entryNodeIDs []int64) (bool, error) {
	if tx == nil {
		return false, errors.New("database unavailable")
	}
	for _, nodeID := range entryNodeIDs {
		mode, err := r.GetNodeForwardModeTx(tx, nodeID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return false, err
		}
		if mode == "nftables" {
			return true, nil
		}
	}
	return false, nil
}

// ValidateNftTunnelEntryGateTx 是导入面的门禁组合：同一事务内读
// 入口节点模式，再过共用门。门禁拒绝返回上述定型哨兵（调用方
// errors.Is 识别后逐行跳过）；仓储错原样返回（调用方整单中止）。
func (r *Repository) ValidateNftTunnelEntryGateTx(tx *gorm.DB, tunnelType int, entryNodeIDs []int64) error {
	hasNft, err := r.TunnelEntryUsesNftablesTx(tx, entryNodeIDs)
	if err != nil {
		return err
	}
	return ValidateNftTunnelEntryGate(tunnelType, entryNodeIDs, hasNft)
}
