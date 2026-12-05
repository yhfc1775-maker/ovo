package repo

import (
	"database/sql"
	"errors"
	"log"
	"net"
	"sort"
	"strconv"
	"strings"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// InboundCounterSample is one cumulative nft counter reported by an agent.
type InboundCounterSample struct {
	InboundID int64
	Protocol  string
	Direction string // "in" (client upload) or "out" (client download)
	Epoch     string
	Bytes     int64
}

func (r *Repository) ListNodeKernels(nodeID int64) ([]model.NodeKernel, error) {
	return r.ListNodeKernelsPage(nodeID, 0, 0)
}

// ListNodeKernelsPage is ListNodeKernels with the shared list-page
// bound (C-01): zero current/size keeps the legacy full list. On an
// explicit page the managed companion kernels are excluded in SQL so
// they never consume a visible page slot — kernelViews drops them
// from the view either way, and the companion type is always written
// as kernel.TypeSingboxCompanion.
func (r *Repository) ListNodeKernelsPage(nodeID int64, current, size int) ([]model.NodeKernel, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeKernel
	q := r.db.Order("node_id ASC, id ASC")
	if nodeID > 0 {
		q = q.Where("node_id = ?", nodeID)
	}
	if current > 0 && size > 0 {
		q = q.Where("kernel_type <> ?", kernel.TypeSingboxCompanion)
	}
	return rows, applyListPage(q, []int{current, size}).Find(&rows).Error
}

// CountNodeInboundsByKernelIDs counts non-companion inbounds per
// kernel, one grouped query per 500-id chunk (C-01: kernelViews must
// not read the whole inbound table to count the current kernel page).
func (r *Repository) CountNodeInboundsByKernelIDs(ids []int64) (map[int64]int, error) {
	out := make(map[int64]int, len(ids))
	if r == nil || r.db == nil {
		return out, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(ids) {
		var rows []struct {
			KernelID int64 `gorm:"column:kernel_id"`
			Count    int64 `gorm:"column:n"`
		}
		if err := r.db.Model(&model.NodeInbound{}).
			Select("kernel_id, COUNT(*) AS n").
			Where("kernel_id IN ?", chunk).
			Where("companion_of <= 0 OR companion_of IS NULL").
			Group("kernel_id").
			Find(&rows).Error; err != nil {
			return out, err
		}
		for _, row := range rows {
			out[row.KernelID] = int(row.Count)
		}
	}
	return out, nil
}

// ListNodeKernelsByIDs returns the kernels for the given IDs, keyed by ID.
// AUD-14 (2.1.35 audit): inboundList paginates inbounds but loaded the
// whole kernel table; fetch only the current page's kernels.
func (r *Repository) ListNodeKernelsByIDs(ids []int64) (map[int64]*model.NodeKernel, error) {
	out := make(map[int64]*model.NodeKernel)
	if r == nil || r.db == nil {
		return out, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(ids) {
		var rows []model.NodeKernel
		if err := r.db.Where("id IN ?", chunk).Order("node_id ASC, id ASC").Find(&rows).Error; err != nil {
			return out, err
		}
		for i := range rows {
			out[rows[i].ID] = &rows[i]
		}
	}
	return out, nil
}

func (r *Repository) ListKernelNodeIDs() ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var ids []int64
	err := r.db.Model(&model.NodeKernel{}).Distinct("node_id").Order("node_id ASC").Pluck("node_id", &ids).Error
	return ids, err
}

func (r *Repository) GetNodeKernel(id int64) (*model.NodeKernel, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var k model.NodeKernel
	err := r.db.Where("id = ?", id).First(&k).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &k, err
}

func (r *Repository) GetNodeKernelByType(nodeID int64, kernelType string) (*model.NodeKernel, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var k model.NodeKernel
	err := r.db.Where("node_id = ? AND kernel_type = ?", nodeID, kernelType).First(&k).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &k, err
}

func (r *Repository) GetNodePortMux(nodeID int64) (*model.NodePortMux, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var m model.NodePortMux
	err := r.db.Where("node_id = ?", nodeID).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &m, err
}

func (r *Repository) ListNodePortMuxes() ([]model.NodePortMux, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodePortMux
	return rows, r.db.Order("node_id ASC").Find(&rows).Error
}

// ListNodePortMuxBindings loads only nodes which have a mux record, in two
// bounded-count queries. A mux-list read must not issue queries per node.
func (r *Repository) ListNodePortMuxBindings() ([]model.NodeKernel, []model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, nil, errors.New("repository not initialized")
	}
	var kernels []model.NodeKernel
	var inbounds []model.NodeInbound
	nodes := r.db.Model(&model.NodePortMux{}).Select("node_id")
	if err := r.db.Where("node_id IN (?)", nodes).Order("node_id, id").Find(&kernels).Error; err != nil {
		return nil, nil, err
	}
	if err := r.db.Where("node_id IN (?)", nodes).Order("inx, id").Find(&inbounds).Error; err != nil {
		return nil, nil, err
	}
	// P2-3：读面解密服务端密钥字段（mux 视图与下发渲染消费明文）。
	if err := r.decryptInboundRows(inbounds); err != nil {
		return nil, nil, err
	}
	return kernels, inbounds, nil
}

// ListNodePortMuxBindingsRaw 与 ListNodePortMuxBindings 同查询但不解密
// （C-REA1-01）：复用列表/视图只消费 SNI/端口等非密钥列，坏行存在
// 时列表页不应被同一坏行堵死。消费明文密钥的调用方不得改用本方法。
func (r *Repository) ListNodePortMuxBindingsRaw() ([]model.NodeKernel, []model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, nil, errors.New("repository not initialized")
	}
	var kernels []model.NodeKernel
	var inbounds []model.NodeInbound
	nodes := r.db.Model(&model.NodePortMux{}).Select("node_id")
	if err := r.db.Where("node_id IN (?)", nodes).Order("node_id, id").Find(&kernels).Error; err != nil {
		return nil, nil, err
	}
	if err := r.db.Where("node_id IN (?)", nodes).Order("inx, id").Find(&inbounds).Error; err != nil {
		return nil, nil, err
	}
	return kernels, inbounds, nil
}

func (r *Repository) UpsertNodePortMux(m *model.NodePortMux) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return upsertNodePortMux(r.db, m)
}

func upsertNodePortMux(db *gorm.DB, m *model.NodePortMux) error {
	return db.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "node_id"}},
		DoUpdates: clause.AssignmentColumns([]string{
			"enabled", "listen", "port", "rules", "fallback_target", "fallback_proxy",
			"status", "last_error", "config_hash", "applied_hash", "updated_time",
		}),
	}).Create(m).Error
}

type InboundMuxState struct {
	Port        int
	AcceptProxy int
}

