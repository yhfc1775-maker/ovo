package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// C-NEW-01（2.1.40 全量审计）：全表解密读 ListNodeInbounds 仍是
// fail-fast——订阅同步循环与用户侧读面已切跳读版，其余 14 处生产
// 调用仍用严格版，一行坏密文拖垮整批。本文件钉住修复后的行为：
// 各调用点只跳过坏行、其余照常、不整单失败；坏行在日志里点名，
// 不静默丢。唯一留严格版的生产调用是管理面 inboundList（分页
// 在 SQL 层、跳读会把坏行从它自己的管理入口藏起来；fail-closed
// 逃生口由 TestR2P2P3BadInboundDeleteEscapeRestoresList 钉住）。

// cNew01Fixture 是一行坏密文入站 + 一组好行：坏行用密钥 A 落库后
// 换密钥 B（与 r2p2p3SeedBadInbound 同手法）；好行均在密钥 B 下
// 落库、可正常解密；好外部行无密钥字段。
type cNew01Fixture struct {
	h          *Handler
	r          *repo.Repository
	src        *model.RemoteSource
	nodeID     int64
	badID      int64
	goodKernID int64
	goodExtID  int64
	ssPlainID  int64
	ssShadowID int64
}

func cNew01Setup(t *testing.T) *cNew01Fixture {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/c-new-01.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("c-new-01-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	now := time.Now().UnixMilli()
	src := &model.RemoteSource{Name: "cnew01-src", Kind: model.RemoteSourceFile, Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveRemoteSource(src); err != nil {
		t.Fatal(err)
	}
	nodeID := seedRelayTargetNode(t, r, "cnew01-node", "198.51.100.40")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	bad := seedChainInbound(t, r, k, "cnew01-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24441,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	if err := r.DB().Model(&model.NodeInbound{}).Where("id = ?", bad.ID).Update("source_id", src.ID).Error; err != nil {
		t.Fatal(err)
	}
	// 密钥丢失：换成另一把密钥。
	cb, err := security.NewAESCrypto("c-new-01-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	// 前置条件：严格版全表读必须真的失败，跳读版必须只跳坏行。
	if _, err := r.ListNodeInbounds(); err == nil {
		t.Fatal("seeded row must break the decrypting list after the key swap")
	}
	kept, skipped, err := r.ListNodeInboundsSkippingDecryptFailures()
	if err != nil || len(skipped) != 1 || skipped[0].ID != bad.ID {
		t.Fatalf("skip-read must report exactly the bad row, kept=%d skipped=%v err=%v", len(kept), skipped, err)
	}
	good := seedChainInbound(t, r, k, "cnew01-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24442,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	ext := &model.NodeInbound{KernelID: 0, NodeID: nodeID, Name: "cnew01-good-ext",
		Protocol: "ss", Listen: "127.0.0.1", Port: 9,
		Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.DB().Create(ext).Error; err != nil {
		t.Fatalf("create good external inbound: %v", err)
	}
	ssPlain := &model.NodeInbound{
		KernelID: k.ID, NodeID: nodeID, Name: "cnew01-ss-plain", Protocol: kernel.ProtocolShadowsocks,
		Listen: "::", Port: 24443, AcceptProxyProtocol: 0,
		Security: `{"type":"none"}`,
		Settings: `{"method":"2022-blake3-aes-128-gcm","password":"AAAAAAAAAAAAAAAAAAAAAA=="}`,
		Enabled:  1, CreatedTime: now, UpdatedTime: now,
	}
	if err := r.CreateNodeInbound(ssPlain); err != nil {
		t.Fatalf("seed ss-plain inbound: %v", err)
	}
	ssShadow := &model.NodeInbound{
		KernelID: k.ID, NodeID: nodeID, Name: "cnew01-ss-shadowtls", Protocol: kernel.ProtocolShadowsocks,
		Listen: "::", Port: 24444, AcceptProxyProtocol: 0,
		Security: `{"type":"shadowtls"}`,
		Settings: `{"method":"2022-blake3-aes-128-gcm","password":"BBBBBBBBBBBBBBBBBBBBBB=="}`,
		Enabled:  1, CreatedTime: now, UpdatedTime: now,
	}
	if err := r.CreateNodeInbound(ssShadow); err != nil {
		t.Fatalf("seed ss-shadowtls inbound: %v", err)
	}
	return &cNew01Fixture{h: h, r: r, src: src, nodeID: nodeID, badID: bad.ID,
		goodKernID: good.ID, goodExtID: ext.ID, ssPlainID: ssPlain.ID, ssShadowID: ssShadow.ID}
}

func cNew01HasID(ids []int64, want int64) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}
	return false
}

// TestCNew01ReconnectProbeSkipsBadRow：重连探测（node_reconnect_probe.go:190）
// 坏行在时不得丢掉整批重连节点的再探测：好外部行仍在目标集里。
func TestCNew01ReconnectProbeSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	set, err := f.h.reconnectProbeTargets([]int64{f.nodeID})
	if err != nil {
		t.Fatalf("reconnectProbeTargets with a bad row must succeed, got %v", err)
	}
	if !cNew01HasID(set.externalIDs, f.goodExtID) {
		t.Fatalf("good external inbound %d must stay a probe target, got %v", f.goodExtID, set.externalIDs)
	}
	if cNew01HasID(set.externalIDs, f.badID) {
		t.Fatalf("bad inbound %d must not be a probe target", f.badID)
	}
}

// TestCNew01InboundProbeEmptyIDsSkipsBadRow：入站探测（kernel_probe.go:253/391）
// 空 ids 全量探测坏行在时不得整轮失败 / 直接 500：好外部行仍被探测。
func TestCNew01InboundProbeEmptyIDsSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	results, err := f.h.probeExternalInbounds(context.Background(), nil, probeRoundTargeted)
	if err != nil {
		t.Fatalf("probeExternalInbounds with a bad row must succeed, got %v", err)
	}
	if _, ok := results[f.goodExtID]; !ok {
		t.Fatalf("good external inbound %d must be probed, got %v", f.goodExtID, results)
	}
	if _, ok := results[f.badID]; ok {
		t.Fatalf("bad inbound %d must not be probed", f.badID)
	}
	res := postJSONToHandler(t, f.h.inboundProbe, map[string]interface{}{"ids": []int64{}})
	if out := decodeCode(t, res.Body.String()); out.Code != 0 {
		t.Fatalf("inboundProbe with empty ids and a bad row must succeed: %s", res.Body.String())
	}
}

