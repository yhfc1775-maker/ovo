package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"go-backend/internal/http/response"
	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
	"go-backend/internal/ws"
)

// R7-P2-1：坏行独占其内核时，订阅删除不得"假装成功"。坏行是该核
// 上该订阅唯一入站时，删除须失败重试（墓碑保留、回执走重试文案），
// 凭据不得残留节点且无重试；坏行与待删订阅无关时，删除照常成功
// （R6-P2-1 保留）。R7-P3-5 回归测试。

// r7p2p1Setup 建一个带假 agent（全命令 success:true）的面板：节点
// r7p2-1-node 在线；K1（离线节点 2 上）一只坏行（密钥 A 落库后换
// 成 B，解不开），K2（在线节点 1 上）一只好行（密钥 B 落库，可解
// 开）。两核分属不同节点——内核渲染按节点整读（R3-P2-7），同节点
// 他核坏行也会堵住健康核渲染，故好坏行必须分节点。两核均为 xray
// 26.11.9 且 InstalledVersion 已对齐，applyKernel 下发档正常。
func r7p2p1Setup(t *testing.T) (*Handler, *repo.Repository, int64, int64) {
	t.Helper()
	r, err := repo.Open(t.TempDir() + "/r7p2-1.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	const secret = "r7p2-1-node-secret"
	nodeID := seedRelayTargetNode(t, r, "r7p2-1-node", "127.0.0.1")
	node2ID := seedRelayTargetNode(t, r, "r7p2-1-node2", "127.0.0.2")

	server := ws.NewServer(r, "test-jwt-secret")
	online := make(chan struct{})
	server.SetNodeOnlineHook(func(int64) { close(online) })
	ts := httptest.NewServer(server)
	t.Cleanup(ts.Close)
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+"?type=1&secret="+secret, nil)
	if err != nil {
		t.Fatalf("dial mock agent: %v", err)
	}
	crypto, err := security.NewAESCrypto(secret)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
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
				return
			}
			if envelope.Encrypted {
				payload, err = crypto.Decrypt(envelope.Data)
				if err != nil {
					return
				}
			}
			var command cleanupAgentCommand
			if err := json.Unmarshal(payload, &command); err != nil {
				return
			}
			resp := map[string]interface{}{"type": command.Type, "requestId": command.RequestID, "success": true}
			if err := conn.WriteJSON(resp); err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		<-done
	})
	select {
	case <-online:
	case <-time.After(3 * time.Second):
		t.Fatal("fake agent did not come online")
	}
	h := New(r, "unit-test-secret")
	h.wsServer = server

	// 坏行：密钥 A 落库后换成 B。
	ca, err := security.NewAESCrypto("r7p2-1-test-key-a-0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(ca)
	k1 := seedB8Kernel(t, r, node2ID, kernel.TypeXray, "26.11.9")
	if err := r.UpdateNodeKernelFields(k1.ID, map[string]interface{}{"installed_version": "xray 26.11.9"}); err != nil {
		t.Fatal(err)
	}
	bad := seedChainInbound(t, r, k1, "r7p2-1-bad", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24441,
		Settings: kernel.Settings{UUID: "11111111-2222-3333-4444-555555555555",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	cb, err := security.NewAESCrypto("r7p2-1-test-key-b-9876543210fedcba")
	if err != nil {
		t.Fatal(err)
	}
	r.SetInboundSecretCrypto(cb)
	if _, err := r.GetNodeInbound(bad.ID); err == nil {
		t.Fatal("seeded row must be undecryptable after the key swap")
	}
	// 好行：密钥 B 落库，可解开，放在另一核 K2 上。
	k2 := seedB8Kernel(t, r, nodeID, kernel.TypeXray, "26.11.9")
	if err := r.UpdateNodeKernelFields(k2.ID, map[string]interface{}{"installed_version": "xray 26.11.9"}); err != nil {
		t.Fatal(err)
	}
	good := seedChainInbound(t, r, k2, "r7p2-1-good", kernel.Inbound{
		Protocol: kernel.ProtocolVLESS, Port: 24442,
		Settings: kernel.Settings{UUID: "22222222-3333-4444-5555-666666666666",
			EncryptionAuth: kernel.EncryptionAuthX25519, EncryptionMode: kernel.EncryptionModeNative},
		Transport: kernel.Transport{Type: kernel.TransportTCP},
		Security:  kernel.Security{Type: kernel.SecurityNone},
	}, 0)
	if _, err := r.GetNodeInbound(good.ID); err != nil {
		t.Fatalf("good row must decrypt under the current key: %v", err)
	}
	return h, r, bad.ID, good.ID
}

// r7p2p1MkShareSub 建一只显式点名 inboundID 的分享订阅。
func r7p2p1MkShareSub(t *testing.T, r *repo.Repository, name, token string, inboundID int64) *model.Subscription {
	t.Helper()
	now := time.Now().UnixMilli()
	s := &model.Subscription{Name: name, Kind: model.SubscriptionShare, Token: token,
		UUID: "u-" + name, Password: "p-" + name,
		InboundIDs: strconv.FormatInt(inboundID, 10), Enabled: 1, CreatedTime: now, UpdatedTime: now}
	if err := r.SaveSubscription(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func r7p2p1Delete(t *testing.T, h *Handler, id int64) response.R {
	t.Helper()
	rec := httptest.NewRecorder()
	body := `{"id":` + strconv.FormatInt(id, 10) + `}`
	h.subscriptionDelete(rec, httptest.NewRequest(http.MethodPost, "/api/v1/subscription/delete", strings.NewReader(body)))
	var out response.R
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode delete response: %v (body=%s)", err, rec.Body.String())
	}
	return out
}

// TestR7P2P1DeleteHealthyShareWithBadRowPresent：坏行在场（另一核
// 上），删健康分享订阅须 code 0 且行与分配已清（R6-P2-1 保留）。
func TestR7P2P1DeleteHealthyShareWithBadRowPresent(t *testing.T) {
	h, r, badID, goodID := r7p2p1Setup(t)
	s := r7p2p1MkShareSub(t, r, "r7p2-1-healthy", strings.Repeat("e", 32), goodID)
	if _, err := r.GetNodeInbound(badID); err == nil {
		t.Fatal("bad row must stay undecryptable")
	}
	out := r7p2p1Delete(t, h, s.ID)
	if out.Code != 0 || out.Msg != "操作成功" {
		t.Fatalf("delete healthy share with bad row present must succeed, got %+v", out)
	}
	if got, err := r.GetSubscription(s.ID); err != nil {
		t.Fatalf("read deleted subscription: %v", err)
	} else if got != nil {
		t.Fatalf("subscription row must be hard-deleted, got %+v", got)
	}
	if subs, err := r.ListSubscriptions(); err != nil {
		t.Fatalf("list subscriptions: %v", err)
	} else {
		for _, sub := range subs {
			if sub.PendingDelete == 1 {
				t.Fatalf("tombstone left behind: subscription %d still pending delete", sub.ID)
			}
		}
	}
}

// TestR7P2P1DeleteFailsWhenBadRowOwnsItsKernel：坏行是该核上该订阅
// 唯一入站时，删除须失败重试——墓碑保留、回执走重试文案（不得报
// "操作成功"），凭据不得静默残留。
func TestR7P2P1DeleteFailsWhenBadRowOwnsItsKernel(t *testing.T) {
	h, r, badID, _ := r7p2p1Setup(t)
	s := r7p2p1MkShareSub(t, r, "r7p2-1-exclusive", strings.Repeat("f", 32), badID)
	out := r7p2p1Delete(t, h, s.ID)
	if out.Code == 0 && out.Msg == "操作成功" {
		t.Fatalf("delete must NOT report success when the bad row owns its kernel, got %+v", out)
	}
	if !strings.Contains(out.Msg, "自动重试") {
		t.Fatalf("delete receipt must use the retry wording, got %+v", out)
	}
	got, err := r.GetSubscription(s.ID)
	if err != nil {
		t.Fatalf("read tombstoned subscription: %v", err)
	}
	if got == nil {
		t.Fatal("subscription row must be kept as a tombstone for retry, got nil")
	}
	if got.PendingDelete != 1 {
		t.Fatalf("tombstone PendingDelete = %d, want 1", got.PendingDelete)
	}
}
