package handler

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"go-backend/internal/store/model"
)

// R4-P2-1：订阅链接拉取遇坏行——此前 openSubscription 用解密版
// 全表读 ListNodeInbounds()，任一坏行即全员所有订阅链接回 500
// internal error。修后改走跳读：坏行只影响含它的订阅（其节点不
// 出、占位原因点名密钥问题），健康订阅照常拉到节点；无坏行时回
// 执与旧口径一致；坏行密文绝不进订阅内容。

// fetchSubR4P2P1 is fetchSub on a dedicated rate-limit bucket: the
// open-subscription limiter is a package-global per-IP bucket shared
// by every test using fetchSub (default httptest IP 192.0.2.1, 60/min),
// so these fetches must not eat that shared budget — with the shared
// helper they pushed TestOpenSubscriptionZeroEndpointPlaceholder over
// the limit (429) when run in a large selection.
func fetchSubR4P2P1(t *testing.T, h *Handler, token, ua string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/open_api/sub/"+token, nil)
	req.RemoteAddr = "198.51.100.99:40000"
	req.Header.Set("User-Agent", ua)
	rec := httptest.NewRecorder()
	h.openSubscription(rec, req)
	return rec.Code, rec.Body.String()
}

func TestR4P2P1OpenSubscriptionSkipsBadRow(t *testing.T) {
	h, _, badID, goodID, _, _ := r3p2p6SeedMixed(t)

	// (a) 坏行在时，健康订阅链接仍能拉到节点——此前整单 500。
	code, body := fetchSubR4P2P1(t, h, strings.Repeat("d", 32), "clash")
	if code != http.StatusOK {
		t.Fatalf("good subscription fetch with a bad row present: want 200, got %d (body %s)", code, body)
	}
	if !strings.Contains(body, "r3p2-6-good") {
		t.Fatalf("good subscription body must contain its node:\n%s", body)
	}
	if strings.Contains(body, "r2p2-3-enc") {
		t.Fatalf("good subscription body must not contain the bad row's node:\n%s", body)
	}
	if strings.Contains(body, "密钥") || strings.Contains(body, "internal error") {
		t.Fatalf("good subscription body must be clean (no key-problem notice, no 500 text):\n%s", body)
	}

	// (b) 只含坏行的订阅：200 而非 500，节点数为 0，占位原因点
	// 名密钥问题而不是"所选入站均不存在"；坏行密文/节点绝不出现。
	code, body = fetchSubR4P2P1(t, h, strings.Repeat("c", 32), "clash")
	if code != http.StatusOK {
		t.Fatalf("bad subscription fetch: want 200 (placeholder), got %d (body %s)", code, body)
	}
	if !strings.Contains(body, "密钥") {
		t.Fatalf("bad subscription body must name the key problem:\n%s", body)
	}
	if strings.Contains(body, "所选入站均不存在") {
		t.Fatalf("bad subscription must not be misreported as missing:\n%s", body)
	}
	if strings.Contains(body, "r2p2-3-enc") || strings.Contains(body, "r3p2-6-good") {
		t.Fatalf("bad subscription must serve zero real nodes:\n%s", body)
	}
	_ = badID
	_ = goodID
}

func TestR4P2P1OpenSubscriptionNoBadRowUnchanged(t *testing.T) {
	h, r, ids := subFixture(t)
	sub := createShareSub(t, r, &model.Subscription{
		Name: "全量", Kind: model.SubscriptionShare, Token: strings.Repeat("e", 32), UUID: "uuid-r4p2-1", Password: "pw-r4p2-1",
		SourceAll: 1, Enabled: 1,
	})
	_ = sub
	code, body := fetchSubR4P2P1(t, h, strings.Repeat("e", 32), "clash")
	if code != http.StatusOK {
		t.Fatalf("clean fetch: want 200, got %d (body %s)", code, body)
	}
	for _, name := range []string{"hk-1", "hk-2", "jp-1", "us-1"} {
		if !strings.Contains(body, name) {
			t.Fatalf("clean fetch body must contain %s:\n%s", name, body)
		}
	}
	// 无坏行时与旧口径一致：无占位节点、无密钥提示。
	if strings.Contains(body, "127.0.0.1:1") || strings.Contains(body, "密钥") || strings.Contains(body, "暂无可用节点") {
		t.Fatalf("clean fetch body must carry no placeholder/key-problem text:\n%s", body)
	}
	_ = ids
}
