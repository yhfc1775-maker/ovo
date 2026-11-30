package handler

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// C-01: the four list endpoints accept {current, size} and page in
// SQL (repo-level paging is pinned in
// internal/store/repo/c01_list_pagination_test.go). These tests pin
// the handler wiring: the page parameters are read from the body,
// the non-admin forward restriction is enforced before paging, and
// the paged subscription views are byte-identical to the legacy
// unpaged list.
func TestC01ForwardListPagesForNonAdmin(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "c01-forward-list.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	// Interleaved owners: user 1 owns inx 1, 3, 5; user 2 owns 2, 4.
	for i := 1; i <= 5; i++ {
		userID := int64(1)
		if i%2 == 0 {
			userID = 2
		}
		f := model.Forward{UserID: userID, UserName: fmt.Sprintf("u%d", userID),
			Name: fmt.Sprintf("f%d", i), RemoteAddr: "127.0.0.1:80",
			Status: 1, Inx: i, CreatedTime: 1, UpdatedTime: 1}
		if err := r.DB().Create(&f).Error; err != nil {
			t.Fatal(err)
		}
	}
	list := func(userID int64, roleID int, body string) []string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.forwardList(rec, claimsCtxReq("POST", "/api/v1/forward/list", "", body, userID, roleID))
		env := decodeEnvelope(t, rec)
		if env.Code != 0 {
			t.Fatalf("forwardList(%s) code=%d msg=%s", body, env.Code, env.Msg)
		}
		var items []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(env.Data, &items); err != nil {
			t.Fatalf("decode items: %v", err)
		}
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Name)
		}
		return out
	}
	check := func(got []string, want ...string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("got %v, want %v", got, want)
			}
		}
	}

	// Non-admin page 1 must already hold both of user 1's first two
	// rows — with post-page filtering it would hold only f1.
	check(list(1, 1, `{"current":1,"size":2}`), "f1", "f3")
	check(list(1, 1, `{"current":2,"size":2}`), "f5")
	check(list(2, 1, `{"current":1,"size":2}`), "f2", "f4")
	check(list(1, 0, `{"current":1,"size":2}`), "f1", "f2")
	check(list(1, 1, `{}`), "f1", "f3", "f5")
}

func TestC01TunnelListPages(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "c01-tunnel-list.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	for i := 1; i <= 5; i++ {
		tun := model.Tunnel{Name: fmt.Sprintf("t%d", i), Type: 1, Status: 1, Inx: i, CreatedTime: 1, UpdatedTime: 1}
		if err := r.DB().Create(&tun).Error; err != nil {
			t.Fatal(err)
		}
	}
	list := func(body string) []string {
		t.Helper()
		rec := httptest.NewRecorder()
		h.tunnelList(rec, claimsCtxReq("POST", "/api/v1/tunnel/list", "", body, 1, 0))
		env := decodeEnvelope(t, rec)
		if env.Code != 0 {
			t.Fatalf("tunnelList(%s) code=%d msg=%s", body, env.Code, env.Msg)
		}
		var items []struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(env.Data, &items); err != nil {
			t.Fatalf("decode items: %v", err)
		}
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Name)
		}
		return out
	}
	if got := list(`{}`); len(got) != 5 {
		t.Fatalf("unpaged = %v, want 5 tunnels", got)
	}
	if got := list(`{"current":2,"size":2}`); len(got) != 2 || got[0] != "t3" || got[1] != "t4" {
		t.Fatalf("page 2 = %v, want [t3 t4]", got)
	}
	if got := list(`{"current":3,"size":2}`); len(got) != 1 || got[0] != "t5" {
		t.Fatalf("page 3 = %v, want [t5]", got)
	}
}