// TestCNew01RelayLatencySkipsBadRow：中继延迟计算（relay_latency.go:336）
// 坏行在时不得整单失败。
func TestCNew01RelayLatencySkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	if _, err := f.h.probeRelayLatency(context.Background(), nil, true); err != nil {
		t.Fatalf("probeRelayLatency with a bad row must succeed, got %v", err)
	}
}

// TestCNew01CanReadLegacyDefaultSubscriptionSkipsBadRow：订阅取用信息
// （subscription.go:2837）坏行在时不得直接 500：分配了好行的用户
// 仍可读；只分配了坏行的用户诚实返回 false（坏行本就读不出），而
// 不是 500。
func TestCNew01CanReadLegacyDefaultSubscriptionSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	if err := f.r.DB().Create(&model.UserInbound{UserID: 7, InboundID: f.goodKernID}).Error; err != nil {
		t.Fatalf("seed assignment: %v", err)
	}
	ok, err := f.h.canReadLegacyDefaultSubscription(7, &model.Subscription{SourceAll: 1})
	if err != nil {
		t.Fatalf("canReadLegacyDefaultSubscription with a bad row must not fail, got %v", err)
	}
	if !ok {
		t.Fatal("user assigned a healthy inbound must still read the legacy default subscription")
	}
	if err := f.r.DB().Create(&model.UserInbound{UserID: 8, InboundID: f.badID}).Error; err != nil {
		t.Fatalf("seed bad-only assignment: %v", err)
	}
	ok, err = f.h.canReadLegacyDefaultSubscription(8, &model.Subscription{SourceAll: 1})
	if err != nil {
		t.Fatalf("bad-only assignment must not fail, got %v", err)
	}
	if ok {
		t.Fatal("user assigned only the undecryptable inbound must not read it")
	}
}

