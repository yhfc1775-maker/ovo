package handler

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// R4-P2-2：换链接（凭据重置）先换坏后失败——重置先把新 token/UUID/
// 密码写进库，随后读入站行失败、下发没做，回执却是 code 0 的"已重
// 置，但下发到节点失败"，全程不提密钥问题。管理员以为旧链接已作废
// （其实旧凭据还在节点上能用），新链接在任何节点上都连不上。
//
// 修复：轮换前先跳读校验——本次订阅触到坏行时直接拒绝、不写新凭据
// （旧链接仍有效、新链接未生成），回执点名密钥问题；没触到时复用
// 本次读到的行下发/渲染；下发期才撞上坏行（同核他行）时回执同样点
// 名，并诚实说明新旧凭据状态。DB 读故障仍走旧口径（先落库、停 -1
// 待重试，见 TestR3BRotateListInboundsFailureParksApplied）。

func r4p2p2Reset(t *testing.T, h *Handler, id int64) response.R {
	t.Helper()
	body, _ := json.Marshal(map[string]interface{}{"id": id})
	return r2p2p3Post(t, h, h.subscriptionReset, "/api/v1/subscription/reset", string(body))
}

// r4p2p2SubCreds snapshots a subscription's rotated credentials plus
// its applied marker, for before/after comparison.
func r4p2p2SubCreds(t *testing.T, r *repo.Repository, id int64) (token, uuid, password string, applied int) {
	t.Helper()
	s, err := r.GetSubscription(id)
	if err != nil || s == nil {
		t.Fatalf("reload subscription %d: %v", id, err)
	}
	return s.Token, s.UUID, s.Password, s.AppliedActive
}

// (a) 坏行在时重置：回执点名密钥问题、旧凭据一字不动；重试同样拒绝。
func TestR4P2P2ResetRefusesBadRowWithoutRotating(t *testing.T) {
	h, r, badID, _, badSubID, _ := r3p2p6SeedMixed(t)
	oldToken, oldUUID, oldPassword, oldApplied := r4p2p2SubCreds(t, r, badSubID)

	for attempt := 0; attempt < 2; attempt++ {
		out := r4p2p2Reset(t, h, badSubID)
		r3p2p6AssertKeyProblem(t, "subscriptionReset on the bad-row subscription", out)
		if !strings.Contains(out.Msg, "入站 #"+strconv.FormatInt(badID, 10)) {
			t.Fatalf("reset refusal must name the bad row #%d, got %q", badID, out.Msg)
		}
		if !strings.Contains(out.Msg, "旧链接仍有效") || !strings.Contains(out.Msg, "未执行") {
			t.Fatalf("reset refusal must state the rotation did not run and the old link stays valid, got %q", out.Msg)
		}
		if strings.Contains(out.Msg, "已重置") {
			t.Fatalf("reset refusal must not claim a reset happened, got %q", out.Msg)
		}
	}
	token, uuid, password, applied := r4p2p2SubCreds(t, r, badSubID)
	if token != oldToken || uuid != oldUUID || password != oldPassword {
		t.Fatalf("refused reset must not rotate credentials: token %q->%q uuid %q->%q password changed=%v",
			oldToken, token, oldUUID, uuid, password != oldPassword)
	}
	if applied != oldApplied {
		t.Fatalf("refused reset must not park AppliedActive: %d -> %d", oldApplied, applied)
	}
}

// (b) 无坏行时重置正常：新 token/UUID/密码生效、旧 token 失效。
func TestR4P2P2ResetRotatesCleanSubscription(t *testing.T) {
	r, h := r2b2Open(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "r4p2-2-clean", Kind: model.SubscriptionShare,
		Token: "r4p2-2-clean-token-0123456789abcdef",
		UUID:  "11111111-2222-3333-4444-555555555555", Password: "r4p2-2-clean-pw",
		SourceAll: 1, Enabled: 1,
	})
	oldToken, oldUUID, oldPassword, _ := r4p2p2SubCreds(t, r, sub.ID)

	out := r4p2p2Reset(t, h, sub.ID)
	if out.Code != 0 || out.Msg != "操作成功" {
		t.Fatalf("clean reset must succeed, got %+v", out)
	}
	token, uuid, password, _ := r4p2p2SubCreds(t, r, sub.ID)
	if token == oldToken || uuid == oldUUID || password == oldPassword {
		t.Fatalf("clean reset must rotate token+UUID+password, got tokenChanged=%v uuidChanged=%v passwordChanged=%v",
			token != oldToken, uuid != oldUUID, password != oldPassword)
	}
}

