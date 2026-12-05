package handler

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go-backend/internal/store/model"
)

// R5-P2-3：远程来源同步仍被任意坏行堵死——syncRemoteSource 入口
// 用解密版全表读，一行坏（不限于本源）即 fail 整轮，回执泛化成
// 通用 "Internal error"（code -1），节点不更新、后台定时同步同
// 理整轮失败。修法：入口与同轮去重重查改走跳读（坏行不参与匹配、
// 不复活），与 R4-P2-4 的跳读口径同族；不用原始行（externalRowKey
// 含解密凭据，原始行回存有复加密/误判风险）。
//
// 注：尾计数（:633）原走解密读，坏行在时回执会多一条「节点计数
// 失败」提示、源卡片节点数滞后一轮（曾登记为 R5-P3-2）；C-NEW-01
// 已将其与入口同口径改走跳读，计数只统计可解密行——以下断言只认
// 同步本身成功（err==nil、code 0、增改计数），尾计数的断言见
// TestCNew01RemoteSourceSyncTailCountSkipsBadRow。

const (
	r5p2p3LinkA = "vless://11111111-2222-3333-4444-555555555555@203.0.113.10:443?security=none#node-a"
	r5p2p3LinkB = "vless://11111111-2222-3333-4444-555555555555@203.0.113.11:443?security=none#node-b"
	// 与 A 同身份（同址同凭据）、仅改名：走名称/身份匹配的更新分支。
	r5p2p3LinkARenamed = "vless://11111111-2222-3333-4444-555555555555@203.0.113.10:443?security=none#node-a-renamed"
)

