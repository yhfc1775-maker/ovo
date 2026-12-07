package ws

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"go-backend/internal/security"
	"go-backend/internal/store/model"
	"go-backend/internal/store/repo"
)

// X-R5-NEW-04 / X-R5-NEW-05：WS 侧类型化信号——在途命令被断线终局须以
// ErrNodeDisconnected 哨兵返回（经 CommandResult 的类型化断开信号）；
// 等回执超时须以 ErrNodeResponseTimeout 哨兵返回。两者字面与旧纯文本
// 逐字相同，可见文案不变，只改判型依据。

// xR5P3ConnectSilentNode connects a mock agent that reads commands and
// never answers them. received is closed with the first command's type;
// the caller closes conn to simulate a mid-flight disconnect.
func xR5P3ConnectSilentNode(t *testing.T, s *Server, secret string, received chan<- string) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(xR5P3TestServerURL(t, s), "http")+"?type=1&secret="+secret, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	go func() {
		for {
			_, raw, err := c.ReadMessage()
			if err != nil {
				return
			}
			var wrap struct {
				Data string `json:"data"`
			}
			if err := json.Unmarshal(raw, &wrap); err != nil {
				return
			}
			crypto, _ := security.NewAESCrypto(secret)
			plain, _ := crypto.Decrypt(wrap.Data)
			var cmd struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal([]byte(plain), &cmd); err != nil {
				return
			}
			select {
			case received <- cmd.Type:
			default:
			}
		}
	}()
	return c
}

func xR5P3TestServerURL(t *testing.T, s *Server) string {
	t.Helper()
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return ts.URL
}

func xR5P3WaitOnline(t *testing.T, s *Server, nodeID int64) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !s.IsNodeOnline(nodeID) && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !s.IsNodeOnline(nodeID) {
		t.Fatal("mock node never came online")
	}
}

// TestXR5P3SendCommandDisconnectReturnsTypedSentinel —— X-R5-NEW-04。
// 命令在途时 agent 断开：SendCommandContext 须返回 ErrNodeDisconnected
// 哨兵（不是纯文本 "节点连接已断开"），调用方 errors.Is 可判。
func TestXR5P3SendCommandDisconnectReturnsTypedSentinel(t *testing.T) {
	r, err := repo.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	n := model.Node{Name: "r5p3-disconnect", Secret: "r5p3-disconnect-secret", ForwardMode: "agent"}
	if err := r.DB().Create(&n).Error; err != nil {
		t.Fatal(err)
	}
	s := NewServer(r, "test")
	received := make(chan string, 1)
	conn := xR5P3ConnectSilentNode(t, s, n.Secret, received)
	xR5P3WaitOnline(t, s, n.ID)

	errCh := make(chan error, 1)
	go func() {
		_, err := s.SendCommandContext(t.Context(), n.ID, "TcpPing", nil, 10*time.Second)
		errCh <- err
	}()
	// 等命令确已写出（mock 收到），再断开——终局必走 failPendingForNode。
	select {
	case typ := <-received:
		if typ != "TcpPing" {
			t.Fatalf("mock received command %q, want TcpPing", typ)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("mock never received the command")
	}
	_ = conn.Close()

	select {
	case err := <-errCh:
		if !errors.Is(err, ErrNodeDisconnected) {
			t.Fatalf("SendCommandContext(mid-flight disconnect) = %v, want errors.Is ErrNodeDisconnected", err)
		}
		if err.Error() != "节点连接已断开" {
			t.Fatalf("disconnect sentinel text = %q, want \"节点连接已断开\" (visible wording must not change)", err.Error())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SendCommandContext never returned after disconnect")
	}
}

// TestXR5P3SendCommandTimeoutReturnsTypedSentinel —— X-R5-NEW-05。
// 命令在预算内无回执：SendCommandContext 须返回 ErrNodeResponseTimeout
// 哨兵（不是纯文本 "等待节点响应超时"），调用方 errors.Is 可判。
func TestXR5P3SendCommandTimeoutReturnsTypedSentinel(t *testing.T) {
	r, err := repo.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	n := model.Node{Name: "r5p3-timeout", Secret: "r5p3-timeout-secret", ForwardMode: "agent"}
	if err := r.DB().Create(&n).Error; err != nil {
		t.Fatal(err)
	}
	s := NewServer(r, "test")
	received := make(chan string, 1)
	_ = xR5P3ConnectSilentNode(t, s, n.Secret, received)
	xR5P3WaitOnline(t, s, n.ID)

	_, err = s.SendCommandContext(t.Context(), n.ID, "TcpPing", nil, 200*time.Millisecond)
	if !errors.Is(err, ErrNodeResponseTimeout) {
		t.Fatalf("SendCommandContext(timeout) = %v, want errors.Is ErrNodeResponseTimeout", err)
	}
	if err.Error() != "等待节点响应超时" {
		t.Fatalf("timeout sentinel text = %q, want \"等待节点响应超时\" (visible wording must not change)", err.Error())
	}
}