// SaveNodePortMuxWithInbounds commits the public listener and every native
// listener's loopback/PROXY state together. The caller holds the node's port
// allocation lock across validation and this transaction, releasing before IO.
func (r *Repository) SaveNodePortMuxWithInbounds(m *model.NodePortMux, states map[int64]InboundMuxState, now int64) error {
	if r == nil || r.db == nil || m == nil {
		return errors.New("repository not initialized or mux missing")
	}
	ids := make([]int64, 0, len(states))
	for id := range states {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	return r.db.Transaction(func(tx *gorm.DB) error {
		for _, id := range ids {
			state := states[id]
			res := tx.Model(&model.NodeInbound{}).Where("id = ? AND node_id = ?", id, m.NodeID).Updates(map[string]interface{}{
				"mux_port": state.Port, "accept_proxy_protocol": state.AcceptProxy, "updated_time": now,
			})
			if res.Error != nil {
				return res.Error
			}
			if res.RowsAffected != 1 {
				return errors.New("inbound changed during mux save")
			}
		}
		return upsertNodePortMux(tx, m)
	})
}

func (r *Repository) UpdateNodePortMuxFields(nodeID int64, fields map[string]interface{}) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.NodePortMux{}).Where("node_id = ?", nodeID).Updates(fields).Error
}

func (r *Repository) CreateNodeKernel(k *model.NodeKernel) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	// 零值家族收口：NodeKernel.Enabled 带 `default:1`，Create 会吞掉
	// 显式 0。现行两个调用点恒传 1，此处仍按 CreateNodeInbound
	// （BUG-A4-1）范式留意图写回，避免未来调用方踩中同族坑。
	wantEnabled := k.Enabled
	// R4X-023：调用方均为 check-then-insert（GetNodeKernelByType 得 nil
	// 才 Create），两条产品路径并发到达时（WS 重连对账 syncRealmNodes
	// 与同步 switchTunnelEngine / 管理员双击安装）双插同键，败者此前
	// 吃 (node_id, kernel_type) UNIQUE 约束错误并把裸 DB 错误回给调用
	// 方。改冲突安全写法：ON CONFLICT DO NOTHING 单语句插入，未插入
	// 说明胜者行已落库——回读既有行写入 k 并幂等成功（胜者行内容与
	// 本次拟插入行同口径，见批 9 spike 定性）。与 node_seq 的冲突安全
	// 范式同源；非重试语义，不掩盖其他错误。
	res := r.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "node_id"}, {Name: "kernel_type"}},
		DoNothing: true,
	}).Create(k)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		existing, err := r.GetNodeKernelByType(k.NodeID, k.KernelType)
		if err != nil {
			return err
		}
		if existing == nil {
			return errors.New("node kernel create conflicted but row not found")
		}
		*k = *existing
		return nil
	}
	if wantEnabled == 0 {
		if err := r.db.Model(&model.NodeKernel{}).Where("id = ?", k.ID).Update("enabled", 0).Error; err != nil {
			return err
		}
		k.Enabled = 0
	}
	return nil
}

// UpdateNodeKernelFields updates selected columns; zero values are written.
func (r *Repository) UpdateNodeKernelFields(id int64, fields map[string]interface{}) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.NodeKernel{}).Where("id = ?", id).Updates(fields).Error
}

func (r *Repository) DeleteNodeKernel(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		var ids []int64
		if err := tx.Model(&model.NodeInbound{}).Where("kernel_id = ?", id).Pluck("id", &ids).Error; err != nil {
			return err
		}
		if err := deleteInboundRowsByIDsTx(tx, ids); err != nil {
			return err
		}
		if err := tx.Where("kernel_id = ?", id).Delete(&model.NodeInbound{}).Error; err != nil {
			return err
		}
		// FIX-CASCADE（E1-10）：存活入站对被删入站的链式/分流引用
		// 与订阅 CSV 引用同步回写清理（口径见
		// cleanupInboundReferencesTx）。
		if err := cleanupInboundReferencesTx(tx, ids); err != nil {
			return err
		}
		// AUDIT-R1 (TST-002): 删除 R5-B7 误加的行。UserInbound 模型没有 kernel_id 列
		//（仅 user_id/inbound_id/relay_id），该删除恒以 "no such column" 失败并回滚
		// 整个内核删除；NodeInbound 的 kernel_id 已由上一行清理，无悬空可清。
		return tx.Where("id = ?", id).Delete(&model.NodeKernel{}).Error
	})
}

// pluckInboundRelayIDsTx 在 relay 行被删除之前物化其 id 集合。
// user_inbound.relay_id 的键空间是 NodeInboundRelay.id，与 inbound id /
// forward id 是相互独立的自增序列：清理授权行必须用物化的 relay id
// 集合，严禁用其它实体的 id 集合代替（A3-02：旧 deleteNodeKernelsTx
// 用入站 id 集合套 relay_id，数值碰撞时静默误删其它节点中转的授权）。
// 本函数只供单值谓词调用点（forward_id = ? / inbound_id = ?）；
// 按 id 集合物化的调用点必须走分块变体 pluckInboundRelayIDsByColumnTx
// （K8/X01-001：集合无上界，整体塞单个 IN ? 会越 SQL 变量上限）。
func pluckInboundRelayIDsTx(tx *gorm.DB, where string, args ...interface{}) ([]int64, error) {
	var relayIDs []int64
	if err := tx.Model(&model.NodeInboundRelay{}).Where(where, args...).Pluck("id", &relayIDs).Error; err != nil {
		return nil, err
	}
	return relayIDs, nil
}

// pluckInboundRelayIDsByColumnTx 是 pluckInboundRelayIDsTx 的分块
// 变体：按 column（inbound_id / forward_id，调用点写死的字面量）
// 的 id 集合分块物化 relay id，一处收口全部级联调用方。每块
// inListChunkSize 个变量，同时低于 SQLite 32766 与 PG 65535 上限。
func pluckInboundRelayIDsByColumnTx(tx *gorm.DB, column string, ids []int64) ([]int64, error) {
	var relayIDs []int64
	for _, chunk := range chunkInt64IDs(ids) {
		var part []int64
		if err := tx.Model(&model.NodeInboundRelay{}).Where(column+" IN ?", chunk).Pluck("id", &part).Error; err != nil {
			return nil, err
		}
		relayIDs = append(relayIDs, part...)
	}
	return relayIDs, nil
}

// deleteUserInboundGrantsByRelayIDsTx 按物化的 relay id 集合清理
// user_inbound 授权行（各删除级联统一手法，A3-02/X2-01）。
// relay 集合随级联规模无上界，内部分块回灌——全部调用方经此
// 一处收口（K8/X01-001）。
func deleteUserInboundGrantsByRelayIDsTx(tx *gorm.DB, relayIDs []int64) error {
	return deleteByIDSliceInChunksTx(tx, &model.UserInbound{}, "relay_id", relayIDs)
}

// deleteInboundRowsByIDsTx 清理一组入站的计数行、中转行与授权行
// （删内核与删节点级联共用）。ids 为单内核/单节点的全部入站 id，
// 规模无上界（K8/X01-001：33k 入站整体回灌单个 IN ? 必越 SQLite
// 32766 / PG 65535 变量上限），全部回灌点走 chunkInt64IDs 分块；
// relay 授权按删除前物化的 relay id 集合清（A3-02，见
// pluckInboundRelayIDsTx 注记）。删除顺序与旧实现一致：先物化
// relay 集，再删计数/中转/按入站授权，最后按 relay 集删授权。
func deleteInboundRowsByIDsTx(tx *gorm.DB, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	relayIDs, err := pluckInboundRelayIDsByColumnTx(tx, "inbound_id", ids)
	if err != nil {
		return err
	}
	for _, chunk := range chunkInt64IDs(ids) {
		if err := tx.Where("inbound_id IN ?", chunk).Delete(&model.NodeInboundCounter{}).Error; err != nil {
			return err
		}
		if err := tx.Where("inbound_id IN ?", chunk).Delete(&model.NodeInboundRelay{}).Error; err != nil {
			return err
		}
		// B4/F-010: 级联删入站时同步清 user_inbound（按 inbound_id），
		// 与单删入站（DeleteNodeInbound）口径一致，否则孤儿分配行
		// 可阻断后续订阅分配保存。
		if err := tx.Where("inbound_id IN ?", chunk).Delete(&model.UserInbound{}).Error; err != nil {
			return err
		}
	}
	// A3-02/X2-01 统一手法：指向被删 relay 行的授权按物化集合清。
	return deleteUserInboundGrantsByRelayIDsTx(tx, relayIDs)
}

