package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/auth"
	"go-backend/internal/http/middleware"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// P2-1: a disabled/expired user assigned a whole subscription could
// strip "?user=<id>&sig=..." from their personal link and fetch nodes
// with the bare subscription token. Fix (option (b)): losing access
// pauses the user's subscription assignments and rotates each assigned
// subscription's token, so the copied bare token dies immediately.
// Re-enabling unpauses the assignments; the user fetches the rotated
// token from "我的订阅".

func p21SeedUser(t *testing.T, r *repo.Repository, id int64, status int, expTime int64, subIDs []int64) {
	t.Helper()
	now := time.Now().UnixMilli()
	if err := r.DB().Exec(`INSERT INTO user(id, user, pwd, role_id, exp_time, flow, in_flow, out_flow, flow_reset_time, num, created_time, updated_time, status) VALUES(?, ?, 'pwd', 1, ?, 99999, 0, 0, 1, 99999, ?, ?, ?)`,
		id, fmt.Sprintf("p21-user-%d", id), expTime, now, now, status).Error; err != nil {
		t.Fatalf("seed user %d: %v", id, err)
	}
	if len(subIDs) > 0 {
		if err := r.SetUserSubscriptions(id, subIDs); err != nil {
			t.Fatalf("seed subscription assignment user %d: %v", id, err)
		}
	}
}

func p21SubToken(t *testing.T, r *repo.Repository, subID int64) string {
	t.Helper()
	s, err := r.GetSubscription(subID)
	if err != nil || s == nil {
		t.Fatalf("reload subscription %d: %v", subID, err)
	}
	return s.Token
}

func p21Assignment(t *testing.T, r *repo.Repository, userID, subID int64) (paused int, rotatedAt int64) {
	t.Helper()
	var p int
	var ra int64
	if err := r.DB().Raw(`SELECT paused, token_rotated_at FROM user_subscription WHERE user_id = ? AND subscription_id = ?`, userID, subID).Row().Scan(&p, &ra); err != nil {
		t.Fatalf("read assignment user=%d sub=%d: %v", userID, subID, err)
	}
	return p, ra
}

func p21CallUserUpdate(t *testing.T, h *Handler, payload map[string]interface{}) (int, string) {
	t.Helper()
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal userUpdate payload: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/user/update", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	h.userUpdate(rec, req)
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode userUpdate response: %v body=%s", err, rec.Body.String())
	}
	return env.Code, rec.Body.String()
}

