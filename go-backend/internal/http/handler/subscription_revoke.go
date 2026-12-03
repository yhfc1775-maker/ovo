// P2-1: a disabled/expired user who was assigned a whole subscription
// could strip "?user=<id>&sig=..." from their personal link and fetch
// nodes with the bare subscription token, because the bare-token branch
// of openSubscription has no user identity to check (the token itself
// is the credential, shared by everyone assigned the subscription).
// The B1-2026-F1 fix only closed the ?user=/scoped branches.
//
// Fix (user-chosen option (b)): when a user loses access, revoke the
// bare credential itself — pause their subscription assignments and
// rotate each assigned subscription's token (via the revocation
// variant rotateSubscriptionCredentialsForRevocation, which also
// rotates the share UUID/password and pushes the kernels, so
// already-imported configs stop working too — and, unlike a manual
// reset, is NOT refused when the subscription touches an
// undecryptable inbound row: R5-P2-4, the old token dies immediately
// and the push parks at -1 for the sync loop to retry after the bad
// row is repaired). The old token dies immediately, including copies
// the user made before being disabled. Shared-subscription cost, as
// accepted: co-tenants' old links die as well; they fetch the new token
// from "我的订阅". Re-enabling the user unpauses the assignments and
// they fetch the (rotated) token from "我的订阅" — no admin action.
//
// Entry points: admin userUpdate (status/expiry transition), the
// minutely disableExpiredUsers job (expiry by passage of time),
// userDelete (same hole for a deleted user), and the minutely retry
// sweep below (rotation failures, plus users disabled before this fix
// whose assignments were never paused).
package handler

import (
	"fmt"
	"log"

	"go-backend/internal/store/model"
)

// userSubscriptionAccessActive is the Status+expiry gate for
// subscription access at nowMs — the same gate the openSubscription
// ?user=/scoped branches enforce (B1-2026-F1).
func userSubscriptionAccessActive(u *model.User, nowMs int64) bool {
	if u == nil || u.Status != 1 {
		return false
	}
	return !(u.ExpTime > 0 && u.ExpTime <= nowMs)
}

func subscriptionDisplayName(s *model.Subscription) string {
	if s == nil {
		return "订阅"
	}
	if s.Name != "" {
		return "「" + s.Name + "」"
	}
	return fmt.Sprintf("订阅 ID %d", s.ID)
}

// rotateSubscriptionTokenForRevocation rotates one subscription's token
// (+ share UUID/password, pushed to the kernels) because a user who
// held its bare token lost access. A tombstoned subscription is already
// 404 and needs no rotation. Returns (rotated, displayName).
//
// A kernel-push failure does NOT un-rotate: the new token is already
// persisted, so the old token is dead on the panel, and AppliedActive
// -1 makes the sync loop retry the push. The push failure is only
// logged. A persistence failure leaves the assignment's rotation stamp
// at 0, so the minutely sweep retries it. A subscription touching an
// undecryptable inbound row is likewise NOT a failure (R5-P2-4): the
// revocation rotation bypasses the manual-reset decrypt precheck, the
// token still rotates, and the push parks at -1 for the sync loop to
// retry after the bad row is repaired.
func (h *Handler) rotateSubscriptionTokenForRevocation(subID int64, nowMs int64) (rotated bool, display string) {
	s, err := h.repo.GetSubscription(subID)
	if err != nil {
		log.Printf("p2-1 subscription revoke: load subscription failed subscription_id=%d err=%v", subID, err)
		return false, fmt.Sprintf("订阅 ID %d", subID)
	}
	if s == nil {
		return false, fmt.Sprintf("订阅 ID %d", subID)
	}
	display = subscriptionDisplayName(s)
	if s.PendingDelete == 1 {
		// Link already 404; mark the paused rows rotated so the sweep
		// stops retrying this subscription.
		_ = h.repo.MarkSubscriptionTokenRotated(subID, nowMs)
		return true, display
	}
	_, applyErr, err := h.rotateSubscriptionCredentialsForRevocation(s)
	if err != nil {
		log.Printf("p2-1 subscription revoke: rotate failed subscription_id=%d name=%q err=%v", subID, s.Name, err)
		return false, display
	}
	if applyErr != nil {
		log.Printf("p2-1 subscription revoke: token rotated but kernel push failed subscription_id=%d name=%q err=%v (sync loop will retry)", subID, s.Name, applyErr)
	}
	if markErr := h.repo.MarkSubscriptionTokenRotated(subID, nowMs); markErr != nil {
		log.Printf("p2-1 subscription revoke: mark rotated failed subscription_id=%d err=%v", subID, markErr)
	}
	return true, display
}