func deleteNodeKernelsTx(tx *gorm.DB, nodeID int64) error {
	var ids []int64
	if err := tx.Model(&model.NodeInbound{}).Where("node_id = ?", nodeID).Pluck("id", &ids).Error; err != nil {
		return err
	}
	if err := deleteInboundRowsByIDsTx(tx, ids); err != nil {
		return err
	}
	if err := tx.Where("node_id = ?", nodeID).Delete(&model.NodeInbound{}).Error; err != nil {
		return err
	}
	// FIX-CASCADE（E1-10）：同 DeleteNodeKernel 的引用回写清理
	//（删节点级联经本函数删全部入站，跨节点引用方在此收口）。
	if err := cleanupInboundReferencesTx(tx, ids); err != nil {
		return err
	}
	return tx.Where("node_id = ?", nodeID).Delete(&model.NodeKernel{}).Error
}

func (r *Repository) ListNodeInbounds(page ...int) ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	q := r.db.Order("inx ASC, id ASC")
	if len(page) == 2 && page[0] > 0 && page[1] > 0 {
		// Hidden companion rows must not consume a visible page slot.
		q = q.Where("companion_of <= 0 OR companion_of IS NULL")
	}
	if err := applyListPage(q, page).Find(&rows).Error; err != nil {
		return nil, err
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRows(rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListNodeInboundsSkippingDecryptFailures 与 ListNodeInbounds 同查
// 询，但逐行试解密、解不开的行跳过并单列（R3-P2-6）：订阅只读视
// 图不应被一行坏密钥堵死整单；调用方凭 skipped 判断哪些订阅受影
// 响。kept 只含可解密行；skipped 只含身份摘要。写面/下发等消费明
// 文密钥的调用方不得改用本方法——跳过的行没有可用密钥。
func (r *Repository) ListNodeInboundsSkippingDecryptFailures() ([]model.NodeInbound, []SkippedDecryptInbound, error) {
	if r == nil || r.db == nil {
		return nil, nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Order("inx ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, nil, err
	}
	kept, skipped := skipUndecryptableInboundRows(r, rows)
	return kept, skipped, nil
}

// ListNodeInboundIDs returns the ids of all non-companion inbounds,
// in list order (C-01: a SourceAll subscription's view needs exactly
// this set; the id-only pluck keeps the fetch off the row payload).
func (r *Repository) ListNodeInboundIDs() ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var ids []int64
	err := r.db.Model(&model.NodeInbound{}).
		Where("companion_of <= 0 OR companion_of IS NULL").
		Order("inx ASC, id ASC").Pluck("id", &ids).Error
	return ids, err
}

// ListNodeInboundsBySourceIDs returns the non-companion inbounds
// imported from the given remote sources, in list order (C-01:
// subscription views resolve source-derived inbounds without
// reading the whole inbound table).
func (r *Repository) ListNodeInboundsBySourceIDs(sourceIDs []int64) ([]model.NodeInbound, error) {
	out := make([]model.NodeInbound, 0)
	if r == nil || r.db == nil {
		return out, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(sourceIDs) {
		var rows []model.NodeInbound
		if err := r.db.Where("source_id IN ?", chunk).
			Where("companion_of <= 0 OR companion_of IS NULL").
			Order("inx ASC, id ASC").Find(&rows).Error; err != nil {
			return out, err
		}
		out = append(out, rows...)
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRows(out); err != nil {
		return out, err
	}
	return out, nil
}

// ListNodeInboundsBySourceIDsSkippingDecryptFailures 与
// ListNodeInboundsBySourceIDs 同查询，但逐行试解密、解不开的行跳
// 过并单列（R3-P2-6）：订阅视图按源取行时坏行只影响含它的订阅。
// kept 只含可解密行；skipped 只含身份摘要。
func (r *Repository) ListNodeInboundsBySourceIDsSkippingDecryptFailures(sourceIDs []int64) ([]model.NodeInbound, []SkippedDecryptInbound, error) {
	out := make([]model.NodeInbound, 0)
	if r == nil || r.db == nil {
		return out, nil, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(sourceIDs) {
		var rows []model.NodeInbound
		if err := r.db.Where("source_id IN ?", chunk).
			Where("companion_of <= 0 OR companion_of IS NULL").
			Order("inx ASC, id ASC").Find(&rows).Error; err != nil {
			return out, nil, err
		}
		out = append(out, rows...)
	}
	kept, skipped := skipUndecryptableInboundRows(r, out)
	return kept, skipped, nil
}

// ListNodeInboundRelays returns all inbound-relay links.
func (r *Repository) ListNodeInboundRelays() ([]model.NodeInboundRelay, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInboundRelay
	return rows, r.db.Order("id ASC").Find(&rows).Error
}

// ListNodeInboundsByIDs returns the inbounds for the given IDs, keyed by
// ID. AUD-13 (2.1.35 audit): getMyInbounds used to read the whole
// node_inbound table and filter in memory; fetch only the assigned IDs.
func (r *Repository) ListNodeInboundsByIDs(ids []int64) (map[int64]*model.NodeInbound, error) {
	out := make(map[int64]*model.NodeInbound)
	if r == nil || r.db == nil {
		return out, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(ids) {
		var rows []model.NodeInbound
		if err := r.db.Where("id IN ?", chunk).Order("inx ASC, id ASC").Find(&rows).Error; err != nil {
			return out, err
		}
		for i := range rows {
			out[rows[i].ID] = &rows[i]
		}
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRowMap(out); err != nil {
		return out, err
	}
	return out, nil
}

// ListNodeInboundsByIDsSkippingDecryptFailures 与
// ListNodeInboundsByIDs 同查询，但逐行试解密、解不开的行跳过并单
// 列（R3-P2-6）：按 ID 取行时坏行只影响含它的订阅/分配，其余照常
// 返回。skipped 按 ID 升序，只含身份摘要。
func (r *Repository) ListNodeInboundsByIDsSkippingDecryptFailures(ids []int64) (map[int64]*model.NodeInbound, []SkippedDecryptInbound, error) {
	out := make(map[int64]*model.NodeInbound)
	if r == nil || r.db == nil {
		return out, nil, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(ids) {
		var rows []model.NodeInbound
		if err := r.db.Where("id IN ?", chunk).Order("inx ASC, id ASC").Find(&rows).Error; err != nil {
			return out, nil, err
		}
		for i := range rows {
			out[rows[i].ID] = &rows[i]
		}
	}
	skipped := make([]SkippedDecryptInbound, 0)
	for id, row := range out {
		if err := r.decryptInboundRow(row); err != nil {
			skipped = append(skipped, SkippedDecryptInbound{ID: id, SourceID: row.SourceID, CompanionOf: row.CompanionOf})
			delete(out, id)
		}
	}
	sort.Slice(skipped, func(i, j int) bool { return skipped[i].ID < skipped[j].ID })
	return out, skipped, nil
}

// ListNodeInboundRelaysByIDs returns the inbound-relay links for the given
// relay IDs, keyed by ID. AUD-13 (2.1.35 audit): same full-table read as
// ListNodeInbounds had in getMyInbounds.
func (r *Repository) ListNodeInboundRelaysByIDs(ids []int64) (map[int64]*model.NodeInboundRelay, error) {
	out := make(map[int64]*model.NodeInboundRelay)
	if r == nil || r.db == nil {
		return out, errors.New("repository not initialized")
	}
	for _, chunk := range chunkInt64IDs(ids) {
		var rows []model.NodeInboundRelay
		if err := r.db.Where("id IN ?", chunk).Order("id ASC").Find(&rows).Error; err != nil {
			return out, err
		}
		for i := range rows {
			out[rows[i].ID] = &rows[i]
		}
	}
	return out, nil
}

func (r *Repository) ListNodeInboundsByKernel(kernelID int64) ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Where("kernel_id = ?", kernelID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRows(rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListNodeInboundsByKernelRaw 与 ListNodeInboundsByKernel 同查询但不
// 解密（R4-P2-6）：卸载守卫（kernelChainGuard）与卸载后清理腿
// （kernelControl remove 的 removeInboundRelays 循环）只消费行 ID /
// 名称与链式引用关系等非密钥列，坏行存在时仍须完整走完——否则一
// 行坏就堵死整内核卸载、或留下孤儿中转转发。消费明文密钥的调用
// 方不得改用本方法。
func (r *Repository) ListNodeInboundsByKernelRaw(kernelID int64) ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Where("kernel_id = ?", kernelID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (r *Repository) GetNodeInbound(id int64) (*model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var in model.NodeInbound
	err := r.db.Where("id = ?", id).First(&in).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRow(&in); err != nil {
		return nil, err
	}
	return &in, nil
}

// GetNodeInboundRaw 读出单行入站但不解密服务端密钥字段（R2-P2-3，
// 与 P2-2 的 GetNodeSSHConfigRaw 同口径）：密钥丢失导致 Get 解密
// 失败时，编辑重录与删除坏行仍须从该行取回端口/协议等明文字段。
// 调用方绝不得把返回的密文值当成明文使用（拨号、回显、再落库原
// 文均禁止；写面须经 encryptInboundRow 重加密新值）。
func (r *Repository) GetNodeInboundRaw(id int64) (*model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var in model.NodeInbound
	err := r.db.Where("id = ?", id).First(&in).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &in, nil
}

// GetCompanionInbound returns the SS metering companion row derived
// from the given origin inbound, or (nil, nil) when none exists.
func (r *Repository) GetCompanionInbound(originID int64) (*model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var in model.NodeInbound
	err := r.db.Where("companion_of = ?", originID).Order("id ASC").First(&in).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRow(&in); err != nil {
		return nil, err
	}
	return &in, nil
}

// ListCompanionInbounds returns every SS metering companion row
// (companion_of > 0), ordered by origin then id.
func (r *Repository) ListCompanionInbounds() ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Where("companion_of > 0").Order("companion_of ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRows(rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// ListCompanionInboundsRaw 读出全部伴生入站行但不解密服务端密钥字段
// （C-REA1-04 同族漏网：cleanupStaleCompanions 只消费 ID/NodeID/
// CompanionOf，不消费密钥——走原始行，一行坏伴生行不得让整轮清理
// return）。调用方绝不得把返回的密文值当成明文使用。
func (r *Repository) ListCompanionInboundsRaw() ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Where("companion_of > 0").Order("companion_of ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

func (r *Repository) CreateNodeInbound(in *model.NodeInbound) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	// AUDIT-R3 (F2X-001): per-node 端口分配锁已上移到调用方
	//（inboundSave/remote_source/kernel_external），覆盖"检查→插入"
	// 临界区。此处不再加锁（sync.Mutex 不可重入）。
	// BUG-A4-1: Enabled 带 gorm `default:1`，db.Create 会把显式 0 当未设置
	// 丢弃、由列默认值 1 接管并回填结构体——enabled:false 建出来的入站
	// 直接启用上线。故先留住调用方意图，创建后再写回。所有调用方都显式
	// 给 Enabled 赋值（inboundSave 默认 1、externalRow 恒 1），意图为 0
	// 必是显式禁用。改模型标签去掉 default 会触发存量库 AutoMigrate 的
	// 列变更（SQLite 需重建表），故在仓库层收口。
	wantEnabled := in.Enabled
	// P2-3：写面加密服务端密钥字段（加密失败返回错误不落库）；以加
	// 密副本写库，调用方行内仍持明文（与落库前形态一致），只取回
	// 新行 ID 与 enabled 写回意图。
	stored := *in
	if err := r.encryptInboundRow(&stored); err != nil {
		return err
	}
	// FIX132-C（A3-06）：建行与 enabled 写回包进同一事务。旧实现
	// 两步非原子，写回失败时行已落库且 enabled=1（与调用方显式
	// 禁用意图相反）并已上线。
	if err := r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&stored).Error; err != nil {
			return err
		}
		if wantEnabled == 0 {
			if err := tx.Model(&model.NodeInbound{}).Where("id = ?", stored.ID).Update("enabled", 0).Error; err != nil {
				return err
			}
			stored.Enabled = 0
		}
		return nil
	}); err != nil {
		return err
	}
	in.ID = stored.ID
	in.Enabled = stored.Enabled
	return nil
}

// SaveNodeInbound writes the editable columns; traffic is left untouched so a
// concurrent collection is not overwritten.
func (r *Repository) SaveNodeInbound(in *model.NodeInbound) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	// P2-3：写面加密服务端密钥字段（加密失败返回错误不落库）；以加
	// 密副本写库，调用方行内仍持明文。
	stored := *in
	if err := r.encryptInboundRow(&stored); err != nil {
		return err
	}
	return r.db.Model(&model.NodeInbound{}).Where("id = ?", stored.ID).Updates(map[string]interface{}{
		"name":                  stored.Name,
		"protocol":              stored.Protocol,
		"listen":                stored.Listen,
		"port":                  stored.Port,
		"mux_port":              stored.MuxPort,
		"transport":             stored.Transport,
		"security":              stored.Security,
		"settings":              stored.Settings,
		"extra":                 stored.Extra,
		"share_host":            stored.ShareHost,
		"share_address_mode":    stored.ShareAddressMode,
		"remark":                stored.Remark,
		"relay_only":            stored.RelayOnly,
		"accept_proxy_protocol": stored.AcceptProxyProtocol,
		"relay_whitelist":       stored.RelayWhitelist,
		"whitelist_extra":       stored.WhitelistExtra,
		// F8 (historical): the companion sync used to mirror the
		// origin's inx onto companions; without the column here that
		// assignment was silently dropped (same BUG-A2-1 lesson).
		// Every other caller loads the row first, so this writes back
		// the stored value unchanged.
		"inx":         stored.Inx,
		"enabled":     stored.Enabled,
		"outbound_id": stored.OutboundID,
		"split_rules": stored.SplitRules,
		// BUG-A2-1: 此列曾漏在白名单外——inboundSave 与 inboundSplitSave
		// 都赋值 row.OutboundIPStrategy，落库时被静默丢弃，编辑策略永不生效。
		"outbound_ip_strategy": stored.OutboundIPStrategy,
		// R20-X-02 (F-02): 同类复发——inboundSave 经 applyInboundToModel
		// 赋值 row.ConnIdleSeconds，落库时被静默丢弃，编辑空闲超时报
		// code 0 却不生效（list 与渲染 policy 均显旧值）。
		"conn_idle_seconds": stored.ConnIdleSeconds,
		// SS 计量伴生标记与开关列（历史：伴生行由 reconcile 维护，
		// 原入站开关由 inboundSave 写；伴生已下线，两列只停写不
		// 删列，同 BUG-A2-1 教训，赋值必须与白名单同步）。
		// C-03 (historical): 同 BUG-A2-1 家族——伴生分裂迁移
		// （ensureCompanionKernel / moveCompanionsToKernel）改既有
		// 行的 KernelID，此列不在白名单时赋值被静默丢弃，迁移看似
		// 成功、伴生仍留在主内核上（测试
		// TestC03EnsureCompanionKernelSplitsOnNewAgent 当场抓获）。
		// 其余调用方先读行再写回，此处写回的即存量值，不变。
		"kernel_id":        stored.KernelID,
		"companion_of":     stored.CompanionOf,
		"metering_enabled": stored.MeteringEnabled,
		// In-place SS metering switch (same BUG-A2-1 lesson as above:
		// without the column here the save is silently dropped).
		"ss_subscription_users": stored.SSSubscriptionUsers,
		"updated_time":          stored.UpdatedTime,
	}).Error
}

func (r *Repository) DeleteNodeInbound(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		relayIDs, err := pluckInboundRelayIDsTx(tx, "inbound_id = ?", id)
		if err != nil {
			return err
		}
		if err := tx.Where("inbound_id = ?", id).Delete(&model.NodeInboundCounter{}).Error; err != nil {
			return err
		}
		if err := tx.Where("inbound_id = ?", id).Delete(&model.NodeInboundRelay{}).Error; err != nil {
			return err
		}
		// Clean up user subscription assignments pointing at this inbound,
		// otherwise they become orphans that block future saves ("inbound not found").
		if err := tx.Where("inbound_id = ?", id).Delete(&model.UserInbound{}).Error; err != nil {
			return err
		}
		// A3-02/X2-01 统一手法：指向被删 relay 行的授权按物化集合清。
		if err := deleteUserInboundGrantsByRelayIDsTx(tx, relayIDs); err != nil {
			return err
		}
		if err := tx.Where("id = ?", id).Delete(&model.NodeInbound{}).Error; err != nil {
			return err
		}
		// FIX-CASCADE（E1-10）：同 DeleteNodeKernel 的引用回写清理
		//（单删入站面：其他入站 outbound_id / split_rules 与订阅
		// CSV 对本入站的引用同步摘除）。
		return cleanupInboundReferencesTx(tx, []int64{id})
	})
}

func (r *Repository) ResetNodeInboundTraffic(id int64, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.NodeInbound{}).Where("id = ?", id).Updates(map[string]interface{}{
		"upload_bytes":   0,
		"download_bytes": 0,
		"updated_time":   now,
	}).Error
}

func listNodeInboundPortsTx(tx *gorm.DB, nodeID int64, excludeInboundID int64) ([]int, error) {
	// P01-001：实现收敛到统一占用文件的多值排除形，本函数只做单值适配。
	var excl []int64
	if excludeInboundID > 0 {
		excl = []int64{excludeInboundID}
	}
	return listNodeInboundPortsExclTx(tx, nodeID, excl)
}

// NodePortOccupant names what already uses port on a node, or "" when free.
func (r *Repository) NodePortOccupant(nodeID int64, port int, excludeInboundID int64, network ...string) (string, error) {
	return r.NodePortRangeOccupant(nodeID, port, port, excludeInboundID, network...)
}

// ListNodeInboundsRaw 与 ListNodeInbounds 同查询但不解密（R2-P2-3）：
// 链式引用索引（loadChainRefIndex）只消费 outbound_id/split_rules
// 等非密钥列，坏行存在时索引仍须完整——否则删除坏行的守卫先被
// 同一坏行堵死，逃生口走不通。渲染/下发等消费明文密钥的调用方
// 不得改用本方法。
func (r *Repository) ListNodeInboundsRaw() ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Order("inx ASC, id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListNodeInboundsByNodeRaw 与 ListNodeInboundsByNode 同查询但不解密
// （R2-P2-3）：端口冲突检查只消费端口/复用/SNI 等非密钥列，坏行
// 存在时新建/编辑其他入站与修复坏行本身都不应被同一坏行堵死。
// 消费明文密钥的调用方不得改用本方法。
func (r *Repository) ListNodeInboundsByNodeRaw(nodeID int64) ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Where("node_id = ?", nodeID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	return rows, nil
}

// ListNodeInboundsByNode returns every inbound on a node (all kernels).
func (r *Repository) ListNodeInboundsByNode(nodeID int64) ([]model.NodeInbound, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.NodeInbound
	if err := r.db.Where("node_id = ?", nodeID).Order("id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	// P2-3：读面解密服务端密钥字段。
	if err := r.decryptInboundRows(rows); err != nil {
		return nil, err
	}
	return rows, nil
}

// NodePortRangeOccupant reports what listens on any port in [lo, hi] of a
// node: an inbound, a forward or a tunnel
// ("" when free). P01-001: the occupancy knowledge lives in the unified
// four-source predicate (NodePortRangeOccupancyTx); this function only
// maps sources to display names, keeping the historical precedence
// (inbound → forward → tunnel, with the companion special case).
func (r *Repository) NodePortRangeOccupant(nodeID int64, lo, hi int, excludeInboundID int64, network ...string) (string, error) {
	if r == nil || r.db == nil {
		return "", errors.New("repository not initialized")
	}
	var excl PortExclusions
	if excludeInboundID > 0 {
		excl.InboundIDs = []int64{excludeInboundID}
	}
	occ, err := r.NodePortRangeOccupancyTx(r.db, nodeID, lo, hi, excl, network...)
	if err != nil {
		return "", err
	}
	switch {
	case occ.Sources[PortSourceInbound]:
		// F7 (B-05): name a metering companion when one occupies the
		// range — it appears in no user-facing list and cannot be
		// moved or deleted directly, so the generic label would send
		// the user hunting for a service that does not exist for
		// them. The port frees up by disabling subscription metering
		// on the origin inbound.
		if occ.InboundCompanion {
			return "SS 计量伴生入站", nil
		}
		return "其他节点服务", nil
	case occ.Sources[PortSourceForward]:
		return "转发", nil
	case occ.Sources[PortSourceChain]:
		return "隧道", nil
	case occ.Sources[PortSourceCompanion]:
		// P1-01：伴生 Clash API 派生口——agent 常驻监听，无行可点名，
		// 报来源即可。
		return "伴生 Clash API", nil
	}
	return "", nil
}

// NodePortRangeOccupantExcluding is NodePortRangeOccupant with a list of
// inbound IDs to exclude (NodePortRangeOccupant takes only one). The
// port-mux conflict check uses it to ignore the other muxed inbounds
// sharing the mux port while still reporting any other occupant.
func (r *Repository) NodePortRangeOccupantExcluding(nodeID int64, lo, hi int, excludeInboundIDs []int64, network ...string) (string, error) {
	if r == nil || r.db == nil {
		return "", errors.New("repository not initialized")
	}
	occ, err := r.NodePortRangeOccupancyTx(r.db, nodeID, lo, hi, PortExclusions{InboundIDs: excludeInboundIDs}, network...)
	if err != nil {
		return "", err
	}
	switch {
	case occ.Sources[PortSourceInbound]:
		if occ.InboundCompanion {
			return "SS 计量伴生入站", nil
		}
		return "其他节点服务", nil
	case occ.Sources[PortSourceForward]:
		return "转发", nil
	case occ.Sources[PortSourceChain]:
		return "隧道", nil
	case occ.Sources[PortSourceCompanion]:
		return "伴生 Clash API", nil
	}
	return "", nil
}

// NodeForwardOrTunnelPortRangeOccupant reports whether a forward or chain
// tunnel listens on any port in [lo, hi] of a node ("" when free). The
// port-mux save path uses this narrow check (not NodePortRangeOccupant):
// the inbounds on the mux port are the ones being multiplexed, so they
// must not count as occupants — only forwards and tunnels conflict.
func (r *Repository) NodeForwardOrTunnelPortRangeOccupant(nodeID int64, lo, hi int) (string, error) {
	if r == nil || r.db == nil {
		return "", errors.New("repository not initialized")
	}
	occ, err := r.NodePortRangeOccupancyTx(r.db, nodeID, lo, hi, PortExclusions{})
	if err != nil {
		return "", err
	}
	switch {
	case occ.Sources[PortSourceForward]:
		return "转发", nil
	case occ.Sources[PortSourceChain]:
		return "隧道", nil
	}
	return "", nil
}

// ApplyInboundCounterSamples converts cumulative counters into traffic deltas.
// R2X-033：基线语义与订阅管线同形——无基线（首采）或 epoch 变化
// 时只推进基线、delta=0，不把累计值计入（旧语义全量计，干净恢复
// 或内核重启换代后会把历史累计重复计入一遍）；同 epoch 前进取
// 差分；同 epoch 回退（计数器同代重置）当前值全量计，保持既有
// 语义。
// F2-02：样本按上报节点归属校验——入站 node_id ≠ 上报节点的样本
// 丢弃并聚合 warn（foreign），基线按 (node_id, inbound_id, protocol,
// direction) 键控。此前函数连 nodeID 参数都没有，全局基线可被任意
// 节点伪造、且可压制受害入站的真实 delta。
func (r *Repository) ApplyInboundCounterSamples(nodeID int64, samples []InboundCounterSample, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if len(samples) == 0 {
		return nil
	}

	// F-075（A4-004）：同一批内同 (inbound, protocol, direction)
	// 的重复样本先合并再算增量（同 epoch 取最大 Bytes；epoch
	// 变化说明计数器已重置，取后到样本为最新化身）。旧实现
	// prev 只读 DB 基线、批次内不推进，重复样本会重复计入。
	// 合并是纯函数，先于分片完成：合并后每个键在整批中只出现一次，
	// 这是 D6-03 分片后片间互不依赖的前提。
	merged := make(map[inboundCounterKey]InboundCounterSample, len(samples))
	mergedOrder := make([]inboundCounterKey, 0, len(samples))
	for _, s := range samples {
		k := inboundCounterKey{s.InboundID, s.Protocol, s.Direction}
		if cur, ok := merged[k]; ok {
			switch {
			case s.Epoch != cur.Epoch:
				merged[k] = s
			case s.Bytes > cur.Bytes:
				merged[k] = s
			}
			continue
		}
		merged[k] = s
		mergedOrder = append(mergedOrder, k)
	}
	ordered := make([]InboundCounterSample, 0, len(mergedOrder))
	for _, k := range mergedOrder {
		ordered = append(ordered, merged[k])
	}

	// D6-03：原实现把整批（实测 1200–2300 条 upsert + 数百条 UPDATE）
	// 塞进单个事务，串行占库 0.25–0.9s。改为按 200 条分片提交：
	// 每片内「基线推进 + 总量入账」仍是同一事务（原子性不变），
	// 片间键互不重叠、总量是可加表达式，故结果与单事务等价；
	// 某片失败时已提交片的基线与总量同步前进，以同批样本重试时
	// 已结算部分 delta=0，不会重复计入。
	const chunkSize = 200
	for start := 0; start < len(ordered); start += chunkSize {
		end := start + chunkSize
		if end > len(ordered) {
			end = len(ordered)
		}
		chunk := ordered[start:end]
		if err := r.db.Transaction(func(tx *gorm.DB) error {
			return applyInboundCounterChunk(tx, nodeID, chunk, now)
		}); err != nil {
			return err
		}
	}
	return nil
}

type inboundCounterKey struct {
	id        int64
	proto     string
	direction string
}

// applyInboundCounterChunk settles one chunk of merged samples in a
// single transaction: baseline upserts and inbound totals move together.
func applyInboundCounterChunk(tx *gorm.DB, nodeID int64, ordered []InboundCounterSample, now int64) error {
	{
		ids := make([]int64, 0, len(ordered))
		for _, s := range ordered {
			ids = append(ids, s.InboundID)
		}
		// F2-02: existence is no longer enough — the chunk also needs
		// each inbound's owning node to scope the samples.
		var owners []struct {
			ID     int64
			NodeID int64
		}
		if err := tx.Model(&model.NodeInbound{}).Select("id, node_id").Where("id IN ?", ids).Scan(&owners).Error; err != nil {
			return err
		}
		known := make(map[int64]int64, len(owners))
		for _, o := range owners {
			known[o.ID] = o.NodeID
		}

		// F-S01（R4 发版门项 11 升 P3）：基线行以 FOR UPDATE 读，
		// 与订阅管线同修法——PG Read Committed 下两路并发同一样本
		// 各按同一旧基线算 delta 会双计（门上实证入站后两轮双
		// 计）；行锁串行化后后到事务重读已提交基线、delta 归 0。
		// 按唯一键序取锁防锁序交叉；SQLite 方言自动忽略 FOR 子
		// 句，行为不变（MaxOpenConns(1) 本就串行）。
		var states []model.NodeInboundCounter
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("node_id = ? AND inbound_id IN ?", nodeID, ids).
			Order("inbound_id ASC, protocol ASC, direction ASC").
			Find(&states).Error; err != nil {
			return err
		}
		prev := make(map[inboundCounterKey]model.NodeInboundCounter, len(states))
		for _, st := range states {
			prev[inboundCounterKey{st.InboundID, st.Protocol, st.Direction}] = st
		}

		upload := make(map[int64]int64)
		download := make(map[int64]int64)
		unaccounted := make(map[int64]int64)
		foreign := make(map[int64]int64)
		// R2A-5：负值／非法方向样本此前静默 continue，与
		// unaccounted／foreign 同口径按入站聚合 warn，绝不静默。
		negative := make(map[int64]int64)
		badDirection := make(map[int64]int64)
		for _, s := range ordered {
			owner, ok := known[s.InboundID]
			if !ok {
				// 未归属样本：计数 ID 不属于任何现存入站。此前在这里
				// 静默丢弃（与 Type 1 转发计费恒 0 同型的故障面），
				// 现在按 ID 聚合打 warn，绝不静默。
				unaccounted[s.InboundID]++
				continue
			}
			if owner != nodeID {
				// F2-02: 入站存在但不属于上报节点——外节点样本绝不
				// 落基线、绝不入账（否则可伪造他人入站总量，或以
				// 乱序 epoch/字节压制受害入站的真实 delta），按 ID
				// 聚合 warn，与未归属同口径不静默。
				foreign[s.InboundID]++
				continue
			}
			if s.Bytes < 0 {
				// R2A-5：负字节样本按入站聚合 warn（方向非法同下）。
				// 方向原值不记日志（攻击者可控字符串，防日志注入）。
				negative[s.InboundID]++
				continue
			}
			if s.Direction != "in" && s.Direction != "out" {
				// R2A-5：非法方向样本按入站聚合 warn。
				badDirection[s.InboundID]++
				continue
			}
			// R2X-033：与订阅管线同形——无基线 / epoch 变化只
			// 推进基线（delta=0）；同 epoch 前进取差分；同 epoch
			// 回退全量计（既有语义不变）。
			var delta int64
			old, seen := prev[inboundCounterKey{s.InboundID, s.Protocol, s.Direction}]
			switch {
			case !seen:
				delta = 0
			case old.Epoch != s.Epoch:
				delta = 0
			case s.Bytes >= old.Bytes:
				delta = s.Bytes - old.Bytes
			default:
				delta = s.Bytes
			}
			if delta > 0 {
				// B08-001 同族：批内合并走饱和加，与落库面守卫同口径，
				// 防多样本增量先在 Go 层回绕为负再绕过 SQL 守卫。
				if s.Direction == "in" {
					upload[s.InboundID] = saturatingAddInt64(upload[s.InboundID], delta)
				} else {
					download[s.InboundID] = saturatingAddInt64(download[s.InboundID], delta)
				}
			}
			row := model.NodeInboundCounter{
				NodeID:      nodeID,
				InboundID:   s.InboundID,
				Protocol:    s.Protocol,
				Direction:   s.Direction,
				Epoch:       s.Epoch,
				Bytes:       s.Bytes,
				UpdatedTime: now,
			}
			if err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "node_id"}, {Name: "inbound_id"}, {Name: "protocol"}, {Name: "direction"}},
				DoUpdates: clause.AssignmentColumns([]string{"epoch", "bytes", "updated_time"}),
			}).Create(&row).Error; err != nil {
				return err
			}
		}
		for id, n := range unaccounted {
			log.Printf("kernel traffic sample unaccounted op=unknown_inbound inbound_id=%d samples=%d action=dropped", id, n)
		}
		for id, n := range foreign {
			log.Printf("kernel traffic sample foreign op=foreign_inbound node_id=%d inbound_id=%d samples=%d action=dropped", nodeID, id, n)
		}
		for id, n := range negative {
			log.Printf("kernel traffic sample negative op=negative_bytes node_id=%d inbound_id=%d samples=%d action=dropped", nodeID, id, n)
		}
		for id, n := range badDirection {
			log.Printf("kernel traffic sample bad_direction op=illegal_direction node_id=%d inbound_id=%d samples=%d action=dropped", nodeID, id, n)
		}
		for id := range known {
			up, down := upload[id], download[id]
			if up == 0 && down == 0 {
				continue
			}
			// B08-001 同族：入站累计字节是持久累加器，裸加溢出同
			// flow 三面（SQLite 回绕落库 / PG 报错回滚整批），走饱和口径。
			if err := tx.Model(&model.NodeInbound{}).Where("id = ?", id).Updates(map[string]interface{}{
				"upload_bytes":   saturatingCounterIncrExpr("upload_bytes", up),
				"download_bytes": saturatingCounterIncrExpr("download_bytes", down),
			}).Error; err != nil {
				return err
			}
		}
		return nil
	}
}

// InboundRelayView is a relay joined with the forward and tunnel behind it.
type InboundRelayView struct {
	model.NodeInboundRelay
	ForwardName   string
	ForwardStatus int
	RemoteAddr    string
	TunnelID      int64
	TunnelName    string
	TunnelType    int
	ForwardExists bool
}

// ForwardEntry is one public address a forward listens on.
type ForwardEntry struct {
	Host string
	Port int
}

func (r *Repository) ListInboundRelays(inboundID int64) ([]InboundRelayView, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	q := r.db.Model(&model.NodeInboundRelay{}).
		Select("node_inbound_relay.*, forward.name AS forward_name, forward.status AS forward_status, forward.remote_addr AS remote_addr, forward.tunnel_id AS tunnel_id, tunnel.name AS tunnel_name, tunnel.type AS tunnel_type").
		Joins("LEFT JOIN forward ON forward.id = node_inbound_relay.forward_id").
		Joins("LEFT JOIN tunnel ON tunnel.id = forward.tunnel_id").
		Order("node_inbound_relay.id ASC")
	if inboundID > 0 {
		q = q.Where("node_inbound_relay.inbound_id = ?", inboundID)
	}
	return listInboundRelayViews(q)
}

// ListInboundRelaysByInboundIDs returns the relay views for the given
// inbound IDs. AUD-14 (2.1.35 audit): inboundList paginates inbounds but
// loaded the whole relay table; fetch only the current page's relays.
func (r *Repository) ListInboundRelaysByInboundIDs(ids []int64) ([]InboundRelayView, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var out []InboundRelayView
	for _, chunk := range chunkInt64IDs(ids) {
		q := r.db.Model(&model.NodeInboundRelay{}).
			Select("node_inbound_relay.*, forward.name AS forward_name, forward.status AS forward_status, forward.remote_addr AS remote_addr, forward.tunnel_id AS tunnel_id, tunnel.name AS tunnel_name, tunnel.type AS tunnel_type").
			Joins("LEFT JOIN forward ON forward.id = node_inbound_relay.forward_id").
			Joins("LEFT JOIN tunnel ON tunnel.id = forward.tunnel_id").
			Order("node_inbound_relay.id ASC").
			Where("node_inbound_relay.inbound_id IN ?", chunk)
		views, err := listInboundRelayViews(q)
		if err != nil {
			return nil, err
		}
		out = append(out, views...)
	}
	return out, nil
}

func listInboundRelayViews(q *gorm.DB) ([]InboundRelayView, error) {
	type row struct {
		model.NodeInboundRelay
		ForwardName   sql.NullString
		ForwardStatus sql.NullInt64
		RemoteAddr    sql.NullString
		TunnelID      sql.NullInt64
		TunnelName    sql.NullString
		TunnelType    sql.NullInt64
	}
	var rows []row
	if err := q.Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]InboundRelayView, 0, len(rows))
	for _, rw := range rows {
		out = append(out, InboundRelayView{
			NodeInboundRelay: rw.NodeInboundRelay,
			ForwardName:      rw.ForwardName.String,
			ForwardStatus:    int(rw.ForwardStatus.Int64),
			RemoteAddr:       rw.RemoteAddr.String,
			TunnelID:         rw.TunnelID.Int64,
			TunnelName:       rw.TunnelName.String,
			TunnelType:       int(rw.TunnelType.Int64),
			ForwardExists:    rw.ForwardName.Valid,
		})
	}
	return out, nil
}

func (r *Repository) GetInboundRelay(id int64) (*model.NodeInboundRelay, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rel model.NodeInboundRelay
	err := r.db.Where("id = ?", id).First(&rel).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &rel, err
}

func (r *Repository) CreateInboundRelay(rel *model.NodeInboundRelay) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Create(rel).Error
}