// (b2) 不触坏行的订阅照常轮换：预读不因无关坏行拦路；但同核坏行让
// 下发真实失败时，回执要点名密钥问题并诚实说明新旧凭据状态（新凭
// 据已落库未下发、旧链接在节点上仍有效、后台重试）。
func TestR4P2P2ResetUnrelatedBadRowStillRotatesButNamesPushFailure(t *testing.T) {
	h, r, badID, goodID, _, goodSubID := r3p2p6SeedMixed(t)
	// 定死内核版本，免得下发前去 GitHub 查 "latest" 版本列表。
	good, err := r.GetNodeInbound(goodID)
	if err != nil || good == nil {
		t.Fatalf("read good row: %+v %v", good, err)
	}
	if err := r.UpdateNodeKernelFields(good.KernelID, map[string]interface{}{"version": "25.9.5"}); err != nil {
		t.Fatal(err)
	}
	oldToken, oldUUID, oldPassword, _ := r4p2p2SubCreds(t, r, goodSubID)

	out := r4p2p2Reset(t, h, goodSubID)
	if out.Code != 0 {
		t.Fatalf("reset of the clean subscription must return code 0, got %+v", out)
	}
	if !strings.Contains(out.Msg, "密钥") || !strings.Contains(out.Msg, "入站 #"+strconv.FormatInt(badID, 10)) {
		t.Fatalf("push failure caused by the bad row must name the key problem, got %q", out.Msg)
	}
	if !strings.Contains(out.Msg, "未下发") || !strings.Contains(out.Msg, "旧链接在节点上仍有效") {
		t.Fatalf("push-failure receipt must state the new credentials were not pushed and the old link still works on the nodes, got %q", out.Msg)
	}
	token, uuid, password, applied := r4p2p2SubCreds(t, r, goodSubID)
	if token == oldToken || uuid == oldUUID || password == oldPassword {
		t.Fatalf("clean-subscription reset must rotate credentials despite the unrelated bad row, got tokenChanged=%v uuidChanged=%v passwordChanged=%v",
			token != oldToken, uuid != oldUUID, password != oldPassword)
	}
	if applied != -1 {
		t.Fatalf("failed push must park AppliedActive at -1 for sync retry, got %d", applied)
	}
}

// (c) inboundSubInfo 重置分支同病同治：默认订阅（SourceAll）触到坏
// 行时拒绝、不换 token；无坏行时照常全轮换。
func TestR4P2P2InboundSubInfoResetRefusesBadRow(t *testing.T) {
	h, r, badID, _, _, _ := r3p2p6SeedMixed(t)
	now := time.Now().UnixMilli()
	def, err := r.DefaultSubscription(now)
	if err != nil || def == nil {
		t.Fatalf("default subscription: %v", err)
	}
	oldToken, oldUUID, oldPassword := def.Token, def.UUID, def.Password

	resp := callSubInfo(t, h, 1, 0, true)
	if resp.Code == 0 {
		t.Fatalf("inboundSubInfo reset must refuse with a bad row present, got %s", resp.Raw)
	}
	if !strings.Contains(resp.Raw, "密钥") || !strings.Contains(resp.Raw, "入站 #"+strconv.FormatInt(badID, 10)) {
		t.Fatalf("inboundSubInfo refusal must name the key problem, got %s", resp.Raw)
	}
	if strings.Contains(resp.Raw, "Internal error") || !strings.Contains(resp.Raw, "旧链接仍有效") {
		t.Fatalf("inboundSubInfo refusal must name the key problem and state the old link stays valid, got %s", resp.Raw)
	}
	cur, err := r.DefaultSubscription(now)
	if err != nil || cur == nil {
		t.Fatalf("reload default subscription: %v", err)
	}
	if cur.Token != oldToken || cur.UUID != oldUUID || cur.Password != oldPassword {
		t.Fatalf("refused inboundSubInfo reset must not rotate the default subscription")
	}
}

func TestR4P2P2InboundSubInfoResetRotatesClean(t *testing.T) {
	env := newSubInfoTestEnv(t)
	oldToken, oldUUID, oldPassword := env.sub.Token, env.sub.UUID, env.sub.Password

	resp := callSubInfo(t, env.h, env.adminID, 0, true)
	if resp.Code != 0 {
		t.Fatalf("inboundSubInfo reset must succeed without a bad row, got %+v", resp)
	}
	cur, err := env.repo.GetSubscription(env.sub.ID)
	if err != nil || cur == nil {
		t.Fatalf("reload subscription: %v", err)
	}
	if cur.Token == oldToken || cur.UUID == oldUUID || cur.Password == oldPassword {
		t.Fatalf("clean inboundSubInfo reset must rotate token+UUID+password, got tokenChanged=%v uuidChanged=%v passwordChanged=%v",
			cur.Token != oldToken, cur.UUID != oldUUID, cur.Password != oldPassword)
	}
}