// revokeUserSubscriptionAccess pauses a user's subscription assignments
// and rotates each assigned subscription's token, so a bare token the
// user copied before being disabled/expired stops working (P2-1). It
// returns the display names of the subscriptions whose token was
// rotated and those whose rotation failed. A failed rotation keeps its
// assignment paused with stamp 0, so the minutely sweep retries it;
// a pause failure is likewise picked up by the sweep's never-paused
// branch.
func (h *Handler) revokeUserSubscriptionAccess(userID int64, nowMs int64) (rotated, failed []string) {
	subIDs, err := h.repo.PauseUserSubscriptions(userID)
	if err != nil {
		log.Printf("p2-1 subscription revoke: pause assignments failed user_id=%d err=%v", userID, err)
		return nil, nil
	}
	// Also rotate assignments that were already paused with rotation
	// still pending (created while the user was already inactive, or
	// a previous rotation failed) — pausing alone does not kill a
	// bare token the user may already hold.
	if pending, err := h.repo.ListPausedUnrotatedSubscriptionIDs(userID); err != nil {
		log.Printf("p2-1 subscription revoke: list pending rotations failed user_id=%d err=%v", userID, err)
	} else {
		seen := make(map[int64]bool, len(subIDs))
		for _, id := range subIDs {
			seen[id] = true
		}
		for _, id := range pending {
			if !seen[id] {
				seen[id] = true
				subIDs = append(subIDs, id)
			}
		}
	}
	for _, subID := range subIDs {
		ok, display := h.rotateSubscriptionTokenForRevocation(subID, nowMs)
		if ok {
			rotated = append(rotated, display)
			log.Printf("p2-1 subscription revoke: user_id=%d rotated subscription %s (old bare token invalidated)", userID, display)
		} else {
			failed = append(failed, display)
		}
	}
	return rotated, failed
}

// restoreUserSubscriptionAccess unpauses a user's suspended assignments
// (re-enable path, P2-1). The token is already the rotated one, so the
// user fetches the new link from "我的订阅" with no admin action.
func (h *Handler) restoreUserSubscriptionAccess(userID int64) error {
	if err := h.repo.UnpauseUserSubscriptions(userID); err != nil {
		log.Printf("p2-1 subscription restore: unpause failed user_id=%d err=%v", userID, err)
		return err
	}
	log.Printf("p2-1 subscription restore: user_id=%d assignments unpaused (fetch the new token from 我的订阅)", userID)
	return nil
}

// revokeDeletedUserSubscriptionAccess rotates the subscriptions a
// deleted user was assigned, so a bare token they copied does not keep
// working after deletion (P2-1 family: deletion removes the assignment
// rows, so there is nothing to pause — only the token rotation closes
// the copied-link hole). A rotation failure here has no retry carrier
// (the user row is gone); it is logged loudly and the caller surfaces
// it to the admin.
func (h *Handler) revokeDeletedUserSubscriptionAccess(userID int64, subIDs []int64, nowMs int64) (rotated, failed []string) {
	for _, subID := range subIDs {
		ok, display := h.rotateSubscriptionTokenForRevocation(subID, nowMs)
		if ok {
			rotated = append(rotated, display)
			log.Printf("p2-1 subscription revoke: deleted user_id=%d rotated subscription %s (old bare token invalidated)", userID, display)
		} else {
			failed = append(failed, display)
		}
	}
	return rotated, failed
}

// retryPendingSubscriptionTokenRotations rotates the bare tokens owed
// to inactive users (P2-1): assignments paused with rotation still
// pending, plus assignments of inactive users that were never paused
// (users disabled before this fix, or a missed transition). Runs every
// minute from the reset/expiry job; each subscription is rotated at
// most once per pause episode (the stamp marks it done).
func (h *Handler) retryPendingSubscriptionTokenRotations(nowMs int64) {
	pairs, err := h.repo.ListPendingSubscriptionTokenRotations(nowMs)
	if err != nil {
		log.Printf("p2-1 subscription revoke sweep: list pending failed err=%v", err)
		return
	}
	if len(pairs) == 0 {
		return
	}
	subIDs := make([]int64, 0, len(pairs))
	seenSub := make(map[int64]bool, len(pairs))
	userIDs := make(map[int64]bool, len(pairs))
	for _, p := range pairs {
		if !seenSub[p.SubscriptionID] {
			seenSub[p.SubscriptionID] = true
			subIDs = append(subIDs, p.SubscriptionID)
		}
		userIDs[p.UserID] = true
	}
	// Pause first: rows that were never paused become paused (stamp 0).
	for userID := range userIDs {
		if _, err := h.repo.PauseUserSubscriptions(userID); err != nil {
			log.Printf("p2-1 subscription revoke sweep: pause failed user_id=%d err=%v", userID, err)
		}
	}
	for _, subID := range subIDs {
		ok, display := h.rotateSubscriptionTokenForRevocation(subID, nowMs)
		if ok {
			log.Printf("p2-1 subscription revoke sweep: rotated subscription %s (inactive user bare token invalidated)", display)
		}
	}
}