// TestCNew01RotatePushRowsSkipBadRow：下发集读取（subscription.go:2442，
// 经 loadPushInboundRows）——
// (a) 不触坏行的轮换照常下发、坏行不在下发集里；
// (b) 触坏行的轮换在预读即点名拒绝、旧凭据不动（重构守卫）；
// (c) 吊销路触坏行时凭据已换、停 -1 待 sync 重试。
func TestCNew01RotatePushRowsSkipBadRow(t *testing.T) {
	f := cNew01Setup(t)
	// (a) 不触坏行：helper 只跳坏行，其余照常。
	rows, touched, err := f.h.loadPushInboundRows(&model.Subscription{InboundIDs: fmt.Sprint(f.goodExtID)})
	if err != nil {
		t.Fatalf("loadPushInboundRows: %v", err)
	}
	if touched != 0 {
		t.Fatalf("healthy-only subscription must not touch a bad row, touched=%d", touched)
	}
	ids := make([]int64, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	if !cNew01HasID(ids, f.goodExtID) || cNew01HasID(ids, f.badID) {
		t.Fatalf("push rows must keep the healthy inbound and skip the bad one, got %v", ids)
	}
	// (b) 触坏行：helper 点名坏行。
	if _, touched, err := f.h.loadPushInboundRows(&model.Subscription{InboundIDs: fmt.Sprint(f.badID)}); err != nil || touched != f.badID {
		t.Fatalf("subscription touching the bad row must report it, touched=%d err=%v", touched, err)
	}
	// 端到端：不触坏行的轮换成功落库、下发不报错。
	sub := createShareSub(t, f.r, &model.Subscription{
		Name: "cnew01-rotate", Kind: model.SubscriptionShare,
		Token: strings.Repeat("c", 32), UUID: "cnew01-uuid", Password: "p",
		Enabled: 1, InboundIDs: fmt.Sprint(f.goodExtID),
	})
	oldToken := sub.Token
	rows, applyErr, err := f.h.rotateSubscriptionCredentials(sub)
	if err != nil || applyErr != nil {
		t.Fatalf("rotation past an unrelated bad row must succeed, err=%v applyErr=%v", err, applyErr)
	}
	if sub.Token == oldToken {
		t.Fatal("token must have rotated")
	}
	ids = ids[:0]
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	if !cNew01HasID(ids, f.goodExtID) || cNew01HasID(ids, f.badID) {
		t.Fatalf("rotated push rows must keep the healthy inbound and skip the bad one, got %v", ids)
	}
	got, gerr := f.r.GetSubscription(sub.ID)
	if gerr != nil || got == nil || got.AppliedActive != 1 {
		t.Fatalf("AppliedActive must be 1 after a successful push, got %+v err=%v", got, gerr)
	}
	// (b) 端到端：手动轮换触坏行即拒绝、旧 token 不动。
	badSub := createShareSub(t, f.r, &model.Subscription{
		Name: "cnew01-rotate-bad", Kind: model.SubscriptionShare,
		Token: strings.Repeat("d", 32), UUID: "cnew01-uuid-bad", Password: "p",
		Enabled: 1, InboundIDs: fmt.Sprint(f.badID),
	})
	if _, _, err := f.h.rotateSubscriptionCredentials(badSub); err == nil {
		t.Fatal("manual rotation touching a bad row must refuse")
	} else if msg, ok := asSubscriptionDecryptRefusal(err); !ok || !strings.Contains(msg, "密钥") {
		t.Fatalf("refusal must name the key problem, got %v", err)
	}
	if got, _ := f.r.GetSubscription(badSub.ID); got == nil || got.Token != strings.Repeat("d", 32) {
		t.Fatal("refused rotation must leave the old token untouched")
	}
	// (c) 吊销路触坏行：凭据已换（旧 token 当即失效）、停 -1 待重试。
	revSub := createShareSub(t, f.r, &model.Subscription{
		Name: "cnew01-rotate-rev", Kind: model.SubscriptionShare,
		Token: strings.Repeat("e", 32), UUID: "cnew01-uuid-rev", Password: "p",
		Enabled: 1, InboundIDs: fmt.Sprint(f.badID),
	})
	_, applyErr, err = f.h.rotateSubscriptionCredentialsForRevocation(revSub)
	if err != nil {
		t.Fatalf("revocation rotation must persist, got err=%v", err)
	}
	if applyErr == nil || !strings.Contains(applyErr.Error(), "密钥") {
		t.Fatalf("revocation push must park with the key problem named, got applyErr=%v", applyErr)
	}
	if got, _ := f.r.GetSubscription(revSub.ID); got == nil || got.Token == strings.Repeat("e", 32) || got.AppliedActive != -1 {
		t.Fatalf("revocation must rotate the token and park AppliedActive at -1, got %+v", got)
	}
}

// TestCNew01ImportPreviewSkipsBadRow：入站导入预览（kernel_external.go:131）
// 与导入（:274）坏行在时不得整单 500：预览照常解析、导入照常落库。
func TestCNew01ImportPreviewSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	linkA := "vless://11111111-2222-3333-4444-555555555555@203.0.113.10:443?security=none#node-a"
	res := postJSONToHandler(t, f.h.inboundImportPreview, map[string]interface{}{"links": linkA})
	var preview struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			Fingerprint string `json:"fingerprint"`
			Nodes       []struct {
				Name string `json:"name"`
			} `json:"nodes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &preview); err != nil {
		t.Fatalf("decode preview: %v (%s)", err, res.Body.String())
	}
	if preview.Code != 0 {
		t.Fatalf("import preview with a bad row must succeed, got %+v", preview)
	}
	if len(preview.Data.Nodes) != 1 || preview.Data.Nodes[0].Name != "node-a" {
		t.Fatalf("preview must list the pasted node, got %+v", preview.Data.Nodes)
	}
	if preview.Data.Fingerprint == "" {
		t.Fatal("preview must return a fingerprint for the import step")
	}
	linkB := "vless://11111111-2222-3333-4444-555555555555@203.0.113.11:443?security=none#node-b"
	previewB := postJSONToHandler(t, f.h.inboundImportPreview, map[string]interface{}{"links": linkB})
	var previewBEnv struct {
		Code int `json:"code"`
		Data struct {
			Fingerprint string `json:"fingerprint"`
		} `json:"data"`
	}
	if err := json.Unmarshal(previewB.Body.Bytes(), &previewBEnv); err != nil || previewBEnv.Code != 0 {
		t.Fatalf("preview node-b: %v (%s)", err, previewB.Body.String())
	}
	imp := postJSONToHandler(t, f.h.inboundImport, map[string]interface{}{
		"links": linkB, "previewFingerprint": previewBEnv.Data.Fingerprint,
	})
	var impEnv struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			CreatedName []string `json:"createdNames"`
		} `json:"data"`
	}
	if err := json.Unmarshal(imp.Body.Bytes(), &impEnv); err != nil {
		t.Fatalf("decode import: %v (%s)", err, imp.Body.String())
	}
	if impEnv.Code != 0 {
		t.Fatalf("import with a bad row must succeed, got %+v", impEnv)
	}
	if !cNew01HasName(impEnv.Data.CreatedName, "node-b") {
		t.Fatalf("import must create node-b, got %+v", impEnv.Data.CreatedName)
	}
}

func cNew01HasName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}
	return false
}

// TestCNew01RemoteSourceSyncTailCountSkipsBadRow：远程源同步
// （remote_source.go:633 尾计数、:946 relay-only 应用）——
// 同步本身成功外，尾计数不再报「节点计数失败」、源卡片节点数
// 正常写回；relay-only 应用照常落到本源好行。
func TestCNew01RemoteSourceSyncTailCountSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	res, err := f.h.syncRemoteSource(context.Background(), f.src, r5p2p3LinkA)
	if err != nil {
		t.Fatalf("sync with a bad row must succeed, got %v", err)
	}
	if res.Added != 1 {
		t.Fatalf("added=%d, want 1 (errors=%v)", res.Added, res.Errors)
	}
	for _, e := range res.Errors {
		if strings.Contains(e, "节点计数失败") {
			t.Fatalf("tail count must not fail on a bad row, errors=%v", res.Errors)
		}
	}
	saved, err := f.r.GetRemoteSource(f.src.ID)
	if err != nil || saved == nil {
		t.Fatalf("reload source: %v", err)
	}
	if saved.NodeCount != 1 {
		t.Fatalf("source node_count=%d, want 1 (only the synced healthy node; the bad row is skipped)", saved.NodeCount)
	}
	target := sourceRowByName(t, f.r, f.src.ID, "node-a")
	if target == nil {
		t.Fatal("synced node-a must exist")
	}
	f.src.RelayOnly = 1
	f.h.applyRemoteSourceRelayOnly(f.src)
	after, err := f.r.GetNodeInboundRaw(target.ID)
	if err != nil || after == nil {
		t.Fatalf("reload node-a: %v", err)
	}
	if after.RelayOnly != 1 {
		t.Fatalf("relay-only apply must flip the healthy source row, got RelayOnly=%d", after.RelayOnly)
	}
	if row, _ := f.r.GetNodeInboundRaw(f.badID); row == nil {
		t.Fatal("bad inbound must survive the sync untouched")
	}
}

// TestCNew01ShadowTLSScanSkipsBadRow：ShadowTLS 警告扫描
// （kernel_relay.go:457）坏行在时不得整单失败：好 ShadowTLS 行
// 仍被扫出、坏行不在结果里。
func TestCNew01ShadowTLSScanSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	out, err := f.h.shadowTLSShadowsocksInbounds()
	if err != nil {
		t.Fatalf("shadowTLS scan with a bad row must succeed, got %v", err)
	}
	ids := make([]int64, 0, len(out))
	for _, row := range out {
		ids = append(ids, row.ID)
	}
	if !cNew01HasID(ids, f.ssShadowID) {
		t.Fatalf("healthy ShadowTLS inbound %d must be scanned, got %v", f.ssShadowID, ids)
	}
	if cNew01HasID(ids, f.badID) {
		t.Fatalf("bad inbound %d must not be scanned", f.badID)
	}
}

// TestCNew01ProxySendGuardStillWarnsPastBadRow：proxy-send 守卫
// （kernel_relay.go:670）坏行在时不得静默失明：指向好 SS 行的
// PROXY 发送仍须警告。
func TestCNew01ProxySendGuardStillWarnsPastBadRow(t *testing.T) {
	f := cNew01Setup(t)
	fwd := &model.ForwardRecord{ID: 0, Name: "cnew01-fwd",
		RemoteAddr: "198.51.100.40:24443", ProxyProtocolSend: 1}
	warnings := f.h.proxyProtocolSendWarningsForForward(fwd)
	if !fix5WarningHas(warnings, "PROXY", "cnew01-ss-plain") {
		t.Fatalf("proxy-send guard must still warn about the healthy SS inbound past a bad row, got %v", warnings)
	}
}

// TestCNew01TemplateCheckSkipsBadRow：订阅模板渲染
// （subscription_template.go:291）坏行在时不得读入站失败。
func TestCNew01TemplateCheckSkipsBadRow(t *testing.T) {
	f := cNew01Setup(t)
	res := postJSONToHandler(t, f.h.subscriptionTemplateCheck, map[string]interface{}{
		"kind": "clash", "content": tplTestClash,
	})
	if out := decodeCode(t, res.Body.String()); out.Code != 0 {
		t.Fatalf("subscriptionTemplateCheck with a bad row must succeed: %s", res.Body.String())
	}
}