func TestC01KernelListPages(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "c01-kernel-list.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")

	nodeID := seedRelayTargetNode(t, r, "c01-node", "203.0.113.10")
	k1 := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	k2 := seedChainKernel(t, r, nodeID, kernel.TypeSingbox)
	// Managed companion kernel: never listed, never consumes a slot.
	seedChainKernel(t, r, nodeID, kernel.TypeSingboxCompanion)
	seedChainInbound(t, r, k1, "k1-a", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 443,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Security: kernel.Security{Type: kernel.SecurityReality, SNI: "www.microsoft.com", RealityPublicKey: "pk", RealityShortIDs: []string{"ab"}}}, 0)
	seedChainInbound(t, r, k1, "k1-b", kernel.Inbound{Protocol: kernel.ProtocolShadowsocks, Port: 8388,
		Settings: kernel.Settings{Method: "2022-blake3-aes-256-gcm", Password: "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="}}, 0)
	seedChainInbound(t, r, k2, "k2-a", kernel.Inbound{Protocol: kernel.ProtocolTrojan, Port: 9443,
		Settings: kernel.Settings{Password: "trojan-secret"},
		Security: kernel.Security{Type: kernel.SecurityTLS, SNI: "t.example.com"}}, 0)

	list := func(body string) []kernelView {
		t.Helper()
		rec := httptest.NewRecorder()
		h.kernelList(rec, claimsCtxReq("POST", "/api/v1/kernel/list", "", body, 1, 0))
		env := decodeEnvelope(t, rec)
		if env.Code != 0 {
			t.Fatalf("kernelList(%s) code=%d msg=%s", body, env.Code, env.Msg)
		}
		var views []kernelView
		if err := json.Unmarshal(env.Data, &views); err != nil {
			t.Fatalf("decode views: %v", err)
		}
		return views
	}
	p1 := list(`{"current":1,"size":2}`)
	if len(p1) != 2 || p1[0].KernelType != kernel.TypeXray || p1[0].InboundCount != 2 || p1[1].KernelType != kernel.TypeSingbox || p1[1].InboundCount != 1 {
		t.Fatalf("kernel page 1 = %+v, want xray(2) + sing-box(1)", p1)
	}
	if p2 := list(`{"current":2,"size":2}`); len(p2) != 0 {
		t.Fatalf("kernel page 2 = %+v, want empty (companion excluded)", p2)
	}
	if all := list(`{}`); len(all) != 2 {
		t.Fatalf("unpaged kernel list = %d views, want 2 (companion filtered)", len(all))
	}
}

func TestC01SubscriptionListPagedMatchesUnpaged(t *testing.T) {
	r, err := repo.Open(filepath.Join(t.TempDir(), "c01-sub-list.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()

	nodeID := seedRelayTargetNode(t, r, "c01-sub-node", "203.0.113.11")
	box := seedChainKernel(t, r, nodeID, kernel.TypeSingbox)
	in := seedChainInbound(t, r, box, "sub-vless", kernel.Inbound{Protocol: kernel.ProtocolVLESS, Port: 443,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555"},
		Security: kernel.Security{Type: kernel.SecurityReality, SNI: "www.microsoft.com", RealityPublicKey: "pk", RealityShortIDs: []string{"ab"}}}, 0)
	for _, sub := range []*model.Subscription{
		{Name: "s-all", Kind: model.SubscriptionShare, Token: strings.Repeat("a", 32),
			UUID: "u-all", Password: "p", Enabled: 1, SourceAll: 1, CreatedTime: now, UpdatedTime: now},
		{Name: "s-exp", Kind: model.SubscriptionShare, Token: strings.Repeat("b", 32),
			UUID: "u-exp", Password: "p", Enabled: 1, InboundIDs: fmt.Sprint(in.ID), CreatedTime: now, UpdatedTime: now},
	} {
		if err := r.SaveSubscription(sub); err != nil {
			t.Fatal(err)
		}
	}
	list := func(body string) []subscriptionView {
		t.Helper()
		rec := httptest.NewRecorder()
		h.subscriptionList(rec, claimsCtxReq("POST", "/api/v1/subscription/list", "", body, 1, 0))
		env := decodeEnvelope(t, rec)
		if env.Code != 0 {
			t.Fatalf("subscriptionList(%s) code=%d msg=%s", body, env.Code, env.Msg)
		}
		var data struct {
			Items []subscriptionView `json:"items"`
		}
		if err := json.Unmarshal(env.Data, &data); err != nil {
			t.Fatalf("decode items: %v", err)
		}
		return data.Items
	}
	full := list(`{}`)
	if len(full) != 3 {
		t.Fatalf("unpaged = %d items, want 3 (seeded default + 2)", len(full))
	}
	// Collect pages of 2 and require byte-identical views.
	var collected []subscriptionView
	for current := 1; ; current++ {
		page := list(fmt.Sprintf(`{"current":%d,"size":2}`, current))
		collected = append(collected, page...)
		if len(page) < 2 {
			break
		}
	}
	want, _ := json.Marshal(full)
	got, _ := json.Marshal(collected)
	if string(got) != string(want) {
		t.Fatalf("paged views differ from unpaged:\n got %s\nwant %s", got, want)
	}
	// A page past the end stays empty and creates no subscription.
	if page := list(`{"current":9,"size":2}`); len(page) != 0 {
		t.Fatalf("page 9 = %d items, want 0", len(page))
	}
	if subs, err := r.ListSubscriptions(); err != nil || len(subs) != 3 {
		t.Fatalf("subscription count after paging = %d (err=%v), want 3 — paging must not create rows", len(subs), err)
	}
}
