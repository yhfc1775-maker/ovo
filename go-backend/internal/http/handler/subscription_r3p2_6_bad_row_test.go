package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"go-backend/internal/auth"
	"go-backend/internal/http/middleware"
	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// R3-P2-6：订阅管理面遇坏行——列表/新建保存/预览/流量重置/
// “我的订阅”/“我的入站”须点名密钥问题、不再报通用 Internal error；
// 按 ID 取行时坏行只影响包含它的订阅，其余照常返回；正常订阅读写
// 行为不变。

// r3p2p6SeedMixed 落一只坏行（密钥 A 落库后换成 B，解不开）与一只
// 好行（密钥 B 落库，可解开），各配一条只选自己的分享订阅，并把
// 两条订阅与两只入站分配都挂到用户 2 名下。
func r3p2p6SeedMixed(t *testing.T) (*Handler, *repo.Repository, int64, int64, int64, int64) {
	t.Helper()
	h, r, badID := r2p2p3SeedBadInbound(t)
	raw, err := r.GetNodeInboundRaw(badID)
	if err != nil || raw == nil {
		t.Fatalf("read bad row raw: row=%+v err=%v", raw, err)
	}
	k, err := r.GetNodeKernel(raw.KernelID)
	if err != nil {
		t.Fatal(err)
	}
	good := seedChainInbound(t, r, k, "r3p2-6-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24432,
		Settings: kernel.Settings{UUID: "22222222-3333-4444-5555-666666666666",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	goodID := good.ID
	if _, err := r.GetNodeInbound(goodID); err != nil {
		t.Fatalf("good row must decrypt under the current key: %v", err)
	}
	if _, err := r.GetNodeInbound(badID); err == nil {
		t.Fatal("bad row must stay undecryptable")
	}
	now := time.Now().UnixMilli()
	mkSub := func(name, token string, inboundID int64) *model.Subscription {
		s := &model.Subscription{Name: name, Kind: model.SubscriptionShare, Token: token,
			UUID: "u-" + name, Password: "p-" + name,
			InboundIDs: strconv.FormatInt(inboundID, 10), Enabled: 1, CreatedTime: now, UpdatedTime: now}
		if err := r.SaveSubscription(s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	badSub := mkSub("r3p2-6-bad", strings.Repeat("c", 32), badID)
	goodSub := mkSub("r3p2-6-good", strings.Repeat("d", 32), goodID)
	seedSubscriptionAssignmentUsers(t, r, 2)
	if err := r.SetUserSubscriptions(2, []int64{badSub.ID, goodSub.ID}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetUserInboundAssignments(2, []repo.UserInboundAssignment{
		{InboundID: badID, RelayID: 0}, {InboundID: goodID, RelayID: 0},
	}); err != nil {
		t.Fatal(err)
	}
	return h, r, badID, goodID, badSub.ID, goodSub.ID
}

// r3p2p6AssertKeyProblem 断言回执点名密钥问题：非成功、无通用
// Internal error、含"密钥"二字。
func r3p2p6AssertKeyProblem(t *testing.T, what string, out response.R) {
	t.Helper()
	if out.Code == 0 || !strings.Contains(out.Msg, "密钥") || strings.Contains(out.Msg, "Internal error") {
		t.Fatalf("%s must name the key problem, got %+v", what, out)
	}
}

func TestR3P2P6SubscriptionListSkipsBadRow(t *testing.T) {
	h, _, badID, goodID, badSubID, goodSubID := r3p2p6SeedMixed(t)
	out := r2p2p3Post(t, h, h.subscriptionList, "/api/v1/subscription/list", `{}`)
	if out.Code != 0 {
		t.Fatalf("subscriptionList must succeed with a bad row present, got %+v", out)
	}
	if !strings.Contains(out.Msg, "密钥") || strings.Contains(out.Msg, "Internal error") {
		t.Fatalf("subscriptionList msg must name the key problem, got %q", out.Msg)
	}
	var env struct {
		Items []subscriptionView `json:"items"`
		Bad   []int64            `json:"decryptFailedInboundIds"`
	}
	rawData, _ := json.Marshal(out.Data)
	if err := json.Unmarshal(rawData, &env); err != nil {
		t.Fatalf("decode list data: %v (data=%s)", err, string(rawData))
	}
	if len(env.Items) != 3 {
		t.Fatalf("list items = %d, want 3 (seeded default + bad + good; no subscription dropped)", len(env.Items))
	}
	if len(env.Bad) != 1 || env.Bad[0] != badID {
		t.Fatalf("decryptFailedInboundIds = %v, want [%d]", env.Bad, badID)
	}
	byID := map[int64]subscriptionView{}
	for _, v := range env.Items {
		byID[v.ID] = v
	}
	if byID[goodSubID].NodeCount != 1 {
		t.Fatalf("good subscription NodeCount = %d, want 1", byID[goodSubID].NodeCount)
	}
	if byID[badSubID].NodeCount != 0 {
		t.Fatalf("bad subscription NodeCount = %d, want 0 (bad row skipped)", byID[badSubID].NodeCount)
	}
	// 库里自带的默认订阅（SourceAll，覆盖全部行）同样照常返回：坏
	// 行跳过后只计好行。
	for _, v := range env.Items {
		if v.Name == "我的订阅" && v.NodeCount != 1 {
			t.Fatalf("default SourceAll subscription NodeCount = %d, want 1", v.NodeCount)
		}
	}
	_ = goodID
}

func TestR3P2P6SubscriptionSaveNamesKeyProblem(t *testing.T) {
	h, _, badID, goodID, _, _ := r3p2p6SeedMixed(t)
	// 选中坏行：点名密钥问题，不报"入站不存在"/Internal error。
	out := callSubscriptionSaveR4(t, h, map[string]interface{}{
		"name": "r3p2-6-bad", "inboundIds": []int64{badID},
	})
	r3p2p6AssertKeyProblem(t, "subscriptionSave selecting the bad row", out)
	if strings.Contains(out.Msg, "入站不存在") {
		t.Fatalf("save must not misreport the bad row as missing: %q", out.Msg)
	}
	// 不触坏行：只选好行照常保存（空选本就被"至少选一个"校验拒绝，
	// 与坏行无关，不作正向用例）。
	out = callSubscriptionSaveR4(t, h, map[string]interface{}{
		"name": "r3p2-6-good", "inboundIds": []int64{goodID},
	})
	if out.Code != 0 {
		t.Fatalf("subscriptionSave selecting only the good row must succeed, got %+v", out)
	}
}

func TestR3P2P6SubscriptionPreviewNamesKeyProblem(t *testing.T) {
	h, _, badID, goodID, _, _ := r3p2p6SeedMixed(t)
	preview := func(ids []int64) response.R {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{"name": "r3p2-6", "inboundIds": ids})
		return r2p2p3Post(t, h, h.subscriptionPreview, "/api/v1/subscription/preview", string(body))
	}
	out := preview([]int64{badID})
	r3p2p6AssertKeyProblem(t, "subscriptionPreview selecting the bad row", out)
	out = preview([]int64{goodID})
	if out.Code != 0 {
		t.Fatalf("subscriptionPreview selecting only the good row must succeed, got %+v", out)
	}
	var env struct {
		Items []subPreviewItem `json:"items"`
		Total int              `json:"total"`
	}
	rawData, _ := json.Marshal(out.Data)
	if err := json.Unmarshal(rawData, &env); err != nil {
		t.Fatalf("decode preview data: %v (data=%s)", err, string(rawData))
	}
	if len(env.Items) != 1 || env.Total != 1 {
		t.Fatalf("clean preview items/total = %d/%d, want 1/1", len(env.Items), env.Total)
	}
}

func TestR3P2P6SubscriptionResetTrafficNamesKeyProblem(t *testing.T) {
	h, _, badID, _, badSubID, goodSubID := r3p2p6SeedMixed(t)
	reset := func(id int64) response.R {
		t.Helper()
		body, _ := json.Marshal(map[string]interface{}{"id": id})
		return r2p2p3Post(t, h, h.subscriptionResetTraffic, "/api/v1/subscription/reset-traffic", string(body))
	}
	out := reset(badSubID)
	r3p2p6AssertKeyProblem(t, "subscriptionResetTraffic on the bad-row subscription", out)
	out = reset(goodSubID)
	if out.Code != 0 {
		t.Fatalf("subscriptionResetTraffic on the clean subscription must succeed, got %+v", out)
	}
	_ = badID
}

func TestR3P2P6UserSubscriptionMineSkipsBadRow(t *testing.T) {
	h, _, badID, _, _, _ := r3p2p6SeedMixed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/user-subscription/mine", strings.NewReader("{}"))
	ctx := context.WithValue(req.Context(), middleware.ClaimsContextKey, auth.Claims{Sub: "2", RoleID: 1})
	rec := httptest.NewRecorder()
	h.userSubscriptionMine(rec, req.WithContext(ctx))
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Subscriptions []userSubscriptionMineView `json:"subscriptions"`
			Bad           []int64                    `json:"decryptFailedInboundIds"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode mine: %v (body=%s)", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("userSubscriptionMine must succeed with a bad row present, got code=%d msg=%q", env.Code, env.Msg)
	}
	if !strings.Contains(env.Msg, "密钥") || strings.Contains(env.Msg, "Internal error") {
		t.Fatalf("mine msg must name the key problem, got %q", env.Msg)
	}
	if len(env.Data.Subscriptions) != 2 {
		t.Fatalf("mine subscriptions = %d, want 2", len(env.Data.Subscriptions))
	}
	if len(env.Data.Bad) != 1 || env.Data.Bad[0] != badID {
		t.Fatalf("decryptFailedInboundIds = %v, want [%d]", env.Data.Bad, badID)
	}
}

func TestR3P2P6GetMyInboundsSkipsBadRow(t *testing.T) {
	h, _, badID, goodID, _, _ := r3p2p6SeedMixed(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/user/inbounds", strings.NewReader("{}"))
	ctx := context.WithValue(req.Context(), middleware.ClaimsContextKey, auth.Claims{Sub: "2", RoleID: 1})
	rec := httptest.NewRecorder()
	h.getMyInbounds(rec, req.WithContext(ctx))
	var env struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Inbounds []struct {
				ID int64 `json:"id"`
			} `json:"inbounds"`
			Bad []int64 `json:"decryptFailedInboundIds"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode my inbounds: %v (body=%s)", err, rec.Body.String())
	}
	if env.Code != 0 {
		t.Fatalf("getMyInbounds must succeed with a bad row present, got code=%d msg=%q", env.Code, env.Msg)
	}
	if !strings.Contains(env.Msg, "密钥") || strings.Contains(env.Msg, "Internal error") {
		t.Fatalf("getMyInbounds msg must name the key problem, got %q", env.Msg)
	}
	if len(env.Data.Inbounds) != 1 || env.Data.Inbounds[0].ID != goodID {
		t.Fatalf("my inbounds = %+v, want only the good row #%d", env.Data.Inbounds, goodID)
	}
	if len(env.Data.Bad) != 1 || env.Data.Bad[0] != badID {
		t.Fatalf("decryptFailedInboundIds = %v, want [%d]", env.Data.Bad, badID)
	}
}

func TestR3P2P6SkippingReads(t *testing.T) {
	_, r, badID, goodID, _, _ := r3p2p6SeedMixed(t)
	rows, skipped, err := r.ListNodeInboundsSkippingDecryptFailures()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != goodID {
		t.Fatalf("skipping full read rows = %v, want only #%d", rows, goodID)
	}
	if len(skipped) != 1 || skipped[0].ID != badID {
		t.Fatalf("skipping full read skipped = %+v, want #%d", skipped, badID)
	}
	byID, skipped, err := r.ListNodeInboundsByIDsSkippingDecryptFailures([]int64{badID, goodID})
	if err != nil {
		t.Fatal(err)
	}
	if len(byID) != 1 || byID[goodID] == nil {
		t.Fatalf("skipping ByIDs = %v, want only #%d", byID, goodID)
	}
	if len(skipped) != 1 || skipped[0].ID != badID {
		t.Fatalf("skipping ByIDs skipped = %+v, want #%d", skipped, badID)
	}
	// 旧口径仍 fail-closed：全表读遇坏行整单报错。
	if _, err := r.ListNodeInbounds(); err == nil {
		t.Fatal("plain ListNodeInbounds must still fail closed on a bad row")
	}
}