func (r *Repository) DeleteInboundRelay(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		// Clean up user subscription assignments pointing at this relay.
		if err := tx.Where("relay_id = ?", id).Delete(&model.UserInbound{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.NodeInboundRelay{}).Error
	})
}

// ForwardEntries lists the public host:port pairs of a forward's entry nodes.
func (r *Repository) ForwardEntries(forwardID, tunnelID int64) ([]ForwardEntry, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	joined, _, err := resolveForwardIngress(r.db, forwardID, tunnelID)
	if err != nil {
		return nil, err
	}
	var out []ForwardEntry
	for _, pair := range strings.Split(joined, ",") {
		host, portStr, err := net.SplitHostPort(strings.TrimSpace(pair))
		if err != nil {
			continue
		}
		port, err := strconv.Atoi(portStr)
		if err != nil || port <= 0 {
			continue
		}
		out = append(out, ForwardEntry{Host: host, Port: port})
	}
	return out, nil
}

// ForwardEntriesBatch resolves the public entry addresses for a set of
// forwards in one bounded query per chunk. Relay list rendering uses this
// instead of issuing one ForwardEntries query for every relay row.
func (r *Repository) ForwardEntriesBatch(forwardIDs []int64) (map[int64][]ForwardEntry, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	result := make(map[int64][]ForwardEntry, len(forwardIDs))
	ingress, err := resolveForwardIngressBatch(r.db, forwardIDs)
	if err != nil {
		return nil, err
	}
	for id, value := range ingress {
		entries := make([]ForwardEntry, 0)
		for _, pair := range strings.Split(value.IP, ",") {
			host, portText, splitErr := net.SplitHostPort(strings.TrimSpace(pair))
			if splitErr != nil {
				continue
			}
			port, parseErr := strconv.Atoi(portText)
			if parseErr == nil && port > 0 {
				entries = append(entries, ForwardEntry{Host: host, Port: port})
			}
		}
		result[id] = entries
	}
	return result, nil
}

