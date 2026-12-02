package repo

import (
	"errors"
	"fmt"
	"sort"
	"time"

	"go-backend/internal/store/model"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ListUserSubscriptionIDs returns the subscription IDs assigned to a user
// (1.0.12: 按订阅分配）.
func (r *Repository) ListUserSubscriptionIDs(userID int64) ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.UserSubscription
	if err := r.db.Where("user_id = ?", userID).Order("subscription_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.SubscriptionID)
	}
	return out, nil
}

// SetUserSubscriptions replaces all subscription assignments for a user.
// IDs are deduplicated and non-positive values dropped. Recheck and lock
// parents in the write transaction; the handler's earlier reads can go stale.
func (r *Repository) SetUserSubscriptions(userID int64, ids []int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	seen := make(map[int64]bool, len(ids))
	clean := make([]int64, 0, len(ids))
	for _, id := range ids {
		if id <= 0 || seen[id] {
			continue
		}
		seen[id] = true
		clean = append(clean, id)
	}
	sort.Slice(clean, func(i, j int) bool { return clean[i] < clean[j] })
	return r.db.Transaction(func(tx *gorm.DB) error {
		var user model.User
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "status", "exp_time").Where("id = ?", userID).First(&user).Error; err != nil {
			return err
		}
		// P2-1: an assignment created for a user who is already
		// disabled/expired starts paused — they cannot fetch the
		// token from "我的订阅" anyway, and the pause keeps the
		// "paused ⟺ user inactive" invariant the rotation sweep
		// relies on. The rotation stamp starts at 0 (rotation owed):
		// the user may already hold this subscription's bare token
		// from an earlier assignment or out-of-band, so the sweep
		// (or the next disable transition) rotates it once rather
		// than assuming it was never held.
		now := time.Now().UnixMilli()
		paused := 0
		rotatedAt := int64(0)
		if user.Status != 1 || (user.ExpTime > 0 && user.ExpTime <= now) {
			paused = 1
		}
		for _, chunk := range chunkInt64IDs(clean) {
			var parents []model.Subscription
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id", "pending_delete").
				Where("id IN ?", chunk).Order("id ASC").Find(&parents).Error; err != nil {
				return err
			}
			if len(parents) != len(chunk) {
				return gorm.ErrRecordNotFound
			}
			for _, parent := range parents {
				if parent.PendingDelete == 1 {
					return fmt.Errorf("subscription %d is pending deletion", parent.ID)
				}
			}
		}
		if err := tx.Where("user_id = ?", userID).Delete(&model.UserSubscription{}).Error; err != nil {
			return err
		}
		for _, id := range clean {
			row := model.UserSubscription{UserID: userID, SubscriptionID: id, CreatedTime: now, Paused: paused, TokenRotatedAt: rotatedAt}
			if err := tx.Create(&row).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ListUserSubscriptions returns the subscriptions assigned to a user,
// ordered the same way as ListSubscriptions (inx, id).
func (r *Repository) ListUserSubscriptions(userID int64) ([]model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	ids, err := r.ListUserSubscriptionIDs(userID)
	if err != nil {
		return nil, err
	}
	if len(ids) == 0 {
		return []model.Subscription{}, nil
	}
	// K8/X01-001：单用户的订阅分配数无上界，整体回灌单个 IN ? 会
	// 越 SQL 变量上限（SQLite 32766 / PG 65535）；分块查后按
	// (inx, id) 在内存重排，保持与原单查 Order 的全局序一致。
	out := []model.Subscription{}
	for _, chunk := range chunkInt64IDs(ids) {
		var part []model.Subscription
		if err := r.db.Where("id IN ?", chunk).Find(&part).Error; err != nil {
			return nil, err
		}
		out = append(out, part...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Inx != out[j].Inx {
			return out[i].Inx < out[j].Inx
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// DeleteUserSubscriptionsBySubscription removes all assignments pointing at
// a subscription (called when the subscription is deleted).
func (r *Repository) DeleteUserSubscriptionsBySubscription(subscriptionID int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Where("subscription_id = ?", subscriptionID).Delete(&model.UserSubscription{}).Error
}

// --- P2-1: 停用/过期用户时暂停其订阅分配并轮换订阅 token --------------

// ListUnpausedUserSubscriptionIDs returns the subscription IDs assigned
// to a user whose assignment is not paused (P2-1). Unlike
// ListUserSubscriptionIDs it hides assignments suspended while the user
// is disabled/expired, so a paused user cannot be handed the bare token
// through inboundSubInfo or any other assignment-gated read.
func (r *Repository) ListUnpausedUserSubscriptionIDs(userID int64) ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.UserSubscription
	if err := r.db.Where("user_id = ? AND paused = 0", userID).Order("subscription_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.SubscriptionID)
	}
	return out, nil
}

// ListActiveUserSubscriptions returns the subscriptions assigned to a
// user with the assignment not paused (P2-1): the "我的订阅" view. A
// paused assignment is invisible here, so a disabled/expired user who
// still holds a session sees no usable link. Ordered like
// ListUserSubscriptions (inx, id). Implemented as a join (no IN list),
// so the in-list sentinel registry needs no new entry.
func (r *Repository) ListActiveUserSubscriptions(userID int64) ([]model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var out []model.Subscription
	if err := r.db.Joins("JOIN user_subscription ON user_subscription.subscription_id = subscription.id").
		Where("user_subscription.user_id = ? AND user_subscription.paused = 0", userID).
		Order("subscription.inx ASC, subscription.id ASC").Find(&out).Error; err != nil {
		return nil, err
	}
	if out == nil {
		out = []model.Subscription{}
	}
	return out, nil
}

// ListPausedUnrotatedSubscriptionIDs returns the subscription IDs
// whose assignment to a user is paused with rotation still pending
// (stamp 0, P2-1): e.g. the assignment was created while the user was
// already inactive, or a previous rotation failed.
func (r *Repository) ListPausedUnrotatedSubscriptionIDs(userID int64) ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.UserSubscription
	if err := r.db.Where("user_id = ? AND paused = 1 AND token_rotated_at = 0", userID).Order("subscription_id ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.SubscriptionID)
	}
	return out, nil
}

// PauseUserSubscriptions suspends all of a user's currently active
// subscription assignments and arms their token rotation (stamp 0).
// Already-paused rows keep their stamp: re-pausing must not re-arm an
// already-rotated assignment, or the retry sweep would rotate the
// shared token again on every tick. Returns the subscription IDs whose
// assignment transitioned to paused.
func (r *Repository) PauseUserSubscriptions(userID int64) ([]int64, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.UserSubscription
	if err := r.db.Where("user_id = ? AND paused = 0", userID).Find(&rows).Error; err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return []int64{}, nil
	}
	if err := r.db.Model(&model.UserSubscription{}).
		Where("user_id = ? AND paused = 0", userID).
		Updates(map[string]interface{}{"paused": 1, "token_rotated_at": 0}).Error; err != nil {
		return nil, err
	}
	out := make([]int64, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.SubscriptionID)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// UnpauseUserSubscriptions restores a user's suspended assignments
// (re-enable path, P2-1) and disarms their rotation stamp, so a later
// pause episode re-arms rotation from scratch.
func (r *Repository) UnpauseUserSubscriptions(userID int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.UserSubscription{}).
		Where("user_id = ? AND paused = 1", userID).
		Updates(map[string]interface{}{"paused": 0, "token_rotated_at": 0}).Error
}

// MarkSubscriptionTokenRotated records that a subscription's token was
// rotated for every paused assignment pointing at it, so the retry
// sweep does not rotate it again.
func (r *Repository) MarkSubscriptionTokenRotated(subscriptionID int64, now int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.UserSubscription{}).
		Where("subscription_id = ? AND paused = 1", subscriptionID).
		Update("token_rotated_at", now).Error
}

// PendingSubscriptionRotation is one (user, subscription) pair whose
// bare token must be rotated because the user is inactive: either the
// assignment is paused with rotation still pending (stamp 0), or it
// was never paused at all (e.g. the user was disabled before P2-1, or
// a transition was missed) — the sweep pauses it first.
type PendingSubscriptionRotation struct {
	UserID         int64
	SubscriptionID int64
}

// ListPendingSubscriptionTokenRotations returns the pairs the minutely
// expiry sweep must rotate for (P2-1). Only non-admin users count:
// admins are never disabled by the expiry job and hold admin access
// anyway. No IN list is used (scalar queries only), so the in-list
// sentinel registry needs no new entry.
func (r *Repository) ListPendingSubscriptionTokenRotations(nowMs int64) ([]PendingSubscriptionRotation, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var inactiveIDs []int64
	if err := r.db.Model(&model.User{}).
		Where("role_id != 0 AND (status != 1 OR (exp_time > 0 AND exp_time <= ?))", nowMs).
		Pluck("id", &inactiveIDs).Error; err != nil {
		return nil, err
	}
	if len(inactiveIDs) == 0 {
		return []PendingSubscriptionRotation{}, nil
	}
	inactive := make(map[int64]bool, len(inactiveIDs))
	for _, id := range inactiveIDs {
		inactive[id] = true
	}
	// Rows whose rotation is still pending (paused, stamp 0) — only
	// those belonging to inactive users are owed a rotation.
	var pending []model.UserSubscription
	if err := r.db.Where("paused = 1 AND token_rotated_at = 0").Find(&pending).Error; err != nil {
		return nil, err
	}
	out := make([]PendingSubscriptionRotation, 0, len(pending))
	seen := make(map[int64]map[int64]bool)
	add := func(userID, subID int64) {
		if !inactive[userID] {
			return
		}
		if seen[userID] == nil {
			seen[userID] = make(map[int64]bool)
		}
		if seen[userID][subID] {
			return
		}
		seen[userID][subID] = true
		out = append(out, PendingSubscriptionRotation{UserID: userID, SubscriptionID: subID})
	}
	for _, row := range pending {
		add(row.UserID, row.SubscriptionID)
	}
	// Assignments of inactive users that were never paused (pre-P2-1
	// disabled users, missed transitions): owed a rotation too.
	for _, userID := range inactiveIDs {
		var rows []model.UserSubscription
		if err := r.db.Where("user_id = ? AND paused = 0", userID).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			add(row.UserID, row.SubscriptionID)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].SubscriptionID != out[j].SubscriptionID {
			return out[i].SubscriptionID < out[j].SubscriptionID
		}
		return out[i].UserID < out[j].UserID
	})
	return out, nil
}

// --- B4/F-058 + F-136: 订阅删除的墓碑与原子完成 -------------------------

// MarkSubscriptionPendingDelete marks a subscription for deletion and
// disables it immediately (link stops working, credentials leave the
// rendered payload). The row is hard-deleted only after the credential
// removal push succeeds (see DeleteSubscriptionWithAssignments).
func (r *Repository) MarkSubscriptionPendingDelete(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Model(&model.Subscription{}).Where("id = ?", id).
		Updates(map[string]interface{}{"pending_delete": 1, "enabled": 0}).Error
}

// ListPendingDeleteSubscriptions returns subscriptions waiting for their
// deletion push to complete.
func (r *Repository) ListPendingDeleteSubscriptions() ([]model.Subscription, error) {
	if r == nil || r.db == nil {
		return nil, errors.New("repository not initialized")
	}
	var rows []model.Subscription
	err := r.db.Where("pending_delete = ?", 1).Order("id ASC").Find(&rows).Error
	return rows, err
}

// DeleteSubscriptionWithAssignments hard-deletes a subscription together
// with its traffic counters and user assignments in ONE transaction
// (F-136: the previous two-step handler flow could strand assignments
// when the second call failed).
func (r *Repository) DeleteSubscriptionWithAssignments(id int64) error {
	if r == nil || r.db == nil {
		return errors.New("repository not initialized")
	}
	return r.db.Transaction(func(tx *gorm.DB) error {
		// Lock before cleaning children, or a concurrent assignment can
		// arrive between child cleanup and the final parent deletion on PG.
		var parents []model.Subscription
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").Where("id = ?", id).Find(&parents).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&model.SubscriptionCounter{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&model.SubscriptionTraffic{}).Error; err != nil {
			return err
		}
		if err := tx.Where("subscription_id = ?", id).Delete(&model.UserSubscription{}).Error; err != nil {
			return err
		}
		return tx.Where("id = ?", id).Delete(&model.Subscription{}).Error
	})
}
