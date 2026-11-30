package repo

import (
	"database/sql"
	"fmt"
	"testing"

	"go-backend/internal/store/model"
)

// C-01: the four list endpoints page in SQL (applyListPage: zero
// current/size keeps the legacy full list, explicit pages cap at
// 500). These tests pin the SQL-level behaviour: page contents in
// list order with no overlap or gaps, and — for forwards — the
// per-user restriction applied before Limit/Offset, so a non-admin
// page never loses rows to post-page filtering.
func TestC01ListTunnelsPage(t *testing.T) {
	r := openCascadeRepo(t, "c01-tunnels.db")

	var tunnels []model.Tunnel
	for i := 1; i <= 5; i++ {
		tun := model.Tunnel{Name: fmt.Sprintf("t%d", i), Type: 1, Status: 1, Inx: i, CreatedTime: 1, UpdatedTime: 1}
		if err := r.DB().Create(&tun).Error; err != nil {
			t.Fatal(err)
		}
		tunnels = append(tunnels, tun)
	}
	// Entry chain rows on tunnels 2 and 4 only.
	for _, idx := range []int{1, 3} {
		chain := model.ChainTunnel{TunnelID: tunnels[idx].ID, ChainType: "1", NodeID: 7, Inx: sql.NullInt64{Int64: 0, Valid: true}}
		if err := r.DB().Create(&chain).Error; err != nil {
			t.Fatal(err)
		}
	}

	names := func(items []map[string]interface{}) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it["name"].(string))
		}
		return out
	}
	entryCount := func(items []map[string]interface{}, name string) int {
		for _, it := range items {
			if it["name"] == name {
				return len(it["inNodeId"].([]map[string]interface{}))
			}
		}
		t.Fatalf("tunnel %s missing from page", name)
		return -1
	}

	p1, err := r.ListTunnelsPage(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(p1); len(got) != 2 || got[0] != "t1" || got[1] != "t2" {
		t.Fatalf("page 1 = %v, want [t1 t2]", got)
	}
	if n := entryCount(p1, "t2"); n != 1 {
		t.Fatalf("t2 entry chain rows = %d, want 1", n)
	}
	p2, err := r.ListTunnelsPage(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(p2); len(got) != 2 || got[0] != "t3" || got[1] != "t4" {
		t.Fatalf("page 2 = %v, want [t3 t4]", got)
	}
	if n := entryCount(p2, "t4"); n != 1 {
		t.Fatalf("t4 entry chain rows = %d, want 1", n)
	}
	if n := entryCount(p2, "t3"); n != 0 {
		t.Fatalf("t3 entry chain rows = %d, want 0 (no leak from other pages)", n)
	}
	p3, err := r.ListTunnelsPage(3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(p3); len(got) != 1 || got[0] != "t5" {
		t.Fatalf("page 3 = %v, want [t5]", got)
	}
	all, err := r.ListTunnels()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 5 {
		t.Fatalf("legacy full list = %d rows, want 5", len(all))
	}
}

func TestC01ListForwardsPageUserFilterBeforePagination(t *testing.T) {
	r := openCascadeRepo(t, "c01-forwards.db")

	// Interleaved owners: user 1 owns inx 1, 3, 5; user 2 owns 2, 4.
	// A filter applied after paging would return at most one user-1
	// row per page; the query-level filter must return two.
	var fwds []model.Forward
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
		fwds = append(fwds, f)
	}
	names := func(items []map[string]interface{}) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it["name"].(string))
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

	p1, err := r.ListForwardsPage(1, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	check(names(p1), "f1", "f3")
	p2, err := r.ListForwardsPage(2, 2, 1)
	if err != nil {
		t.Fatal(err)
	}
	check(names(p2), "f5")
	u2, err := r.ListForwardsPage(1, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	check(names(u2), "f2", "f4")
	admin, err := r.ListForwardsPage(1, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	check(names(admin), "f1", "f2")
	all, err := r.ListForwards()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 5 {
		t.Fatalf("legacy full list = %d rows, want 5", len(all))
	}
}

func TestC01ListNodeKernelsPageAndInboundCounts(t *testing.T) {
	r := openCascadeRepo(t, "c01-kernels.db")

	k1 := model.NodeKernel{NodeID: 21, KernelType: "xray", Status: "running", Enabled: 1}
	k2 := model.NodeKernel{NodeID: 21, KernelType: "sing-box", Status: "running", Enabled: 1}
	k3 := model.NodeKernel{NodeID: 21, KernelType: "singbox-companion", Status: "running", Enabled: 1}
	for _, k := range []*model.NodeKernel{&k1, &k2, &k3} {
		if err := r.DB().Create(k).Error; err != nil {
			t.Fatal(err)
		}
	}
	in1 := model.NodeInbound{KernelID: k1.ID, NodeID: 21, Name: "in-1", Protocol: "vless", Port: 443, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	in2 := model.NodeInbound{KernelID: k1.ID, NodeID: 21, Name: "in-2", Protocol: "vmess", Port: 8443, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	in3 := model.NodeInbound{KernelID: k2.ID, NodeID: 21, Name: "in-3", Protocol: "trojan", Port: 9443, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	for _, in := range []*model.NodeInbound{&in1, &in2, &in3} {
		if err := r.DB().Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	// Metering companion inbound on k1: never counted, never a
	// subscription source.
	comp := model.NodeInbound{KernelID: k1.ID, NodeID: 21, Name: "in-1-comp", Protocol: "shadowsocks", Port: 10443, CompanionOf: in1.ID, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	if err := r.DB().Create(&comp).Error; err != nil {
		t.Fatal(err)
	}

	p1, err := r.ListNodeKernelsPage(21, 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(p1) != 2 || p1[0].KernelType != "xray" || p1[1].KernelType != "sing-box" {
		t.Fatalf("kernel page 1 = %v, want [xray sing-box] (companion must not consume a slot)", p1)
	}
	p2, err := r.ListNodeKernelsPage(21, 2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(p2) != 0 {
		t.Fatalf("kernel page 2 = %v, want empty (only 2 visible kernels)", p2)
	}
	all, err := r.ListNodeKernels(21)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("legacy full kernel list = %d rows, want 3 (companion included, filtered by the caller)", len(all))
	}
	counts, err := r.CountNodeInboundsByKernelIDs([]int64{k1.ID, k2.ID, k3.ID})
	if err != nil {
		t.Fatal(err)
	}
	if counts[k1.ID] != 2 || counts[k2.ID] != 1 {
		t.Fatalf("inbound counts = %v, want k1=2 k2=1 (companion inbound excluded)", counts)
	}
	if _, ok := counts[k3.ID]; ok {
		t.Fatalf("inbound counts = %v, want no entry for the companion kernel", counts)
	}
}

func TestC01ListSubscriptionsPage(t *testing.T) {
	r := openCascadeRepo(t, "c01-subs.db")

	for i := 1; i <= 5; i++ {
		sub := model.Subscription{Name: fmt.Sprintf("s%d", i), Kind: model.SubscriptionShare,
			Token: fmt.Sprintf("tok-%02d-aaaaaaaaaaaaaaaaaaaaaaaa", i), Enabled: 1, Inx: i, CreatedTime: 1, UpdatedTime: 1}
		if err := r.DB().Create(&sub).Error; err != nil {
			t.Fatal(err)
		}
	}
	names := func(subs []model.Subscription) []string {
		out := make([]string, 0, len(subs))
		for _, s := range subs {
			out = append(out, s.Name)
		}
		return out
	}
	// repo.Open seeds one default subscription ("我的订阅"), which
	// sorts first; the pages below are asserted around it.
	p1, err := r.ListSubscriptionsPage(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(p1); len(got) != 2 || got[0] != "我的订阅" || got[1] != "s1" {
		t.Fatalf("page 1 = %v, want [我的订阅 s1]", got)
	}
	p2, err := r.ListSubscriptionsPage(2, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(p2); len(got) != 2 || got[0] != "s2" || got[1] != "s3" {
		t.Fatalf("page 2 = %v, want [s2 s3]", got)
	}
	p3, err := r.ListSubscriptionsPage(3, 2)
	if err != nil {
		t.Fatal(err)
	}
	if got := names(p3); len(got) != 2 || got[0] != "s4" || got[1] != "s5" {
		t.Fatalf("page 3 = %v, want [s4 s5]", got)
	}
	all, err := r.ListSubscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 6 {
		t.Fatalf("legacy full list = %d rows, want 6 (seeded default + 5)", len(all))
	}
	if got := names(all[1:]); len(got) != 5 || got[0] != "s1" || got[4] != "s5" {
		t.Fatalf("legacy full list order = %v, want [s1 .. s5] after the seeded default", names(all))
	}
}

func TestC01ListNodeInboundIDsAndBySourceIDs(t *testing.T) {
	r := openCascadeRepo(t, "c01-inbound-ids.db")

	inA := model.NodeInbound{KernelID: 1, NodeID: 31, Name: "a", Protocol: "vless", Port: 443, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	inB := model.NodeInbound{KernelID: 1, NodeID: 31, Name: "b", Protocol: "vless", Port: 444, SourceID: 7, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	inC := model.NodeInbound{KernelID: 1, NodeID: 31, Name: "c", Protocol: "vless", Port: 445, SourceID: 7, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	for _, in := range []*model.NodeInbound{&inA, &inB, &inC} {
		if err := r.DB().Create(in).Error; err != nil {
			t.Fatal(err)
		}
	}
	comp := model.NodeInbound{KernelID: 1, NodeID: 31, Name: "a-comp", Protocol: "shadowsocks", Port: 446, SourceID: 7, CompanionOf: inA.ID, Enabled: 1, CreatedTime: 1, UpdatedTime: 1}
	if err := r.DB().Create(&comp).Error; err != nil {
		t.Fatal(err)
	}

	ids, err := r.ListNodeInboundIDs()
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 3 || ids[0] != inA.ID || ids[1] != inB.ID || ids[2] != inC.ID {
		t.Fatalf("inbound ids = %v, want [%d %d %d] (companion excluded)", ids, inA.ID, inB.ID, inC.ID)
	}
	rows, err := r.ListNodeInboundsBySourceIDs([]int64{7})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ID != inB.ID || rows[1].ID != inC.ID {
		t.Fatalf("source-7 rows = %v, want [b c] (companion excluded)", rows)
	}
}