func p21MineSubscriptions(t *testing.T, h *Handler, userID int64) []userSubscriptionMineView {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/user/subscription/mine", strings.NewReader(`{}`))
	req = req.WithContext(context.WithValue(req.Context(), middleware.ClaimsContextKey,
		auth.Claims{Sub: fmt.Sprintf("%d", userID), User: fmt.Sprintf("p21-user-%d", userID), RoleID: 1}))
	rec := httptest.NewRecorder()
	h.userSubscriptionMine(rec, req)
	var env struct {
		Code int `json:"code"`
		Data struct {
			Subscriptions []userSubscriptionMineView `json:"subscriptions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode mine response: %v body=%s", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("mine must succeed, got code=%d body=%s", env.Code, rec.Body.String())
	}
	return env.Data.Subscriptions
}

// Admin disable via userUpdate must kill the copied bare token: the old
// token 404s, the rotated token serves nodes (also to a co-tenant), the
// disabled user's assignment is paused and hidden from "我的订阅", and
// a repeated disable does not rotate again.
func TestP21DisableRotatesBareToken(t *testing.T) {
	h, r, _ := subFixture(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "p21-disable", Kind: model.SubscriptionShare, Token: strings.Repeat("d", 32),
		UUID: "uuid-p21d", Password: "pw-p21d", Enabled: 1, SourceAll: 1,
	})
	now := time.Now().UnixMilli()
	farFuture := now + 365*86400000
	p21SeedUser(t, r, 21, 1, farFuture, []int64{sub.ID})
	p21SeedUser(t, r, 22, 1, farFuture, []int64{sub.ID}) // co-tenant
	oldToken := sub.Token

	if code, body := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("control bare token must serve nodes: code=%d body=%s", code, body)
	}

	if code, body := p21CallUserUpdate(t, h, map[string]interface{}{"id": 21, "user": "p21-user-21", "status": 0}); code != 0 {
		t.Fatalf("userUpdate disable failed: code=%d body=%s", code, body)
	}
	if paused, stamp := p21Assignment(t, r, 21, sub.ID); paused != 1 || stamp <= 0 {
		t.Fatalf("disabled user assignment must be paused with rotation stamp, got paused=%d stamp=%d", paused, stamp)
	}
	if paused, _ := p21Assignment(t, r, 22, sub.ID); paused != 0 {
		t.Fatalf("co-tenant assignment must stay active, got paused=%d", paused)
	}
	newToken := p21SubToken(t, r, sub.ID)
	if newToken == oldToken {
		t.Fatalf("disable must rotate the subscription token")
	}
	// Old bare token (the copy the disabled user holds) is dead.
	if code, _ := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old bare token must 404 after disable, got %d", code)
	}
	// New token serves nodes — including to the co-tenant, who fetches
	// it from "我的订阅".
	if code, body := fetchSub(t, h, newToken, "clash-verge/1.0"); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("rotated token must serve nodes: code=%d body=%s", code, body)
	}
	// The disabled user sees no usable link and cannot be handed the
	// bare token through the legacy info endpoint either.
	if subs := p21MineSubscriptions(t, h, 21); len(subs) != 0 {
		t.Fatalf("disabled user mine must be empty, got %+v", subs)
	}
	allowed, err := h.canReadDefaultSubscription(21, sub)
	if err != nil || allowed {
		t.Fatalf("paused user must not read the bare token via inboundSubInfo, allowed=%v err=%v", allowed, err)
	}
	if subs := p21MineSubscriptions(t, h, 22); len(subs) != 1 || !strings.Contains(subs[0].Path, newToken) {
		t.Fatalf("co-tenant mine must show the rotated token, got %+v", subs)
	}

	// A repeated disable must not rotate again (no churn for co-tenants).
	if code, _ := p21CallUserUpdate(t, h, map[string]interface{}{"id": 21, "user": "p21-user-21", "status": 0}); code != 0 {
		t.Fatalf("repeat disable failed: code=%d", code)
	}
	if got := p21SubToken(t, r, sub.ID); got != newToken {
		t.Fatalf("repeat disable must not rotate again, got token %q want %q", got, newToken)
	}

	// Re-enable: assignment restored, user fetches the rotated token
	// from "我的订阅" with no admin action, and it works.
	if code, body := p21CallUserUpdate(t, h, map[string]interface{}{"id": 21, "user": "p21-user-21", "status": 1}); code != 0 {
		t.Fatalf("userUpdate re-enable failed: code=%d body=%s", code, body)
	}
	if paused, _ := p21Assignment(t, r, 21, sub.ID); paused != 0 {
		t.Fatalf("re-enabled user assignment must be unpaused, got paused=%d", paused)
	}
	subs := p21MineSubscriptions(t, h, 21)
	if len(subs) != 1 || !strings.Contains(subs[0].Path, newToken) {
		t.Fatalf("re-enabled user mine must show the rotated token, got %+v", subs)
	}
	if code, body := fetchSub(t, h, newToken, "clash-verge/1.0"); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("rotated token must still serve nodes after re-enable: code=%d body=%s", code, body)
	}
}

// Expiry by passage of time: the minutely disableExpiredUsers job must
// rotate the bare token just like an admin disable, and the expired
// user's personal link stays blocked (B1) while the new token works.
func TestP21ExpiryRotatesBareToken(t *testing.T) {
	h, r, _ := subFixture(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "p21-expiry", Kind: model.SubscriptionShare, Token: strings.Repeat("e", 32),
		UUID: "uuid-p21e", Password: "pw-p21e", Enabled: 1, SourceAll: 1,
	})
	now := time.Now().UnixMilli()
	p21SeedUser(t, r, 23, 1, now-3600*1000, []int64{sub.ID}) // already expired
	p21SeedUser(t, r, 24, 1, now+365*86400000, []int64{sub.ID})
	oldToken := sub.Token

	if code, body := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("control bare token must serve nodes: code=%d body=%s", code, body)
	}
	h.disableExpiredUsers(now)
	u, err := r.GetUserByID(23)
	if err != nil || u == nil || u.Status != 0 {
		t.Fatalf("expiry job must disable the expired user, got %+v err=%v", u, err)
	}
	if paused, stamp := p21Assignment(t, r, 23, sub.ID); paused != 1 || stamp <= 0 {
		t.Fatalf("expired user assignment must be paused with rotation stamp, got paused=%d stamp=%d", paused, stamp)
	}
	newToken := p21SubToken(t, r, sub.ID)
	if newToken == oldToken {
		t.Fatalf("expiry must rotate the subscription token")
	}
	if code, _ := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old bare token must 404 after expiry, got %d", code)
	}
	if code, body := fetchSub(t, h, newToken, "clash-verge/1.0"); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("rotated token must serve nodes: code=%d body=%s", code, body)
	}
	// The co-tenant is untouched and the job is idempotent: a second
	// tick must not rotate again.
	if paused, _ := p21Assignment(t, r, 24, sub.ID); paused != 0 {
		t.Fatalf("co-tenant assignment must stay active, got paused=%d", paused)
	}
	h.disableExpiredUsers(now)
	if got := p21SubToken(t, r, sub.ID); got != newToken {
		t.Fatalf("second expiry tick must not rotate again, got %q want %q", got, newToken)
	}
}

// The minutely retry sweep must close the two gaps a synchronous
// rotation can leave: a paused assignment whose rotation failed
// (stamp 0), and an assignment of an already-inactive user that was
// never paused (disabled before this fix).
func TestP21RetrySweepRotatesPendingAndStale(t *testing.T) {
	h, r, _ := subFixture(t)
	subA := createShareSub(t, r, &model.Subscription{
		Name: "p21-sweep-a", Kind: model.SubscriptionShare, Token: strings.Repeat("a", 32),
		UUID: "uuid-p21a", Password: "pw-p21a", Enabled: 1, SourceAll: 1,
	})
	subB := createShareSub(t, r, &model.Subscription{
		Name: "p21-sweep-b", Kind: model.SubscriptionShare, Token: strings.Repeat("b", 32),
		UUID: "uuid-p21b", Password: "pw-p21b", Enabled: 1, SourceAll: 1,
	})
	now := time.Now().UnixMilli()
	farFuture := now + 365*86400000
	// User 25: paused with rotation pending (stamp 0) — a failed rotation.
	p21SeedUser(t, r, 25, 0, farFuture, []int64{subA.ID})
	if err := r.DB().Exec(`UPDATE user_subscription SET paused = 1, token_rotated_at = 0 WHERE user_id = ? AND subscription_id = ?`, 25, subA.ID).Error; err != nil {
		t.Fatalf("seed pending rotation: %v", err)
	}
	// User 26: disabled before this fix — assignment never paused.
	// Insert the row directly: SetUserSubscriptions would already
	// pause an inactive user's assignment (new P2-1 behaviour), so
	// only a raw pre-fix row reproduces the stale state.
	p21SeedUser(t, r, 26, 0, farFuture, nil)
	if err := r.DB().Exec(`INSERT INTO user_subscription(user_id, subscription_id, created_time, paused, token_rotated_at) VALUES(?, ?, ?, 0, 0)`, 26, subB.ID, now).Error; err != nil {
		t.Fatalf("seed stale never-paused assignment: %v", err)
	}
	oldA, oldB := subA.Token, subB.Token

	h.retryPendingSubscriptionTokenRotations(now)
	if got := p21SubToken(t, r, subA.ID); got == oldA {
		t.Fatalf("sweep must rotate the pending subscription token")
	}
	if got := p21SubToken(t, r, subB.ID); got == oldB {
		t.Fatalf("sweep must rotate the never-paused stale subscription token")
	}
	if paused, stamp := p21Assignment(t, r, 25, subA.ID); paused != 1 || stamp <= 0 {
		t.Fatalf("pending assignment must stay paused with stamp, got paused=%d stamp=%d", paused, stamp)
	}
	if paused, stamp := p21Assignment(t, r, 26, subB.ID); paused != 1 || stamp <= 0 {
		t.Fatalf("stale assignment must be paused with stamp, got paused=%d stamp=%d", paused, stamp)
	}
	if code, _ := fetchSub(t, h, oldA, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old token A must 404 after sweep, got %d", code)
	}
	if code, _ := fetchSub(t, h, oldB, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old token B must 404 after sweep, got %d", code)
	}
	// A second sweep must not rotate again.
	newA, newB := p21SubToken(t, r, subA.ID), p21SubToken(t, r, subB.ID)
	h.retryPendingSubscriptionTokenRotations(now)
	if got := p21SubToken(t, r, subA.ID); got != newA {
		t.Fatalf("second sweep must not rotate A again, got %q want %q", got, newA)
	}
	if got := p21SubToken(t, r, subB.ID); got != newB {
		t.Fatalf("second sweep must not rotate B again, got %q want %q", got, newB)
	}
}

// Deleting a user must rotate the subscriptions they were assigned, so
// a bare token they copied does not keep working after deletion.
func TestP21DeleteRotatesBareToken(t *testing.T) {
	h, r, _ := subFixture(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "p21-delete", Kind: model.SubscriptionShare, Token: strings.Repeat("f", 32),
		UUID: "uuid-p21f", Password: "pw-p21f", Enabled: 1, SourceAll: 1,
	})
	now := time.Now().UnixMilli()
	p21SeedUser(t, r, 27, 1, now+365*86400000, []int64{sub.ID})
	oldToken := sub.Token

	if code, body := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("control bare token must serve nodes: code=%d body=%s", code, body)
	}
	rotated, failed := h.revokeDeletedUserSubscriptionAccess(27, []int64{sub.ID}, now)
	if len(failed) != 0 || len(rotated) != 1 {
		t.Fatalf("delete revoke must rotate exactly one subscription, rotated=%v failed=%v", rotated, failed)
	}
	if got := p21SubToken(t, r, sub.ID); got == oldToken {
		t.Fatalf("delete must rotate the subscription token")
	}
	if code, _ := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old bare token must 404 after delete, got %d", code)
	}
}
