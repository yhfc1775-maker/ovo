package handler

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

// R4-P2-4：后台同步与流量计量遇坏行整轮中止——坏行在时节点上报
// 的流量样本整单入账失败、syncSubscriptions 整轮中止，所有订阅
// 流量数不再涨、超限订阅永远不被切断、新订阅凭据也推不下去。
// 修法：两处改走跳读（坏行只影响含它的订阅，其余照常），含坏行
// 的订阅在同步里被点名跳过（不下发、不写 AppliedActive），坏行
// 密文绝不下发（fail-closed）。

// r4p2p4BookFlow is the two-sample metering flow: the first sample
// only establishes the baseline (delta 0), the second books the
// delta. Counters are cumulative, so a skipped poll loses nothing —
// the next successful poll books the full delta.
func r4p2p4BookFlow(t *testing.T, h *Handler, nodeID, goodSubID, badSubID int64) {
	t.Helper()
	now := time.Now().UnixMilli()
	for _, bytes := range []int64{1000, 1500} {
		counters := []agentUserCounter{
			{ID: goodSubID, Dir: "up", Bytes: bytes},
			{ID: badSubID, Dir: "up", Bytes: bytes},
		}
		if err := h.applyUserCounterSamples(nodeID, "r4p2-4-epoch", counters, now); err != nil {
			t.Fatalf("applyUserCounterSamples(bytes=%d) must not fail with a bad row present: %v", bytes, err)
		}
	}
}

func TestR4P2P4MeteringBooksHealthySubPastBadRow(t *testing.T) {
	h, r, _, goodID, badSubID, goodSubID := r3p2p6SeedMixed(t)
	raw, err := r.GetNodeInboundRaw(goodID)
	if err != nil || raw == nil {
		t.Fatalf("read good row raw: %v", err)
	}
	nodeID := raw.NodeID

	// (a) 正面：解析面只剩健康订阅的样本，坏行订阅的样本被丢弃。
	samples, err := h.scopedSubscriptionSamples(nodeID, []agentUserCounter{
		{ID: goodSubID, Dir: "up", Bytes: 1000},
		{ID: badSubID, Dir: "up", Bytes: 1000},
	})
	if err != nil {
		t.Fatalf("scopedSubscriptionSamples must not fail with a bad row present: %v", err)
	}
	if len(samples) != 1 || samples[0].SubscriptionID != goodSubID || samples[0].Bytes != 1000 {
		t.Fatalf("scoped samples = %+v, want only the healthy subscription #%d", samples, goodSubID)
	}

	// (a)+(b)：两轮上报后健康订阅入账 500，含坏行的订阅一分未入。
	r4p2p4BookFlow(t, h, nodeID, goodSubID, badSubID)
	if got, err := r.GetSubscription(goodSubID); err != nil || got.UploadBytes != 500 {
		t.Fatalf("healthy subscription UploadBytes = %v, want 500 (err=%v)", got, err)
	}
	if got, err := r.GetSubscription(badSubID); err != nil || got.UploadBytes != 0 {
		t.Fatalf("bad-row subscription UploadBytes = %v, want 0 (err=%v)", got, err)
	}
}

