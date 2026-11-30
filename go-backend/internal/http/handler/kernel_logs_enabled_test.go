package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"go-backend/internal/kernel"
	"go-backend/internal/security"
	"go-backend/internal/store/repo"
)

// E-03 回归：无入站内核的 enabled 口径统一。
//
// 根因：agent 回的 enabled 是下发态（面板 Apply 下发
// enabled = 库内开关 && !rendered.Idle），无入站的内核 agent
// 恒报 enabled=false、running=false；而 kernelList 的 enabled
// 直接读库内开关。094 真机：Mieru 3.40.0 安装后（无入站），
// kernel/logs 报 enabled false / running false，kernel/list
// 同行 enabled true。修复：kernelLogs 以库内开关覆盖 agent 值
// （与 list 同口径），running 仍用 agent 实测进程态，不改内核
// 的启停行为。
//
// 本测试用 mock 节点复现 094 形态：agent 对 KernelStatus 恒回
// mieru running=false、enabled=false；断言 logs 回 enabled=true
// （库内开关）、running=false；库内开关关掉后 logs 跟随为 false。

func startIdleMieruMockNode(t *testing.T, baseURL, secret string) func() {
	t.Helper()
	u, err := url.Parse(baseURL)
	if err != nil {
		t.Fatalf("parse url: %v", err)
	}
	u.Scheme = "ws"
	u.Path = "/system-info"
	q := u.Query()
	q.Set("type", "1")
	q.Set("secret", secret)
	q.Set("version", "2.1.13")
	q.Set("http", "1")
	q.Set("tls", "1")
	q.Set("socks", "1")
	u.RawQuery = q.Encode()
	conn, _, err := websocket.DefaultDialer.Dial(u.String(), nil)
	if err != nil {
		t.Fatalf("dial mock node: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			_, raw, readErr := conn.ReadMessage()
			if readErr != nil {
				return
			}
			plain := raw
			var wrap struct {
				Encrypted bool   `json:"encrypted"`
				Data      string `json:"data"`
			}
			if err := json.Unmarshal(raw, &wrap); err == nil && wrap.Encrypted && strings.TrimSpace(wrap.Data) != "" {
				if crypto, cryptoErr := security.NewAESCrypto(secret); cryptoErr == nil {
					if dec, decErr := crypto.Decrypt(wrap.Data); decErr == nil {
						plain = []byte(dec)
					}
				}
			}
			var cmd struct {
				Type      string          `json:"type"`
				RequestID string          `json:"requestId"`
				Data      json.RawMessage `json:"data"`
			}
			if err := json.Unmarshal(plain, &cmd); err != nil || strings.TrimSpace(cmd.RequestID) == "" {
				continue
			}
			resp := map[string]interface{}{
				"type":      fmt.Sprintf("%sResponse", cmd.Type),
				"success":   true,
				"message":   "OK",
				"requestId": cmd.RequestID,
			}
			if cmd.Type == "KernelStatus" {
				// 094 形态：已安装、无入站的 Mieru——agent 下发态
				// enabled=false（Idle）、无运行进程。
				resp["data"] = map[string]interface{}{
					"kernels": []map[string]interface{}{
						{"type": "mieru", "running": false, "enabled": false, "pid": 0, "version": "3.40.0"},
					},
					"nftAvailable": true,
					"epoch":        "e1",
					"counters":     []map[string]interface{}{},
					"users":        []map[string]interface{}{},
				}
			}
			respBytes, err := json.Marshal(resp)
			if err != nil {
				continue
			}
			_ = conn.WriteMessage(websocket.TextMessage, respBytes)
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			_ = conn.Close()
			wg.Wait()
		})
	}
}

func TestKernelLogsEnabledFollowsListForIdleKernel(t *testing.T) {
	r, err := repo.Open(t.TempDir() + "/kernel-logs-enabled.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = r.Close() })
	h := New(r, "test-secret")

	nodeID := seedRelayTargetNode(t, r, "entry", "198.51.100.31")
	k := seedChainKernel(t, r, nodeID, kernel.TypeMieru) // Enabled=1，无入站

	srv := httptest.NewServer(h.WebSocketHandler())
	defer srv.Close()
	stop := startIdleMieruMockNode(t, srv.URL, "entry-secret")
	defer stop()
	waitForCondition(t, 5*time.Second, func() bool { return h.wsServer.IsNodeOnline(nodeID) }, "mock node online")

	_, env := c102Call(t, h.kernelLogs, http.MethodPost, fmt.Sprintf(`{"id":%d}`, k.ID))
	if env.Code != 0 {
		t.Fatalf("kernelLogs code = %d, msg = %q, want 0", env.Code, env.Msg)
	}
	var st agentKernelState
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatalf("decode kernelLogs data: %v (data=%s)", err, string(env.Data))
	}
	if st.Type != kernel.TypeMieru {
		t.Fatalf("kernelLogs type = %q, want %q", st.Type, kernel.TypeMieru)
	}
	if !st.Enabled {
		t.Fatalf("idle kernel logs enabled = false, want true (list 口径：库内开关=1)")
	}
	if st.Running {
		t.Fatalf("idle kernel logs running = true, want false (agent 实测进程态)")
	}

	// 对照：库内开关关掉后，logs 的 enabled 必须跟随为 false。
	if err := r.UpdateNodeKernelFields(k.ID, map[string]interface{}{"enabled": 0, "updated_time": time.Now().UnixMilli()}); err != nil {
		t.Fatal(err)
	}
	_, env = c102Call(t, h.kernelLogs, http.MethodPost, fmt.Sprintf(`{"id":%d}`, k.ID))
	if env.Code != 0 {
		t.Fatalf("kernelLogs (disabled) code = %d, msg = %q, want 0", env.Code, env.Msg)
	}
	if err := json.Unmarshal(env.Data, &st); err != nil {
		t.Fatalf("decode kernelLogs data: %v (data=%s)", err, string(env.Data))
	}
	if st.Enabled {
		t.Fatalf("disabled kernel logs enabled = true, want false (list 口径：库内开关=0)")
	}
	if st.Running {
		t.Fatalf("disabled kernel logs running = true, want false")
	}
}
