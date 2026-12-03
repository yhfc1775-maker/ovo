package handler

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// R5-P2-4：坏行在时，停用/过期/删除用户的订阅吊销被 R4-P2-2 的
// 一刀切解密预检堵死——轮换直接拒绝、旧裸链接在面板和节点上都
// 继续能用，直到有人修好坏行。修复：吊销路走
// rotateSubscriptionCredentialsForRevocation，绕开预检——先换
// token 落库（旧 token 当即 404、打 MarkSubscriptionTokenRotated
// 戳），下发停 AppliedActive=-1 待 sync 循环在修行后重推。手动
// 换链接（subscriptionReset / inboundSubInfo reset）的预检拒绝
// 保持不变。

// (a) 坏行在时停用用户：吊销仍落库、旧 token 当即失效、下发停 -1。
func TestR5P24DisableRevokesDespiteBadRow(t *testing.T) {
	h, r, badID, _, badSubID, _ := r3p2p6SeedMixed(t)
	oldToken, oldUUID, oldPassword, oldApplied := r4p2p2SubCreds(t, r, badSubID)
	now := time.Now().UnixMilli()
	farFuture := now + 365*86400000
	p21SeedUser(t, r, 31, 1, farFuture, []int64{badSubID})

	if code, body := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 200 {
		t.Fatalf("control bare token must serve before disable: code=%d body=%s", code, body)
	}

	code, body := p21CallUserUpdate(t, h, map[string]interface{}{"id": 31, "user": "p21-user-31", "status": 0})
	if code != 0 {
		t.Fatalf("userUpdate disable failed: code=%d body=%s", code, body)
	}
	// 回执须报已轮换失效、不得报轮换失败（吊销成功，无失败项）。
	if !strings.Contains(body, "已轮换失效") || strings.Contains(body, "轮换失败") {
		t.Fatalf("disable receipt must report the rotation succeeded, got %s", body)
	}
	if paused, stamp := p21Assignment(t, r, 31, badSubID); paused != 1 || stamp <= 0 {
		t.Fatalf("disabled user assignment must be paused with rotation stamp, got paused=%d stamp=%d", paused, stamp)
	}
	token, uuid, password, applied := r4p2p2SubCreds(t, r, badSubID)
	if token == oldToken || uuid == oldUUID || password == oldPassword {
		t.Fatalf("revoke must rotate token+UUID+password despite the bad row, got tokenChanged=%v uuidChanged=%v passwordChanged=%v",
			token != oldToken, uuid != oldUUID, password != oldPassword)
	}
	if applied != -1 {
		t.Fatalf("revoke touching a bad row must park AppliedActive at -1 for sync retry, got %d (was %d)", applied, oldApplied)
	}
	// 旧裸链接（管理员停用的用户手里复制出去的那条）当即失效。
	if code, _ := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old bare token must 404 after disable, got %d", code)
	}
	// 新 token 本身可拉取（坏行只占位、不整单 500；下发待修行后重推）。
	if code, _ := fetchSub(t, h, token, "clash-verge/1.0"); code != 200 {
		t.Fatalf("rotated token must still serve (placeholder for the bad row), got %d", code)
	}
	_ = badID
}

// (b) 坏行在时删除用户：同样吊销落库、旧 token 当即失效、下发停 -1，
// 且回执不得出现"手动重置"（吊销已成功，无需管理员手动重置）。
func TestR5P24DeleteRevokesDespiteBadRow(t *testing.T) {
	h, r, _, _, badSubID, _ := r3p2p6SeedMixed(t)
	oldToken, _, _, _ := r4p2p2SubCreds(t, r, badSubID)
	now := time.Now().UnixMilli()
	p21SeedUser(t, r, 32, 1, now+365*86400000, []int64{badSubID})

	rec := httptest.NewRecorder()
	h.userDelete(rec, newAuthenticatedJSONRequest(t, map[string]interface{}{"id": 32}))
	if rec.Code != http.StatusOK {
		t.Fatalf("userDelete HTTP status = %d, want 200 body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "轮换失败") || strings.Contains(rec.Body.String(), "手动重置") {
		t.Fatalf("delete receipt must not ask for a manual reset (revocation succeeded), got %s", rec.Body.String())
	}
	token, _, _, applied := r4p2p2SubCreds(t, r, badSubID)
	if token == oldToken {
		t.Fatal("delete must rotate the subscription token despite the bad row")
	}
	if applied != -1 {
		t.Fatalf("delete revoke touching a bad row must park AppliedActive at -1, got %d", applied)
	}
	if code, _ := fetchSub(t, h, oldToken, "clash-verge/1.0"); code != 404 {
		t.Fatalf("old bare token must 404 after delete, got %d", code)
	}
}

// (c) 边界：手动换链接仍被同一预检拒绝——只放行吊销路，不放行手动路。
func TestR5P24ManualResetStillRefusesBadRow(t *testing.T) {
	h, r, badID, _, badSubID, _ := r3p2p6SeedMixed(t)
	oldToken, oldUUID, oldPassword, oldApplied := r4p2p2SubCreds(t, r, badSubID)

	out := r4p2p2Reset(t, h, badSubID)
	r3p2p6AssertKeyProblem(t, "subscriptionReset on the bad-row subscription", out)
	if !strings.Contains(out.Msg, "入站 #"+strconv.FormatInt(badID, 10)) {
		t.Fatalf("manual reset refusal must name the bad row #%d, got %q", badID, out.Msg)
	}
	token, uuid, password, applied := r4p2p2SubCreds(t, r, badSubID)
	if token != oldToken || uuid != oldUUID || password != oldPassword {
		t.Fatalf("refused manual reset must not rotate credentials")
	}
	if applied != oldApplied {
		t.Fatalf("refused manual reset must not park AppliedActive: %d -> %d", oldApplied, applied)
	}
}