// r4p2p4SeedClean mirrors r3p2p6SeedMixed with two good rows and no
// key swap: the no-bad-row control for (c).
func r4p2p4SeedClean(t *testing.T) (*Handler, *repo.Repository, int64, int64, int64, int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r4p2-4-clean.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r4p2-4-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	h := New(r, "unit-test-secret")
	nodeID := seedRelayTargetNode(t, r, "r4p2-4-node", "198.51.100.22")
	k := seedChainKernel(t, r, nodeID, kernel.TypeXray)
	mkRow := func(name string, port int, uuid string) int64 {
		row := seedChainInbound(t, r, k, name, kernel.Inbound{
			Protocol: kernel.ProtocolVLESS, Port: port,
			Settings: kernel.Settings{UUID: uuid,
				EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
			Transport: kernel.Transport{Type: kernel.TransportTCP},
			Security:  kernel.Security{Type: kernel.SecurityNone},
		}, 0)
		if _, err := r.GetNodeInbound(row.ID); err != nil {
			t.Fatalf("clean row %s must decrypt: %v", name, err)
		}
		return row.ID
	}
	firstID := mkRow("r4p2-4-first", 24441, "11111111-2222-3333-4444-555555555555")
	secondID := mkRow("r4p2-4-second", 24442, "22222222-3333-4444-5555-666666666666")
	now := time.Now().UnixMilli()
	mkSub := func(name, token string, inboundID int64) int64 {
		s := &model.Subscription{Name: name, Kind: model.SubscriptionShare, Token: token,
			UUID: "u-" + name, Password: "p-" + name,
			InboundIDs: strconv.FormatInt(inboundID, 10), Enabled: 1, CreatedTime: now, UpdatedTime: now}
		if err := r.SaveSubscription(s); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	firstSubID := mkSub("r4p2-4-first", strings.Repeat("e", 32), firstID)
	secondSubID := mkSub("r4p2-4-second", strings.Repeat("f", 32), secondID)
	return h, r, firstID, secondID, firstSubID, secondSubID
}

func TestR4P2P4CleanFixtureMatchesOldBehavior(t *testing.T) {
	h, r, firstID, secondID, firstSubID, secondSubID := r4p2p4SeedClean(t)
	// (c) 无坏行时跳读与旧口径全表读返回同一行集、零跳过。
	plain, err := r.ListNodeInbounds()
	if err != nil {
		t.Fatal(err)
	}
	kept, skipped, err := r.ListNodeInboundsSkippingDecryptFailures()
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 0 || len(kept) != len(plain) {
		t.Fatalf("clean fixture: plain=%d rows, skipping kept=%d skipped=%d, want identical", len(plain), len(kept), len(skipped))
	}
	for i := range plain {
		if plain[i].ID != kept[i].ID {
			t.Fatalf("clean fixture row %d: plain #%d vs skipping #%d", i, plain[i].ID, kept[i].ID)
		}
	}
	// (c) 同一两轮上报口径：入账量与坏行在时的健康订阅完全一致。
	raw, err := r.GetNodeInboundRaw(firstID)
	if err != nil || raw == nil {
		t.Fatalf("read first row raw: %v", err)
	}
	r4p2p4BookFlow(t, h, raw.NodeID, firstSubID, secondSubID)
	if got, err := r.GetSubscription(firstSubID); err != nil || got.UploadBytes != 500 {
		t.Fatalf("clean fixture first subscription UploadBytes = %v, want 500 (err=%v)", got, err)
	}
	if got, err := r.GetSubscription(secondSubID); err != nil || got.UploadBytes != 500 {
		t.Fatalf("clean fixture second subscription UploadBytes = %v, want 500 (err=%v)", got, err)
	}
	_ = secondID
}

// r4p2p4MakeResetDue marks a subscription's monthly reset as due with
// nonzero counters, so syncSubscriptions must zero them if the loop
// reaches it.
func r4p2p4MakeResetDue(t *testing.T, r *repo.Repository, id int64) {
	t.Helper()
	old := time.Now().AddDate(0, -2, 0).UnixMilli()
	if err := r.DB().Model(&model.Subscription{}).Where("id = ?", id).Updates(map[string]interface{}{
		"reset_day": 1, "traffic_reset_time": old, "upload_bytes": 100, "download_bytes": 50,
	}).Error; err != nil {
		t.Fatal(err)
	}
}

func TestR4P2P4SyncContinuesPastBadRow(t *testing.T) {
	f := r5p1SeedSyncCrossNode(t)
	h, r := f.h, f.r

	h.syncSubscriptions(time.Now())

	// (a) 循环走到了后面的订阅：两条订阅的月度重置都已执行。
	for _, id := range []int64{f.badSubID, f.goodSubID} {
		got, err := r.GetSubscription(id)
		if err != nil || got == nil {
			t.Fatalf("read subscription %d: %v", id, err)
		}
		if got.UploadBytes != 0 || got.DownloadBytes != 0 {
			t.Fatalf("subscription %d counters = %d/%d after sync, want 0/0 (loop must reach it past the bad row)", id, got.UploadBytes, got.DownloadBytes)
		}
	}
	// (b) 含坏行的订阅不被“空推成功”写成已下发：AppliedActive 保持
	// 0，下轮同步仍会重试，坏行重录后凭据能重推。
	if got, err := r.GetSubscription(f.badSubID); err != nil || got.AppliedActive != 0 {
		t.Fatalf("bad-row subscription AppliedActive = %v, want 0 (deferred, not vacuously applied; err=%v)", got, err)
	}
	// (c) R5-P2-1：坏行在 A 节点时，健康订阅必须正常下发成功——
	// AppliedActive 写回 1，且 B 节点 fake agent 收到的
	// KernelApply 命令原文里须含健康订阅的新凭据 UUID。旧断言
	// （健康订阅 AppliedActive 保持 0）是把下发渲染链漏改的缺
	// 口钉成了预期：旧口径 rawActiveUsersByInbound 用解密版全
	// 表读，每次下发都在渲染用户集时被 A 节点坏行拖垮。
	if got, err := r.GetSubscription(f.goodSubID); err != nil || got.AppliedActive != 1 {
		t.Fatalf("healthy subscription AppliedActive = %v, want 1 (push must succeed past a bad row on another node; err=%v)", got, err)
	}
	applies := f.agent.commandsOfType("KernelApply")
	if len(applies) == 0 {
		t.Fatal("healthy kernel B must receive at least one KernelApply during sync")
	}
	seen := false
	for _, cmd := range applies {
		if strings.Contains(string(cmd.Data), f.goodUUID) {
			seen = true
		}
		if f.badCiphertext != "" && strings.Contains(string(cmd.Data), f.badCiphertext) {
			t.Fatalf("KernelApply must never carry the bad row ciphertext, got %s", cmd.Data)
		}
	}
	if !seen {
		t.Fatalf("no KernelApply carried the healthy subscription credential %s (commands=%d)", f.goodUUID, len(applies))
	}
}

// r5p1SyncAgent 是 R5-P2-1 端到端夹具里的 fake agent：挂在 B 节点
// 上，对所有命令回 success 并录下命令原文，供断言"新凭据真到
// 达节点"。KernelApply 回 agentKernelState 形态（running + 下
// 发 hash），KernelStatus 回空计数——与 kernel_baseline_settle
// 的 inboundMeterMock 同口径。
type r5p1SyncAgent struct {
	mu       sync.Mutex
	commands []cleanupAgentCommand
}

func (a *r5p1SyncAgent) commandsOfType(commandType string) []cleanupAgentCommand {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []cleanupAgentCommand
	for _, cmd := range a.commands {
		if cmd.Type == commandType {
			out = append(out, cmd)
		}
	}
	return out
}

// r5p1SyncFixture 是 R5-P2-1 的双节点夹具：A 节点一只坏行（key A
// 落库后换 key B）配坏订阅，B 节点一只好行配健康订阅；B 节点挂
// 一只 fake agent（ws 直连面板），如实回 ACK 并录下所有下发命
// 令。A 节点始终离线——坏订阅在同步里被点名跳过，绝不会向它
// 下发。
type r5p1SyncFixture struct {
	h             *Handler
	r             *repo.Repository
	kernelB       *model.NodeKernel
	badID         int64
	goodID        int64
	badSubID      int64
	goodSubID     int64
	goodUUID      string
	badCiphertext string
	agent         *r5p1SyncAgent
}

func r5p1SeedSyncCrossNode(t *testing.T) r5p1SyncFixture {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r5p1-sync.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	ca, err := security.NewAESCrypto("r5p1-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)

	// A 节点：坏行先以 key A 加密落库。
	nodeA := seedRelayTargetNode(t, r, "r5p1-node-a", "198.51.100.31")
	kernelA := seedChainKernel(t, r, nodeA, kernel.TypeXray)
	badRow := seedChainInbound(t, r, kernelA, "r5p1-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24451,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	rawBad, err := r.GetNodeInboundRaw(badRow.ID)
	if err != nil || rawBad == nil {
		t.Fatalf("read bad row raw: %v", err)
	}
	// 换 key B：坏行解不开，之后落库的好行可解开。
	cb, err := security.NewAESCrypto("r5p1-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	if _, err := r.GetNodeInbound(badRow.ID); err == nil {
		t.Fatal("seeded A row must be undecryptable after the key swap")
	}

	// B 节点：健康行 + 健康内核。版本钉死为已核实的 25.9.5
	// （installed_version 含版本号，走 20s 读预算而非 5 分钟
	// 安装预算；且不触发 "latest" 的 GitHub 查版本列表）。
	nodeB := seedRelayTargetNode(t, r, "r5p1-node-b", "127.0.0.1")
	kernelB := seedChainKernel(t, r, nodeB, kernel.TypeXray)
	if err := r.UpdateNodeKernelFields(kernelB.ID, map[string]interface{}{
		"version": "25.9.5", "installed_version": "xray 25.9.5",
	}); err != nil {
		t.Fatal(err)
	}
	if kernelB, err = r.GetNodeKernel(kernelB.ID); err != nil || kernelB == nil {
		t.Fatalf("reload kernel B: %v", err)
	}
	goodRow := seedChainInbound(t, r, kernelB, "r5p1-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24452,
		Settings: kernel.Settings{UUID: "22222222-3333-4444-5555-666666666666",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	if _, err := r.GetNodeInbound(goodRow.ID); err != nil {
		t.Fatalf("good row must decrypt under the current key: %v", err)
	}

	now := time.Now().UnixMilli()
	mkSub := func(name, token, uuid, password string, inboundID int64) int64 {
		s := &model.Subscription{Name: name, Kind: model.SubscriptionShare, Token: token,
			UUID: uuid, Password: password,
			InboundIDs: strconv.FormatInt(inboundID, 10), Enabled: 1, CreatedTime: now, UpdatedTime: now}
		if err := r.SaveSubscription(s); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	// 坏订阅排在健康订阅前面（ID 更小）：旧口径在坏订阅处
	// return，健康订阅的月度重置永远轮不到。
	badSubID := mkSub("r5p1-bad", strings.Repeat("c", 32), "u-r5p1-bad", "p-r5p1-bad", badRow.ID)
	goodUUID := "33333333-4444-5555-6666-777777777777"
	goodSubID := mkSub("r5p1-good", strings.Repeat("d", 32), goodUUID, "p-r5p1-good", goodRow.ID)
	r4p2p4MakeResetDue(t, r, badSubID)
	r4p2p4MakeResetDue(t, r, goodSubID)

	// B 节点 fake agent：ws 直连面板，回 success 并录命令。
	const secretB = "r5p1-node-b-secret"
	server := ws.NewServer(r, "test-jwt-secret")
	online := make(chan struct{})
	server.SetNodeOnlineHook(func(int64) { close(online) })
	serverDone := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		defer close(serverDone)
		server.ServeHTTP(w, req)
	}))
	t.Cleanup(ts.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secretB, nil)
	if err != nil {
		t.Fatal(err)
	}
	crypto, err := security.NewAESCrypto(secretB)
	if err != nil {
		t.Fatal(err)
	}
	agent := &r5p1SyncAgent{}
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				return
			}
			var envelope struct {
				Encrypted bool   `json:"encrypted"`
				Data      string `json:"data"`
			}
			if err := json.Unmarshal(payload, &envelope); err != nil {
				t.Errorf("decode command envelope: %v", err)
				return
			}
			if envelope.Encrypted {
				payload, err = crypto.Decrypt(envelope.Data)
				if err != nil {
					t.Errorf("decrypt command: %v", err)
					return
				}
			}
			var command cleanupAgentCommand
			if err := json.Unmarshal(payload, &command); err != nil {
				t.Errorf("decode command: %v", err)
				return
			}
			agent.mu.Lock()
			agent.commands = append(agent.commands, command)
			agent.mu.Unlock()
			resp := map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": true}
			switch command.Type {
			case "KernelApply":
				var body struct {
					Hash string `json:"hash"`
				}
				_ = json.Unmarshal(command.Data, &body)
				resp["data"] = map[string]interface{}{"type": "xray", "running": true,
					"enabled": true, "version": "v25.9.5", "configHash": body.Hash}
			case "KernelStatus":
				resp["data"] = map[string]interface{}{"kernels": []map[string]interface{}{},
					"nftAvailable": true, "epoch": "e1",
					"counters": []map[string]interface{}{}, "users": []map[string]interface{}{}}
			}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-readerDone
		<-serverDone
	})
	select {
	case <-online:
	case <-time.After(3 * time.Second):
		t.Fatal("fake agent B did not come online")
	}
	h := New(r, "unit-test-secret")
	t.Cleanup(func() { h.StopBackgroundJobs() })
	h.wsServer = server
	if _, err := h.wsServer.SendCommand(nodeB, "R5P1Probe", nil, time.Second); err != nil {
		t.Fatalf("fake agent transport unavailable: %v", err)
	}
	return r5p1SyncFixture{h: h, r: r, kernelB: kernelB,
		badID: badRow.ID, goodID: goodRow.ID,
		badSubID: badSubID, goodSubID: goodSubID,
		goodUUID: goodUUID, badCiphertext: rawBad.Settings, agent: agent}
}

func TestR4P2P4SyncRotatesGoodOriginPastBadRow(t *testing.T) {
	r, h, k, origin, sub := seedMeteringFixture(t)
	now := time.Now()
	yesterday := now.Add(-24 * time.Hour).UnixMilli()
	if err := r.DB().Model(&model.Subscription{}).Where("id = ?", sub.ID).Updates(map[string]interface{}{
		"traffic_limit": 1000, "upload_bytes": 3000, "download_bytes": 2000,
		"traffic_since": yesterday,
	}).Error; err != nil {
		t.Fatal(err)
	}
	// 添一只坏行：密钥 A 落库后换成 B，解不开。SS 原站口令是明文
	// 字段（非加密字段），不受换密钥影响，仍可读。
	ca, err := security.NewAESCrypto("r4p2-4-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	bad := seedChainInbound(t, r, k, "r4p2-4-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24443,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	cb, err := security.NewAESCrypto("r4p2-4-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	if _, err := r.GetNodeInbound(bad.ID); err == nil {
		t.Fatal("seeded row must be undecryptable after the key swap")
	}
	rawBad, err := r.GetNodeInboundRaw(bad.ID)
	if err != nil || rawBad == nil {
		t.Fatalf("read bad row raw: %v", err)
	}
	badSettingsBefore := rawBad.Settings

	// 旧口径：轮换的读行失败 → 不轮换，超限原站口令永不失效。
	h.syncSubscriptions(now)

	// (a) 好原站的超限轮换照常发生：口令换成合法 2022 PSK。
	rotatedPW := c02InboundPassword(t, r, origin.ID)
	if rotatedPW == meteringSharedPW {
		t.Fatal("good SS origin password unchanged after sync with a bad row present")
	}
	raw, err := base64.StdEncoding.DecodeString(rotatedPW)
	if err != nil || len(raw) != 16 {
		t.Fatalf("rotated password is not a valid 16-byte 2022 PSK: %q err=%v", rotatedPW, err)
	}
	fresh, err := r.GetSubscription(sub.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.QuotaRotatedAt < now.UnixMilli()-1000 || fresh.QuotaRotatedAt > now.UnixMilli()+1000 {
		t.Fatalf("quota_rotated_at = %d, want ~now %d", fresh.QuotaRotatedAt, now.UnixMilli())
	}
	// (b) 含坏行的订阅（SourceAll 覆盖坏行）不写 AppliedActive：
	// 轮换已停放为 -1 待下发重试，而非被当成已下发。
	if fresh.AppliedActive != -1 {
		t.Fatalf("rotated subscription AppliedActive = %d, want -1 (parked for push retry)", fresh.AppliedActive)
	}
	// fail-closed：坏行原文分毫未动，密文绝无下发。
	rawBad, err = r.GetNodeInboundRaw(bad.ID)
	if err != nil || rawBad == nil || rawBad.Settings != badSettingsBefore {
		t.Fatalf("bad row must be untouched by sync: err=%v settings-changed=%v", err, rawBad != nil && rawBad.Settings != badSettingsBefore)
	}
}

func TestR4P2P4SyncSelfHealsAfterBadRowDeleted(t *testing.T) {
	h, r, badID, goodID, badSubID, goodSubID := r3p2p6SeedMixed(t)
	r4p2p4MakeResetDue(t, r, badSubID)
	r4p2p4MakeResetDue(t, r, goodSubID)

	// 坏行在时：循环仍走到后面的订阅（月度重置执行）。
	h.syncSubscriptions(time.Now())
	if got, err := r.GetSubscription(goodSubID); err != nil || got.UploadBytes != 0 {
		t.Fatalf("with bad row present, healthy subscription reset must still run: %+v err=%v", got, err)
	}
	// 坏行删掉后：旧口径全表读恢复，健康订阅的流量样本重新入账，
	// 入账量与无坏行时一致（计数是累计值，不丢历史量）。
	if err := r.DeleteNodeInbound(badID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ListNodeInbounds(); err != nil {
		t.Fatalf("plain ListNodeInbounds must succeed after the bad row is deleted: %v", err)
	}
	raw, err := r.GetNodeInboundRaw(goodID)
	if err != nil || raw == nil {
		t.Fatalf("read good row raw: %v", err)
	}
	r4p2p4BookFlow(t, h, raw.NodeID, goodSubID, badSubID)
	if got, err := r.GetSubscription(goodSubID); err != nil || got.UploadBytes != 500 {
		t.Fatalf("after the bad row is deleted, healthy subscription UploadBytes = %v, want 500 (err=%v)", got, err)
	}
}
