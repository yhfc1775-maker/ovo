package repo

import (
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// P2-5（2.1.39 终审重审）：请求级幂等 completed 回执落库。
//
// idemStore 此前只是进程内 map + sync.Mutex：面板进程在 10 分钟
// 窗口内重启后，客户端拿同一 Idempotency-Key 重试会重新执行——
// 创建类多建一条（转发/节点/订阅），轮换类（inbound:regenerate、
// subscription:reset、inbound-sub-info:reset）二次轮换、让首轮刚
// 发出去的凭据立即作废。本表持久化 completed 回执，in-flight
// 占位仍放内存（handler/idempotency.go）；新进程起 handler 时
// 内存为空，idemBegin 先查本表，未过期即回放、不再执行。
//
// 键：(user_id, scope, method, path, idem_key)——与内存缓存键
// idemCacheKey 同口径（scope 显式动作 + method+path 双保险）。
// Body 是首次成功回执的完整 JSON 信封原文；Expires 是回执过期
// 时刻（unix 毫秒，TTL 10 分钟，与内存 completed 的 expires 同值）。
// 过期行两处清理：查时命中过期行即删（GetIdempotencyReceipt），
// 维护轮每小时全局清扫（DeleteExpiredIdempotencyReceipts，经
// handler sweepEventStates）；备份不含本表（运行时簿记，见
// backup_f004_test.go 的 excluded 登记：随备份恢复会复活已过期的
// 回执、错误回放旧结果或拦住合法重试）。

// IdempotencyReceipt 登记一行已完成的幂等回执。
type IdempotencyReceipt struct {
	UserID  int64  `gorm:"primaryKey;column:user_id"`
	Scope   string `gorm:"primaryKey;column:scope;type:varchar(64)"`
	Method  string `gorm:"primaryKey;column:method;type:varchar(16)"`
	Path    string `gorm:"primaryKey;column:path;type:varchar(255)"`
	Key     string `gorm:"primaryKey;column:idem_key;type:text"`
	Body    string `gorm:"column:body;type:text;not null"`
	Expires int64  `gorm:"column:expires_at;not null"`
}

func (IdempotencyReceipt) TableName() string { return "idempotency_receipt" }

// GetIdempotencyReceipt 按（用户, scope, method, path, 键）取回执：
// 无行返回 (nil, nil)；行已过期时顺带删除并返回 (nil, nil)，调用
// 方按“无回执”重新执行。DB 错误原样返回，调用方按无回执处理
// （只影响本次进程内去重，不阻塞请求本身）。
func (r *Repository) GetIdempotencyReceipt(userID int64, scope, method, path, key string, nowMs int64) (*IdempotencyReceipt, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rec IdempotencyReceipt
	err := r.db.Where("user_id = ? AND scope = ? AND method = ? AND path = ? AND idem_key = ?",
		userID, scope, method, path, key).First(&rec).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if rec.Expires <= nowMs {
		// 过期行不再是回放判据：删掉，调用方重新执行。
		_ = r.db.Where("user_id = ? AND scope = ? AND method = ? AND path = ? AND idem_key = ?",
			userID, scope, method, path, key).Delete(&IdempotencyReceipt{}).Error
		return nil, nil
	}
	return &rec, nil
}

// PutIdempotencyReceipt 写（或刷新）一行 completed 回执：同键已
// 有行时以新 body/expires 覆盖（同一键在窗口内只可能有一份首次
// 成功结果；覆盖分支只发生在旧行尚未过期又被再次 finish 的极窄
// 窗口，语义仍是“首次成功结果”）。
func (r *Repository) PutIdempotencyReceipt(rec *IdempotencyReceipt) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	if rec == nil {
		return errors.New("nil idempotency receipt")
	}
	return r.db.Clauses(clause.OnConflict{
		Columns: []clause.Column{
			{Name: "user_id"}, {Name: "scope"}, {Name: "method"}, {Name: "path"}, {Name: "idem_key"},
		},
		DoUpdates: clause.AssignmentColumns([]string{"body", "expires_at"}),
	}).Create(rec).Error
}

// DeleteExpiredIdempotencyReceipts 删除 expires_at 不晚于 nowMs 的
// 全部回执行（维护轮全局过期清扫点；判据与 Get 的查时清理同一
// 口径）。返回删除行数。
func (r *Repository) DeleteExpiredIdempotencyReceipts(nowMs int64) (int64, error) {
	if r == nil || r.db == nil {
		return 0, errors.New("repository not initialized")
	}
	res := r.db.Where("expires_at <= ?", nowMs).Delete(&IdempotencyReceipt{})
	if res.Error != nil {
		return 0, res.Error
	}
	return res.RowsAffected, nil
}