// TestR5P2P3SyncSucceedsPastForeignBadRow 是反面主测：坏行在他源
// 名下（不限于本源）时，本源同步的新增与更新分支都必须成功，HTTP
// 回执 code 0 而非 -1 "Internal error"；坏行本身原样留存（未被
// 治愈、未被删掉），解密版列表仍失败。
func TestR5P2P3SyncSucceedsPastForeignBadRow(t *testing.T) {
	h, r, _, badID := r4p2p7SeedSourceWithBadInbound(t)
	now := time.Now().UnixMilli()
	src := &model.RemoteSource{Name: "r5p2-3-src", Kind: model.RemoteSourceFile, Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveRemoteSource(src); err != nil {
		t.Fatal(err)
	}

	// 第 1 轮：新增分支。
	res, err := h.syncRemoteSource(context.Background(), src, r5p2p3LinkA)
	if err != nil {
		t.Fatalf("sync round 1 with a foreign bad row must succeed, got %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("round 1 added=%d, want 1 (errors=%v)", res.Added, res.Errors)
	}

	// 第 2 轮：更新分支（A 改名）+ 新增分支（B）同轮——更新分支内
	// 的去重重查若仍走解密版全表读，此轮会以「保存失败」记错。
	res, err = h.syncRemoteSource(context.Background(), src, r5p2p3LinkARenamed+"\n"+r5p2p3LinkB)
	if err != nil {
		t.Fatalf("sync round 2 with a foreign bad row must succeed, got %v", err)
	}
	if res.Added != 1 || res.Updated != 1 {
		t.Fatalf("round 2 added=%d updated=%d, want 1/1 (errors=%v)", res.Added, res.Updated, res.Errors)
	}
	if row := sourceRowByName(t, r, src.ID, "node-a-renamed"); row == nil {
		t.Fatalf("renamed node must be updated in place, not left as node-a")
	}

	// HTTP 回执面：不再是 code -1 的通用 "Internal error"。
	rec := httptest.NewRecorder()
	h.respondRemoteSync(rec, context.Background(), src, r5p2p3LinkARenamed+"\n"+r5p2p3LinkB)
	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode sync receipt: %v (body=%s)", err, rec.Body.String())
	}
	if out.Code != 0 || strings.Contains(out.Msg, "Internal error") {
		t.Fatalf("sync receipt must be code 0 without a generic error, got %+v", out)
	}

	// 坏行本身原样留存：未被治愈、未被同步删掉或改写。
	if row, _ := r.GetNodeInboundRaw(badID); row == nil {
		t.Fatalf("foreign bad inbound must survive the sync untouched")
	}
	if _, err := r.ListNodeInbounds(); err == nil {
		t.Fatalf("decrypting list must still fail: the bad row was skipped, not healed")
	}
}

// TestR5P2P3SyncSucceedsPastOwnSourceBadRow 是同源对照：坏行就
// 在本源名下时，同步仍成功、新节点照常入库，坏行不参与匹配、不
// 被复活、不被删除循环清掉。
func TestR5P2P3SyncSucceedsPastOwnSourceBadRow(t *testing.T) {
	h, r, src, badID := r4p2p7SeedSourceWithBadInbound(t)

	res, err := h.syncRemoteSource(context.Background(), src, r5p2p3LinkA)
	if err != nil {
		t.Fatalf("sync with an own-source bad row must succeed, got %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("added=%d, want 1 (errors=%v)", res.Added, res.Errors)
	}
	if row, _ := r.GetNodeInboundRaw(badID); row == nil {
		t.Fatalf("own-source bad inbound must survive the sync untouched")
	}
	if _, err := r.ListNodeInbounds(); err == nil {
		t.Fatalf("decrypting list must still fail: the bad row was skipped, not healed")
	}
}

func sourceRowByName(t *testing.T, r interface {
	ListNodeInboundsRaw() ([]model.NodeInbound, error)
}, sourceID int64, name string) *model.NodeInbound {
	t.Helper()
	rows, err := r.ListNodeInboundsRaw()
	if err != nil {
		t.Fatalf("raw list: %v", err)
	}
	for i := range rows {
		if rows[i].SourceID == sourceID && rows[i].Name == name {
			return &rows[i]
		}
	}
	return nil
}

// TestR6P2P2SyncKeepsTargetReferencedByBadRow 是 R6-P2-2 的端到端
// 断言：坏行作链式引用方时，删除守卫必须仍拦住同步删除——目标
// 已退出订阅也得计 Kept 而非 Removed。坏行的引用边只在原始行
// 里（跳读快照丢边），守卫建在跳读快照上时目标会被静默删掉，
// 修好密钥后该链路流量被丢弃。
func TestR6P2P2SyncKeepsTargetReferencedByBadRow(t *testing.T) {
	h, r, src, badID := r4p2p7SeedSourceWithBadInbound(t)

	// 第 1 轮：目标节点 node-a 入库。
	res, err := h.syncRemoteSource(context.Background(), src, r5p2p3LinkA)
	if err != nil {
		t.Fatalf("sync round 1 must succeed, got %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("round 1 added=%d, want 1 (errors=%v)", res.Added, res.Errors)
	}
	target := sourceRowByName(t, r, src.ID, "node-a")
	if target == nil {
		t.Fatalf("target node-a must exist after round 1")
	}

	// 坏行链向目标：OutboundID 是明文列，直接写库，不触解密。
	if err := r.DB().Model(&model.NodeInbound{}).Where("id = ?", badID).Update("outbound_id", target.ID).Error; err != nil {
		t.Fatal(err)
	}

	// 第 2 轮：订阅只剩 node-b，node-a 已退出订阅；坏引用方在时
	// 目标必须计 Kept 而非 Removed。
	res, err = h.syncRemoteSource(context.Background(), src, r5p2p3LinkB)
	if err != nil {
		t.Fatalf("sync round 2 must succeed, got %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("round 2 added=%d, want 1 (errors=%v)", res.Added, res.Errors)
	}
	if res.Removed != 0 || res.Kept != 1 {
		t.Fatalf("target referenced by a bad row must be kept: removed=%d kept=%d (errors=%v)", res.Removed, res.Kept, res.Errors)
	}
	if row, _ := r.GetNodeInboundRaw(target.ID); row == nil {
		t.Fatalf("referenced target must survive the sync")
	}
	// 坏引用方本身也留存（跳读不参与删除循环，R6-P3-6 已登记行为）。
	if row, _ := r.GetNodeInboundRaw(badID); row == nil {
		t.Fatalf("bad referrer must survive the sync untouched")
	}
}