func (r *Repository) TunnelExitNodeIDs(tunnelID int64) ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var ids []int64
	err := r.db.Model(&model.ChainTunnel{}).
		Where("tunnel_id = ? AND chain_type = ?", tunnelID, "3").
		Pluck("node_id", &ids).Error
	return ids, err
}

func (r *Repository) SetNodeInboundRelayOnly(id int64, relayOnly int) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.NodeInbound{}).Where("id = ?", id).Update("relay_only", relayOnly).Error
}

// SetNodeInboundMuxState moves one inbound into or out of the node's port
// mux: muxPort is the loopback port (0 = not muxed) and acceptProxy is the
// PROXY-protocol switch the Xray render needs while muxed (the mux is the
// relay that sends the header, so the inbound must accept it). The two
// fields are written together so a muxed row is never half-configured.
func (r *Repository) SetNodeInboundMuxState(id int64, muxPort int, acceptProxy int, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.NodeInbound{}).Where("id = ?", id).Updates(map[string]interface{}{
		"mux_port":              muxPort,
		"accept_proxy_protocol": acceptProxy,
		"updated_time":          now,
	}).Error
}

// ---- user inbound permissions ----

func (r *Repository) ListUserInboundIDs(userID int64) ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.UserInbound
	if err := r.db.Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		return nil, err
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.InboundID)
	}
	return ids, nil
}

