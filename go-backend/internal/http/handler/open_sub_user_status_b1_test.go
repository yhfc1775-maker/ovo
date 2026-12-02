package handler

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// B1-2026-F1: a personal subscription link (?user=<id>&sig=<hmac>)
// must not serve nodes for a disabled, expired or deleted user. Before
// the fix the branch verified only the signature and never read the
// user row, so an admin "disable" could not cut a user off — and a
// user assigned the subscription directly (R18-B2-01) bypassed even
// the inbound-assignment filter, so clearing assignments alone would
// not have closed the hole. The fix clears the row set itself, which
// covers both the filtered and the assigned-subscription paths.
//
// The fix only blocks this fetch (200 + empty node list): credentials
// already delivered in a previously fetched config are untouched.
func TestOpenSubscriptionPersonalLinkBlockedForInactiveUsers(t *testing.T) {
	h, r, _ := subFixture(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "b1-status", Kind: model.SubscriptionShare, Token: strings.Repeat("b", 32),
		UUID: "uuid-b1", Password: "pw-b1", Enabled: 1, SourceAll: 1,
	})
	now := time.Now().UnixMilli()

	seedUser := func(id int64, status int, expTime int64) {
		t.Helper()
		if err := r.DB().Exec(`INSERT INTO user(id, user, pwd, role_id, exp_time, flow, in_flow, out_flow, flow_reset_time, num, created_time, updated_time, status) VALUES(?, ?, 'pwd', 1, ?, 99999, 0, 0, 1, 99999, ?, ?, ?)`,
			id, fmt.Sprintf("b1-user-%d", id), expTime, now, now, status).Error; err != nil {
			t.Fatalf("seed user %d: %v", id, err)
		}
		// Direct subscription assignment: exercises the R18-B2-01
		// full-rows path, which no assignment filter can narrow.
		if err := r.SetUserSubscriptions(id, []int64{sub.ID}); err != nil {
			t.Fatalf("seed subscription assignment user %d: %v", id, err)
		}
	}
	fetchPersonal := func(userID int64, sig string) (int, string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/open_api/sub/"+sub.Token+"?user="+strconv.FormatInt(userID, 10)+"&sig="+sig, nil)
		req.Header.Set("User-Agent", "clash-verge/1.0")
		rec := httptest.NewRecorder()
		h.openSubscription(rec, req)
		return rec.Code, rec.Body.String()
	}

	// Control: an active, unexpired user gets the nodes.
	seedUser(7, 1, 2727251700000)
	if code, body := fetchPersonal(7, h.subURLSigForToken(sub.Token, 7)); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("control active user: code=%d body=%s", code, body)
	}

	// Disabled user: no nodes.
	seedUser(8, 0, 2727251700000)
	if code, body := fetchPersonal(8, h.subURLSigForToken(sub.Token, 8)); code != 200 || strings.Contains(body, "hk-1") {
		t.Fatalf("disabled user must get no nodes: code=%d body=%s", code, body)
	}

	// Expired user: no nodes.
	seedUser(9, 1, now-3600*1000)
	if code, body := fetchPersonal(9, h.subURLSigForToken(sub.Token, 9)); code != 200 || strings.Contains(body, "hk-1") {
		t.Fatalf("expired user must get no nodes: code=%d body=%s", code, body)
	}

	// Deleted user: seed, then delete the user row while the
	// subscription assignment rows survive — the pre-fix code saw
	// the surviving assignment and served the full node set.
	seedUser(10, 1, 2727251700000)
	sig10 := h.subURLSigForToken(sub.Token, 10)
	if err := r.DB().Exec(`DELETE FROM "user" WHERE id = ?`, 10).Error; err != nil {
		t.Fatalf("delete user: %v", err)
	}
	if code, body := fetchPersonal(10, sig10); code != 200 || strings.Contains(body, "hk-1") {
		t.Fatalf("deleted user must get no nodes: code=%d body=%s", code, body)
	}
}

// B1-2026-F1 family sweep: the scoped-token branch (~u1.) already
// re-checked Status but not expiry — an expired user kept fetching
// nodes on a scoped link. Same Status+expiry gate as the ?user=
// branch; the active-user control guards against over-blocking.
func TestOpenSubscriptionScopedTokenBlockedForExpiredUser(t *testing.T) {
	h, r, ids := subFixture(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "b1-scoped", Kind: model.SubscriptionShare, Token: strings.Repeat("c", 32),
		UUID: "uuid-b1s", Password: "pw-b1s", Enabled: 1, SourceAll: 1,
	})
	now := time.Now().UnixMilli()
	seedUser := func(id int64, status int, expTime int64) {
		t.Helper()
		if err := r.DB().Exec(`INSERT INTO user(id, user, pwd, role_id, exp_time, flow, in_flow, out_flow, flow_reset_time, num, created_time, updated_time, status) VALUES(?, ?, 'pwd', 1, ?, 99999, 0, 0, 1, 99999, ?, ?, ?)`,
			id, fmt.Sprintf("b1s-user-%d", id), expTime, now, now, status).Error; err != nil {
			t.Fatalf("seed user %d: %v", id, err)
		}
		if err := r.SetUserSubscriptions(id, []int64{sub.ID}); err != nil {
			t.Fatalf("seed subscription assignment user %d: %v", id, err)
		}
		// The scoped branch filters rows by inbound assignments (not
		// by subscription assignment), so each user needs a direct
		// assignment on hk-1 to see any node at all.
		if err := r.SetUserInbounds(id, []int64{ids["hk-1"]}); err != nil {
			t.Fatalf("seed inbound assignment user %d: %v", id, err)
		}
	}
	fetchScoped := func(userID int64) (int, string) {
		t.Helper()
		return fetchSub(t, h, h.scopedSubscriptionToken(sub, userID), "clash-verge/1.0")
	}

	seedUser(11, 1, 2727251700000)
	if code, body := fetchScoped(11); code != 200 || !strings.Contains(body, "hk-1") {
		t.Fatalf("control active scoped user: code=%d body=%s", code, body)
	}
	seedUser(12, 1, now-3600*1000)
	if code, body := fetchScoped(12); code != 200 || strings.Contains(body, "hk-1") {
		t.Fatalf("expired scoped user must get no nodes: code=%d body=%s", code, body)
	}
	seedUser(13, 0, 2727251700000)
	if code, body := fetchScoped(13); code != 200 || strings.Contains(body, "hk-1") {
		t.Fatalf("disabled scoped user must get no nodes: code=%d body=%s", code, body)
	}
}