func (r *Repository) SetUserInbounds(userID int64, inboundIDs []int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserInbound{}).Error; err != nil {
			return err
		}
		for _, inboundID := range inboundIDs {
			row := model.UserInbound{UserID: userID, InboundID: inboundID}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// UserInboundAssignment is a single inbound/relay grant for a user.
// RelayID = 0 means the inbound itself (direct); > 0 means a specific relay.
type UserInboundAssignment struct {
	InboundID int64
	RelayID   int64
}

// ListUserInboundAssignments returns all inbound/relay grants for a user.
func (r *Repository) ListUserInboundAssignments(userID int64) ([]UserInboundAssignment, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.UserInbound
	if err := r.db.Where("user_id = ?", userID).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]UserInboundAssignment, 0, len(rows))
	for _, row := range rows {
		out = append(out, UserInboundAssignment{InboundID: row.InboundID, RelayID: row.RelayID})
	}
	return out, nil
}

// SetUserInboundAssignments replaces all inbound/relay grants for a user.
// Each assignment is validated: inbound must exist; relay must belong to the inbound.
// Assignments pointing at deleted inbounds/relays (orphans from before the
// delete-cascade was added) are silently skipped instead of failing the save.
func (r *Repository) SetUserInboundAssignments(userID int64, assignments []UserInboundAssignment) error {
	_, err := r.SetUserInboundAssignmentsCounted(userID, assignments)
	return err
}

// SetUserInboundAssignmentsCounted is SetUserInboundAssignments plus the
// number of assignments skipped because their relay does not exist or does
// not belong to the inbound (R3X-022: the skip stays silent at the data
// layer by design, but the handler receipt now reports skippedRelays
// instead of claiming an unqualified success).
func (r *Repository) SetUserInboundAssignmentsCounted(userID int64, assignments []UserInboundAssignment) (skippedRelays int, err error) {
	if r == nil || r.db == nil {
		return 0, errors.New("repository not initialized")
	}
	// Validate before touching the DB; drop orphans.
	seen := make(map[UserInboundAssignment]bool, len(assignments))
	valid := make([]UserInboundAssignment, 0, len(assignments))
	for _, a := range assignments {
		if a.InboundID <= 0 || a.RelayID < 0 {
			return 0, errors.New("invalid assignment")
		}
		if seen[a] {
			return 0, errors.New("duplicate assignment")
		}
		seen[a] = true
		var cnt int64
		if err := r.db.Model(&model.NodeInbound{}).Where("id = ?", a.InboundID).Count(&cnt).Error; err != nil {
			return 0, err
		}
		if cnt == 0 {
			continue // orphan: inbound was deleted, skip
		}
		if a.RelayID > 0 {
			var rcnt int64
			// Relays are tunnel forwards bound to the inbound via NodeInboundRelay.
			if err := r.db.Model(&model.NodeInboundRelay{}).Where("id = ? AND inbound_id = ?", a.RelayID, a.InboundID).Count(&rcnt).Error; err != nil {
				return 0, err
			}
			if rcnt == 0 {
				skippedRelays++
				continue // orphan: relay was deleted, skip
			}
		}
		valid = append(valid, a)
	}
	err = r.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserInbound{}).Error; err != nil {
			return err
		}
		for _, a := range valid {
			row := model.UserInbound{UserID: userID, InboundID: a.InboundID, RelayID: a.RelayID}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return skippedRelays, nil
}
